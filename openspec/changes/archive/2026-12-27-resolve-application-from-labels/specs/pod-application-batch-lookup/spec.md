# Spec Delta

## MODIFIED Requirements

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
- **THEN** upstream self-metrics gain observations only under the fixed names of `kube_pod_owner`, `kube_replicaset_owner`, `kube_job_owner`, the three controller-label and the six controller-annotation queries, none carrying a pod, namespace or cluster name

#### Scenario: Querier without zone routing

- **WHEN** the querier answers instant queries but does not route by zone
- **THEN** every query is sent through it with the same matchers, and the result is the same as through a zone-routing querier holding the same data

### Requirement: Pods are read by pair in a fixed round order

The lookup SHALL read the requested pods' `kube_pod_owner` rows by `(namespace, pod)` pair first. It SHALL then read the controller families those rows name, labels and annotations together, by controller name. It SHALL issue at most one further round, for the Deployments and CronJobs the first controller round revealed and did not already read. An issued round SHALL read only names no earlier round of the same family read.

#### Scenario: Deployment guessed from the ReplicaSet name

- **WHEN** pod `web-7d9-x` is owned by ReplicaSet `web-7d9`, which is owned by Deployment `web` carrying a tracking-id
- **THEN** the lookup issues the pod-owner round and one controller round, which reads `kube_replicaset_owner` for `web-7d9` and both `kube_deployment_labels` and `kube_deployment_annotations` for `web`
- **AND** it issues no third round

#### Scenario: Guess misses

- **WHEN** ReplicaSet `api-5f` is owned by Deployment `backend`, so the name `api` guessed by dropping the ReplicaSet name's final `-` segment misses
- **THEN** a third round reads `kube_deployment_labels` and `kube_deployment_annotations` for `backend` only

#### Scenario: Ownerless pods

- **WHEN** no requested pod has a controller owner row
- **THEN** the lookup issues only the pod-owner round and returns an empty result

### Requirement: Batch resolution matches the graph build

For the same upstream data, window, composed cluster identity and Application source, the Application the batch returns for a pod SHALL equal the one the graph build attaches to that pod node, and the one the single-pod lookup returns when given the same `az` and `env`. The rules are the controller-owner pick, the ReplicaSet collapse, the label before the annotation, the tracking-id pick, and the Job to CronJob hop.

#### Scenario: Deployment-managed pod

- **WHEN** pod `web-abc` is owned by ReplicaSet `web-7d9`, owned by Deployment `web` carrying tracking-id `shop-app:apps/Deployment:shop/web`
- **THEN** the result maps `shop/web-abc` to `shop-app`

#### Scenario: CronJob-managed pod

- **WHEN** a pod is owned by Job `nightly-29`, which carries no tracking-id and is controlled by CronJob `nightly` carrying tracking-id `batch-app:batch/CronJob:shop/nightly`
- **THEN** the result maps the pod to `batch-app`

#### Scenario: Job annotation wins over its CronJob

- **WHEN** a pod's Job carries its own tracking-id `job-app` and its CronJob carries a different one
- **THEN** the result maps the pod to `job-app`

#### Scenario: Owner kind without an annotation family

- **WHEN** a pod's controller owner is a `ReplicationController`
- **THEN** the pod is absent from the result

#### Scenario: Same answer as the single-pod lookup

- **WHEN** the batch and the single-pod lookup are run with the same `az`, `env`, cluster, instant and window over the same data, which includes a ReplicaSet with two Deployment owner rows and a malformed tracking-id
- **THEN** the batch result for each pod equals the single-pod lookup's answer, an empty answer being an absent entry

#### Scenario: Label before annotation

- **WHEN** Deployment `shop/web` carries label value `web-prod` and tracking-id `storefront:apps/Deployment:shop/web`
- **THEN** the batch, the single-pod lookup and the graph all give its pods `web-prod`

### Requirement: Result holds only resolved pods

The result SHALL map `(namespace, pod)` to the pod's Application: the deciding controller's label value, or, where the label gives nothing, the segment of its winning tracking-id before the first `:`. It SHALL hold an entry only for a requested pod that resolves a non-empty Application. It SHALL NOT hold an empty value, and it SHALL NOT be nil on success.

#### Scenario: Mixed resolution

- **WHEN** a request names `shop/web-1`, which resolves `shop-app`, and `shop/static-1`, which has no controller owner
- **THEN** the result has exactly one entry, `shop/web-1` mapped to `shop-app`
