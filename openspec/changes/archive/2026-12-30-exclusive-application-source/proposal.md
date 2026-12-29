## Why

`ApplicationSource` offers `label` and `annotation`, but `label` is not one source: it reads the `app.kubernetes.io/instance` label of Deployments, StatefulSets and CronJobs, falls back to the `argocd.argoproj.io/tracking-id` annotation, and reads only the annotation for every other kind. One body can therefore mix names from both, and a caller cannot tell which source produced a value. The user wants a choice between two sources, made by one input of the Go packages, with `label` as the default.

## What Changes

- **BREAKING**: `label` reads labels only. The annotation is neither queried nor parsed, and nothing falls back to it.
- **BREAKING**: under `label`, DaemonSets, bare ReplicaSets, Jobs, Services and PersistentVolumeClaims take their Application from the instance label too (`kube_daemonset_labels`, `kube_replicaset_labels`, `kube_job_labels`, `kube_service_labels`, `kube_persistentvolumeclaim_labels`).
- **BREAKING**: on `/v1/graph` a failed label query is treated as the query of the same kind is under `annotation`: it fails the build, except for ReplicaSets and Jobs, which degrade.
- `annotation` keeps its queries and its bodies.
- The input does not change: `ApplicationSource` on `kubegraph.Options`, `build.Options` and the four lookup requests, and `--application-source` / `KSG_APPLICATION_SOURCE` on the server. The zero value stays `label`.
- A `/v1/graph` build issues 37 first-wave queries under either source (43 with a matched volume); `label` issued 40 and 46.
- A lost Job family suppresses the Job → CronJob hop under either source, on the node detail as well.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `cluster-topology-source`: the label families, the exclusive sources, their error classes, the hop, the `application=` recovery.
- `graph-api`: where `application` comes from on pods, Services and claims.
- `storage-graph-api`: the by-reference reads and the `application=` root of the selected source.
- `k8s-graph-api`: the controller and claim reads of the selected source.
- `node-detail`: the meaning of `application_labels`.
- `node-pod-usage`, `pod-application-lookup`, `pod-application-batch-lookup`: the families the lookups read.

## Impact

- Code: `pkg/promql` (five queries), `pkg/build` (plan, scoped reads, recovery, parse, lookups), comments and help text in `pkg/kubegraph`, `internal/config`, `internal/api`.
- `kubegraph.BodyVersion` is raised.
- Operators: `--metric-labels-allowlist` needs five more resources. A store that carries only the annotation shows no Application by default and needs `annotation`.
- Documents: `BREAKING.md`, the kube-state-metrics preconditions, the metric tables, the routing and lookup documents, both READMEs, `CLAUDE.md` and the rule files.
