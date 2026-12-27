## Context

See `proposal.md` for the motivation. What shapes the design:

- One function, `resolveOwnerApplication` (`pkg/build/topology_owners.go`), states the controller chain for the graph builds and all lookups. The builds answer it from indexes, the single-pod lookup with queries.
- A pod's owner is already collapsed from ReplicaSet to Deployment when its Application is looked up, so `kube_deployment_labels` needs no extra hop.
- `/v1/storage-graph` and `/v1/k8s-graph` read controllers by name in a fixed number of rounds and fail on any query error except `ALERTS`.
- The user's store holds the label for Deployments, StatefulSets and CronJobs, holds `kube_replicaset_owner` and `kube_job_owner`, and has no `kube_daemonset_labels`. It is not known whether it holds the label for Services and claims.
- In kube-state-metrics, `created_by_kind` and `created_by_name` name the pod's direct controller, the same object as `kube_pod_owner{owner_is_controller="true"}`. Old versions write `<none>` where there is none.
- `/v1/node-detail` has not been in a release.

## Goals / Non-Goals

**Goals:**

- One rule for every endpoint and lookup, stated once in the code.
- `annotation` reproduces today's queries and graph bodies exactly.
- No additional round on the graph endpoints.

**Non-Goals:**

- A configurable label key. ArgoCD allows another one, but the fixed selectors of this service are a contract.
- `kube_replicaset_labels` and `kube_job_labels`. They hold one row per retained object and help only bare ReplicaSets and hand-made Jobs.
- `kube_daemonset_labels`, `kube_service_labels`, `kube_persistentvolumeclaim_labels`. The first is absent from the store and the other two are unconfirmed; each can be added later by the same pattern.
- A warning when label and annotation differ.
- The pod's owner in the node detail. It is resolved only to find the Application, and the user does not need it in the answer.

## Decisions

### 1. The label decides per controller, before the hop

For each controller: its label, else its annotation. A Job is settled completely before its CronJob is consulted. Alternatives: pooling both values and taking the smallest (an annotation `alpha` would beat a label `web`); all labels of the chain before all annotations (a CronJob's label would override the annotation of a directly managed Job).

### 2. Both sources are read in the same round

Reading annotations only for controllers without a label would save rows but add a round to `/v1/storage-graph` and `/v1/k8s-graph`, whose round counts are pinned. The single-pod lookup is sequential already, so it stops at a label hit.

### 3. A failed label query: fallback on `/v1/graph`, error elsewhere

The user asked for the annotation when the label fails. `/v1/graph` therefore treats the three legs as optional and names a failed one in `DegradedInputs`, so an embedder does not store the body. This is the one degrade that can show a different value instead of none. On `/v1/storage-graph` the `application=` root would silently lose pods, so it, `/v1/k8s-graph` and the lookups keep failing. An empty answer is not a failure and always falls back.

### 4. The `application=` root generates from both sources and judges once

Stage 1 reads the annotation families by tracking-id as today and the label families by exact value, and unites the names per kind. The later stages do not change. The pods are then resolved by the ordinary rule and the projection keeps those whose final Application is a root. A Deployment labelled `a` and annotated `b` is loaded for `application=b` and dropped. The label split never needs more chunks than the tracking-id split, so the existing cap covers it.

### 5. The setting is an enum whose zero value is `label`

`build.ApplicationSource` goes on `build.Options`, `kubegraph.Options` and the four lookup request types, so existing Go callers follow the server's default. `build.New` and `kubegraph.New` cannot return an error, so an unknown value is rejected per call: `Builder.Build` and `buildStorage` (which also serves `BuildK8s`) check it first, before the service-graph prefetch, and return a typed error as `BuildStorageWith` does for a bad roll-up; `ReadTopology` and the lookups check it in their own validation.

Under `annotation` no label query is issued. For the first wave of `/v1/graph` the read builds a new skip map on its local copy of the plan (`fullPlan.skip` is nil, so cloning it would not do), and the launch and the tally then use the same plan. The by-reference reads check the source. The setting is engine configuration, so it stays out of `CacheKey`, like the label keys.

### 6. Node detail finds the direct controller in the rows it already has

Discovery returns `created_by_kind` and `created_by_name` for each pod on the node, so no `kube_pod_owner` query is needed and the controller is that of the pod that ran on this node. It stays inside the read: neither the Go result nor the body carries it. The controller reads reuse `controllerReads`: one round with the ReplicaSet and Job owners, the annotations, the labels and the guessed Deployment and CronJob names, and a second for the names the guess missed. The reads start in the same errgroup when discovery returns, if it lists between 1 and 1000 pods, and are evaluated at `end` over the window plus one lookback, the span the pod list covers. Pods known only from usage series have no known controller and need no read. Alternative: `kube_pod_owner` by pair, one more round with 10 or more queries on a full node.

The two sources can differ only when a pod name was recreated under another controller in the window.

### 7. Node detail errors have two names

The shared read helper cancels everything in one call when one family fails, so each label family is read by its own call, under the errgroup's context, with its own recorded error. A family that fails in either round contributes no rows; the other label families stay in use, and neither side cancels the other. `application_labels` means the annotation answered for at least one kind. Any other failure is `controllers`, and no pod then has an Application: with an incomplete chain the answer could be the wrong one. The controller reads never return an error to the group, so they cannot cancel a figure.

### 8. `NodeDetailQuerier` gains `Instant`

The controller reads are instant queries. The interface is unreleased and `*promql.Router` already satisfies it. A type assertion instead would leave a querier for which Applications silently disappear. The router is bound to the request's zone once, as in the batch lookup.

### 9. `BodyVersion` is raised

A complete body can change for the same request and data. The goldens are built by hand and do not move, so no test forces the raise.

## Risks / Trade-offs

- [The label holds a Helm release name where ArgoCD tracks by annotation, its default since 3.0] → `BREAKING.md` says how to check (`application.resourceTrackingMethod` in `argocd-cm`) and to set `annotation`.
- [A label value ends at 63 characters, so a longer Application name is cut] → documented; `annotation` avoids it.
- [A pod can show its label's name and its Service or claim the annotation's] → documented; only where the two names differ.
- [Label series lack the `az` / `env` labels, so a filtered request falls back while an unfiltered one does not] → stated in the kube-state-metrics preconditions, with a probe query.
- [Old tests have no label series and pass either way] → new fixtures make the two sources disagree.
- [A missed place that builds its own options would use `label` although `annotation` was set] → the setting is tested on every endpoint and lookup.

## Migration Plan

1. Before the upgrade, compare the label and the annotation in the store with the query in `BREAKING.md`.
2. If they name different Applications and the annotation is right, set `KSG_APPLICATION_SOURCE=annotation`.
3. If the `ksm` and `kubelet` series live in one store, that backend needs `families: [kubelet, ksm]`.

Rollback: set `annotation`, or deploy the previous version. Embedders who change the setting change their cache namespace.

## Open Questions

None that block the work. Whether the user's ArgoCD tracks by label decides only which value of the setting suits them.
