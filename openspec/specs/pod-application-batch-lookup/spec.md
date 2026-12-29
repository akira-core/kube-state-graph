# pod-application-batch-lookup Specification

## Purpose
Lets a Go consumer of the graph engine resolve the ArgoCD Application names of many named pods of one composed cluster identity at once, through a fixed number of routed instant-query rounds, applying the same rules, to the same selected Application source, as the graph build applies to every pod.

## Requirements

### Requirement: Batch lookup is an embedder-only query

The engine SHALL expose a Go function that resolves the ArgoCD Application of every pod in a caller-supplied list without running a graph build. It SHALL have no HTTP route, and the batch function's presence SHALL NOT change any existing HTTP route or response body. (The deterministic ReplicaSet → Deployment pick this change also makes is stated by the `cluster-topology-source` capability.)

#### Scenario: No HTTP surface

- **WHEN** the server is started with this capability present
- **THEN** no `/v1/*` route serves the batch lookup
- **AND** the batch function's presence changes no existing route's response body

### Requirement: Batch request fields

A request SHALL carry a RAW cluster name, an `az`, an `env`, a list of `(namespace, pod)` pairs, a non-zero evaluation instant and a positive window, and MAY carry label keys naming the `az` and `env` labels. The `az` and `env` SHALL be required, so every query and every result belongs to the one composed cluster identity `<az>-<env>-<cluster>`.

#### Scenario: Missing env

- **WHEN** a request names a cluster, an `az` and pods but no `env`
- **THEN** the request fails with the invalid-request error naming `env`
- **AND** no upstream query is issued

#### Scenario: Zero evaluation instant

- **WHEN** a request leaves the evaluation instant unset
- **THEN** the request fails with the invalid-request error and no upstream query is issued

#### Scenario: Non-positive window

- **WHEN** a request's window is zero
- **THEN** the request fails with the invalid-request error and no upstream query is issued

### Requirement: Batch request values are validated before querying

The cluster, `az`, `env` and every pod's namespace and name SHALL each be non-empty, at most 1024 bytes, valid UTF-8 and free of control characters. The RAW cluster `unknown` SHALL be rejected. The label keys SHALL be valid label names, not `__`-prefixed, distinct from each other and from `cluster`, `namespace` and `pod`. Any violation SHALL fail the request with a distinct invalid-request error a caller can test for, before any upstream query.

#### Scenario: Pair with an empty namespace

- **WHEN** a request's pod list holds the pair `("", "web-1")`
- **THEN** the request fails with the invalid-request error and no upstream query is issued

#### Scenario: Cluster unknown is rejected

- **WHEN** a request names cluster `unknown`
- **THEN** the request fails with the invalid-request error and no upstream query is issued

#### Scenario: Env key collides with the pod label

- **WHEN** a request's label keys bind `env` to `pod`
- **THEN** the request fails with the invalid-request error and no upstream query is issued

### Requirement: The requested pod list is bounded

The request SHALL name at most 1600 distinct `(namespace, pod)` pairs, and the pod-owner read SHALL split them into at most 16 chunks under the engine's scope byte budget. A request over either bound SHALL fail with the invalid-request error naming the bound, before any upstream query, and SHALL NOT be truncated. Duplicate pairs SHALL count once.

#### Scenario: Over the pair bound

- **WHEN** a request names 1601 distinct pairs
- **THEN** the request fails naming the 1600 bound and no upstream query is issued

#### Scenario: Duplicates count once

- **WHEN** a request names the 1600 distinct pairs `shop/p0001` to `shop/p1600`, which fit 16 pod-owner chunks, and repeats one of them
- **THEN** the request is accepted

#### Scenario: Over the chunk bound

- **WHEN** a request names fewer than 1600 distinct pairs whose names are long enough that the pod-owner read needs 17 chunks
- **THEN** the request fails naming the 16-chunk bound and no upstream query is issued

### Requirement: An empty pod list issues nothing

A request whose pod list is empty SHALL succeed with an empty result and SHALL issue no upstream query.

#### Scenario: No pods

- **WHEN** a valid request names no pod
- **THEN** the result is empty, not nil, and no upstream query is issued

