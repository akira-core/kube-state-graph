# Proposal

## Why

The optional application-metadata metric has been presentation-only since `remove-app-metadata-pod-field`: it can fill six `omitempty` strings on `namespace` and `application` groups and change nothing else in a body. For that it carries its own query family, two settings with an eight-field label map, a read on each of the three graph endpoints, a degrade rule, a missing-label warning and about 770 lines of production code. The maintainers have decided to drop it; no client in this project's own frontend or panel reads the six fields.

## What Changes

- **BREAKING** The six group fields `data.namespace_owner`, `data.namespace_group`, `data.namespace_group_owner`, `data.namespace_alias`, `data.deployed_by` and `data.deployed_at` are removed from `/v1/graph`, `/v1/storage-graph` and `/v1/k8s-graph`. Every body equals the one the same build produces today with the metric unset.
- **BREAKING** `--app-metadata-metric` and `--app-metadata-labels` are removed. Passing either fails startup as an unknown flag. `KSG_APP_METADATA_METRIC` and `KSG_APP_METADATA_LABELS` are no longer read.
- **BREAKING** The `appmeta` query family is removed, leaving six. A routing table naming it is rejected as an unknown family: fatal at startup, and on a hot reload the previous table keeps serving.
- **BREAKING (Go API)** Removed with no deprecated shim:
  - `pkg/promql`: `AppMetadataSource`, the eight `DefaultAppMetadata*Label` constants, `RenderAppMetadata`, `RenderAppMetadataByNamespace`, `AppMetadataClusterMatcherCost`, `QAppMetadata`, `FamilyAppMeta`, and `FamilyServer` with `Router.Serves`, which only this feature used.
  - `pkg/build`: `Options.AppMetadata`, `Topology.NamespaceMetadata`, `Topology.ApplicationMetadata`.
  - `pkg/kubegraph`: `Options.AppMetadata`.
  - `pkg/graph`: `Graph.NamespaceMetadata`, `Graph.ApplicationMetadata`, `NamespaceMeta`, `ApplicationMeta`, `NamespaceRef`, `ApplicationRef`.
  - `pkg/cytoscape`: the six matching `NodeData` fields.
- **BREAKING (Go API)** A label query (`Router.QueryLabels`) can no longer declare family `appmeta`.
- `ALERTS` is again the only query whose upstream error does not fail `/v1/storage-graph` and `/v1/k8s-graph`.
- Unchanged: a pod's, Service's and PVC's `data.application` and the `application` compound groups, which come from the ArgoCD tracking-id annotations; `build.ResolvePodApplication`, `build.ResolvePodApplications` and `NodePodUsageRequest.ResolveApplications`; every other query, field, parameter and self-metric name.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `app-metadata-source`: every requirement is removed and the capability is retired.
- `graph-api`: remove "Namespace and application group metadata"; the pod `application` attribute no longer mentions the metric.
- `storage-graph-api`: remove the namespace-restricted metric read; groups carry no metadata; `ALERTS` is the only exception to failing closed.
- `k8s-graph-api`: remove the metric's degrade rule and its place in the read rounds; `ALERTS` is the only exception to failing closed.
- `cluster-topology-source`: the Application rules no longer mention the metric.
- `upstream-backend-routing`: six families instead of seven; `alerts` is the only optional one; `appmeta` is an unknown family.
- `metrics-label-query`: six declarable families; `appmeta` is rejected.
- `pod-application-lookup`, `pod-application-batch-lookup`: drop the clauses that exclude a metric that no longer exists.

## Impact

- **Code**: `internal/config`, `cmd/kube-state-graph`, `pkg/promql`, `pkg/build`, `pkg/graph`, `pkg/cytoscape`, `pkg/kubegraph`, and the annotations in `internal/api/handlers.go`. No interface in `.mockery.yaml` changes.
- **Wire**: a response-field removal inside v1. The repository convention treats non-additive schema changes as v2; `design.md` D1 records why this one is taken in v1. A deployment that never configured the metric sees no change.
- **Upstream load**: one query fewer per `/v1/graph` build with the metric configured; one or more fewer per storage or k8s build.
- **Tests**: the feature's own test files go; two goldens lose fields and one is deleted; the storage fan-out golden loses its `app_metadata` lines.
- **Docs**: `docs/BREAKING.md`, `docs/upstream-metrics.md`, `docs/upstream-backend-routing.md`, `docs/pod-application-lookup.zh-tw.md`, `README.md`, `README.zh-tw.md`, `CLAUDE.md`, `.claude/rules/{graph-model,storage-graph,upstream-queries}.md`, and regenerated Swagger.
- **Downstream, outside this repository**: `kube-state-graph-demo` passes both flags from its chart, declares `appmeta` in its routing table and asserts two of the fields in `verify.sh`. It must drop all three when it moves its submodule to this change, or the server will not start.
