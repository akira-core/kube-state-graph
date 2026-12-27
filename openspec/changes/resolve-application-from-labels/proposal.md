## Why

Pods get their ArgoCD Application only from the `argocd.argoproj.io/tracking-id` annotation of their controller. An estate whose store carries the `app.kubernetes.io/instance` label of its Deployments, StatefulSets and CronJobs, but not the annotation, shows no Application at all. The node detail, which exists to find the pod that disturbs a node, names pods but not their Application.

## What Changes

- **BREAKING**: a pod's Application comes from its controller's `app.kubernetes.io/instance` label first (`kube_deployment_labels`, `kube_statefulset_labels`, `kube_cronjob_labels`), and from the tracking-id annotation where the label gives nothing. Where the two differ, the reported Application changes.
- This holds for `/v1/graph`, `/v1/storage-graph` (the `application=` root included), `/v1/k8s-graph`, `/v1/node-detail` and the three Go lookups.
- `/v1/node-detail` reports `application` for each pod. It does not report the pod's owner.
- A new setting, `--application-source` / `KSG_APPLICATION_SOURCE`, takes `label` (default) or `annotation`. `annotation` restores today's queries and graph bodies. Go consumers get the same choice.
- On `/v1/graph` a failed label query falls back to the annotation and is reported as a degraded input. The endpoints that fail on any query error keep doing so.
- DaemonSets, Jobs, bare ReplicaSets, Services and PersistentVolumeClaims keep the annotation as their own source. A claim without one still inherits from its pods.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `cluster-topology-source`: the three label families, the label-before-annotation rule, the setting, the fallback on a failed label query.
- `graph-api`: the source of a pod's `application`.
- `storage-graph-api`: by-reference label reads; the `application=` root finds controllers by label and by annotation.
- `k8s-graph-api`: label reads in the same round as the annotation reads.
- `pod-application-lookup`, `pod-application-batch-lookup`, `node-pod-usage`: the same rule and the new query names.
- `node-detail`: `application` per pod, two new `failed_inputs` names, the query bound.
- `embedded-result-caching`: the setting is not part of the cache key.
- `upstream-backend-routing`: the label families belong to `ksm`.

## Impact

- **Operators**: kube-state-metrics needs `--metric-labels-allowlist=deployments=[app.kubernetes.io/instance],statefulsets=[app.kubernetes.io/instance],cronjobs=[app.kubernetes.io/instance]`. Without it nothing changes. Helm charts set the same label to the release name, so where ArgoCD tracks by annotation and the names differ, the release name is shown unless the setting is `annotation`.
- **Load**: three more queries on a `/v1/graph` build, in the existing wave. No extra round on any graph endpoint. A node detail gains at most two rounds.
- **Go consumers**: `build.NodeDetailQuerier` gains instant queries (not released yet). `kubegraph.BodyVersion` is raised, so stored bodies are not reused.
- **Code**: `pkg/promql`, `pkg/build`, `pkg/kubegraph`, `pkg/nodedetail`, `internal/config`, `internal/api`, `cmd`. No new dependency.