### Requirement: Batch queries are routed ksm instant queries

Every query SHALL be a `ksm`-family instant query evaluated at the request's instant over the request's window. It SHALL be routed to the request zone's `ksm` backends when the querier supports zone routing, and SHALL carry the request's `az`, `env` and cluster as matchers. It SHALL accept no caller PromQL or metric name. Identical requests SHALL render identical query strings.

#### Scenario: Matchers on every query

- **WHEN** a request names cluster `c1`, `az` `zone-a` and `env` `prod`
- **THEN** every issued query carries `az="zone-a"`, `env="prod"` and `cluster="c1"`, and declares no family other than `ksm`

#### Scenario: Configured label keys reach every query

- **WHEN** a request binds `az` to `zone` and `env` to `tier`
- **THEN** every issued query carries `zone="zone-a"` and `tier="prod"` and no `az` or `env` matcher

#### Scenario: Fixed self-metric query names

- **WHEN** a batch lookup completes
- **THEN** upstream self-metrics gain observations only under the fixed names of `kube_pod_owner`, `kube_replicaset_owner`, `kube_job_owner` and the six controller families of the selected source, none carrying a pod, namespace or cluster name

#### Scenario: Querier without zone routing

- **WHEN** the querier answers instant queries but does not route by zone
- **THEN** every query is sent through it with the same matchers, and the result is the same as through a zone-routing querier holding the same data

### Requirement: Pods are read by pair in a fixed round order

The lookup SHALL read the requested pods' `kube_pod_owner` rows by `(namespace, pod)` pair first. It SHALL then read the owner families and the selected source's controller families those rows name, by controller name, and SHALL NOT read the other source. It SHALL issue at most one further round, for the Deployments and CronJobs the first controller round revealed and did not already read. An issued round SHALL read only names no earlier round of the same family read.

#### Scenario: Deployment guessed from the ReplicaSet name

- **WHEN** pod `web-7d9-x` is owned by ReplicaSet `web-7d9`, which is owned by Deployment `web` carrying an instance label
- **THEN** the lookup issues the pod-owner round and one controller round, which reads `kube_replicaset_owner` for `web-7d9` and `kube_deployment_labels` for `web`
- **AND** it issues no third round

#### Scenario: Guess misses

- **WHEN** ReplicaSet `api-5f` is owned by Deployment `backend`, so the name `api` guessed by dropping the ReplicaSet name's final `-` segment misses
- **THEN** a third round reads `kube_deployment_labels` for `backend` only

#### Scenario: Rounds under the annotation source

- **WHEN** the annotation source is selected and the Deployments of the two scenarios above carry tracking-ids
- **THEN** the rounds are the same, with `kube_deployment_annotations` read in place of `kube_deployment_labels`

#### Scenario: Ownerless pods

- **WHEN** no requested pod has a controller owner row
- **THEN** the lookup issues only the pod-owner round and returns an empty result

### Requirement: Pairs outside the request are not resolved

Rows of a pod the request did not name SHALL NOT appear in the result and SHALL NOT widen any later round's names.

#### Scenario: Cross pair returned by the pod-owner read

- **WHEN** the request names `shop/web-1` and `ops/db-0`, and pod `ops/web-1`, which the request does not name, is owned by StatefulSet `web` in `ops`
- **THEN** the result has no entry for `ops/web-1`
- **AND** no StatefulSet query of the selected source names `web` unless a requested pod is owned by a StatefulSet `web`

### Requirement: Result holds only resolved pods

The result SHALL map `(namespace, pod)` to the pod's Application: the deciding controller's instance label value under the label source, or the segment of its winning tracking-id before the first `:` under the annotation source. It SHALL hold an entry only for a requested pod that resolves a non-empty Application. It SHALL NOT hold an empty value, and it SHALL NOT be nil on success.

#### Scenario: Mixed resolution

- **WHEN** a request names `shop/web-1`, which resolves `shop-app`, and `shop/static-1`, which has no controller owner
- **THEN** the result has exactly one entry, `shop/web-1` mapped to `shop-app`

### Requirement: Window semantics are those of the graph build

Every row SHALL be read as its last value within `(At - Window, At]`. A pod or controller seen at any point in the window SHALL take part, even if it was gone by `At`. When the window holds several controller owners, instance labels or tracking-ids for one object, the pick SHALL be the build's lexically-smallest rule, not the latest value.

#### Scenario: Pod that ended inside the window

- **WHEN** pod `shop/job-1` and its Job's instance label were last reported 20 minutes before `At` and the window is one hour
- **THEN** the result maps `shop/job-1` to the Job's Application

#### Scenario: Label changed inside the window

- **WHEN** Deployment `web` carried instance label `a-app` and then `b-app` within the window
- **THEN** the result maps `web`'s pods to `a-app`, the lexically smallest, not the latest

#### Scenario: Tracking-id changed inside the window

- **WHEN** under the annotation source Deployment `web` carried tracking-id `a-app:apps/Deployment:shop/web` and then `b-app:apps/Deployment:shop/web` within the window
- **THEN** the result maps `web`'s pods to `a-app`, the lexically smallest, not the latest

### Requirement: Any batch query failure fails the lookup

Any upstream query error SHALL fail the call with an error naming the query's metric and SHALL NOT return a partial result. No failed read SHALL be treated as an absent value. The caller's context SHALL bound the whole call, and its cancellation SHALL return the context's error.

#### Scenario: Job label read fails

- **WHEN** the `kube_job_labels` read errors while resolving a Job-owned pod
- **THEN** the call returns an error naming `kube_job_labels` and no result

#### Scenario: Job annotation read fails

- **WHEN** under the annotation source the `kube_job_annotations` read errors while resolving a Job-owned pod
- **THEN** the call returns an error naming `kube_job_annotations` and no result

#### Scenario: One chunk of the pod-owner read fails

- **WHEN** the requested pods split into two pod-owner chunks and the second fails
- **THEN** the call returns an error naming `kube_pod_owner` and no result

### Requirement: Batch resolution equals the graph build

For the same upstream data, window, composed cluster identity and selected source, the Application the batch returns for a pod SHALL equal the one the graph build attaches to that pod node, and the one the single-pod lookup returns when given the same `az` and `env`. The rules are the controller-owner pick, the ReplicaSet collapse, the pick among a controller's values in the selected source, and the Job to CronJob hop.

#### Scenario: Deployment-managed pod

- **WHEN** pod `web-abc` is owned by ReplicaSet `web-7d9`, owned by Deployment `web` carrying instance label `shop-app`
- **THEN** the result maps `shop/web-abc` to `shop-app`

#### Scenario: CronJob-managed pod

- **WHEN** a pod is owned by Job `nightly-29`, which carries no instance label and is controlled by CronJob `nightly` carrying instance label `batch-app`
- **THEN** the result maps the pod to `batch-app`

#### Scenario: Job label wins over its CronJob

- **WHEN** a pod's Job carries its own instance label `job-app` and its CronJob carries a different one
- **THEN** the result maps the pod to `job-app`

#### Scenario: Job annotation wins over its CronJob

- **WHEN** under the annotation source a pod's Job carries its own tracking-id `job-app` and its CronJob carries a different one
- **THEN** the result maps the pod to `job-app`

#### Scenario: Owner kind without an annotation family

- **WHEN** a pod's controller owner is a `ReplicationController`
- **THEN** the pod is absent from the result

#### Scenario: Same answer as the single-pod lookup

- **WHEN** the batch and the single-pod lookup are run with the same `az`, `env`, cluster, instant, window and selected source over the same data, which includes a ReplicaSet with two Deployment owner rows and a malformed tracking-id
- **THEN** the batch result for each pod equals the single-pod lookup's answer, an empty answer being an absent entry

#### Scenario: Only the selected source is read

- **WHEN** Deployment `shop/web` carries label value `web-prod` and tracking-id `storefront:apps/Deployment:shop/web`
- **THEN** the batch, the single-pod lookup and the graph all give its pods `web-prod` under the label source and `storefront` under the annotation source

#### Scenario: Nothing falls back to the annotation

- **WHEN** under the label source Deployment `shop/web` carries a tracking-id and no instance label
- **THEN** its pods are absent from the result and no annotation query is issued
