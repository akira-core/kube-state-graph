# Deployment preconditions — kube-state-metrics

The graph can read **30** `kube_*` series, and one deployment reads **22** of
them: the ArgoCD Application comes from eight `kube_*_labels` families (the
default) or from eight `kube_*_annotations` families, never from both. They come
from **eleven** kube-state-metrics collectors, which need `list` + `watch` on
**eleven** resource kinds and nothing else — no `get`, no `secrets`, no `configmaps`, no write verb.

Six collectors carry the graph itself. The other five
(`deployments`, `statefulsets`, `daemonsets`, `jobs`, `cronjobs`) exist **solely
to resolve pod ArgoCD Applications** and are individually optional — omit any of
them and the graph is unchanged except that pods of that controller kind carry
no `data.application`.

This document is the install-side companion to the *Topology metrics* table in
`README.md` and the complete catalog in
[`upstream-metrics.md`](upstream-metrics.md), which lists every name the
builder queries — 54 graph-input series (kube-state-metrics, Harvest, kubelet,
service-graph, `ALERTS`) plus the `up` diagnostic probe.

## Series → collector → RBAC

| KSM collector (`--resources`) | API group / resource | Series the graph reads |
|---|---|---|
| `pods` | `""` / `pods` | `kube_pod_info`, `kube_pod_owner`, `kube_pod_container_info`, `kube_pod_spec_volumes_persistentvolumeclaims_info` |
| `nodes` | `""` / `nodes` | `kube_node_info`, `kube_node_labels`, `kube_node_status_addresses`, `kube_node_status_condition`. `GET /v1/node-detail` also reads `kube_node_status_capacity` |
| `services` | `""` / `services` | `kube_service_info`, `kube_service_labels` or `kube_service_annotations` |
| `persistentvolumeclaims` | `""` / `persistentvolumeclaims` | `kube_persistentvolumeclaim_info`, `kube_persistentvolumeclaim_labels` or `kube_persistentvolumeclaim_annotations` |
| `replicasets` | `apps` / `replicasets` | `kube_replicaset_owner`, `kube_replicaset_labels` or `kube_replicaset_annotations` |
| `endpointslices` | `discovery.k8s.io` / `endpointslices` | `kube_endpointslice_endpoints`, `kube_endpointslice_labels` |
| `deployments` | `apps` / `deployments` | `kube_deployment_labels` or `kube_deployment_annotations` |
| `statefulsets` | `apps` / `statefulsets` | `kube_statefulset_labels` or `kube_statefulset_annotations` |
| `daemonsets` | `apps` / `daemonsets` | `kube_daemonset_labels` or `kube_daemonset_annotations` |
| `jobs` | `batch` / `jobs` | `kube_job_owner`, `kube_job_labels` or `kube_job_annotations` |
| `cronjobs` | `batch` / `cronjobs` | `kube_cronjob_labels` or `kube_cronjob_annotations` |

Of each "or" pair, `--application-source=label` (the default) reads the first
and `annotation` the second.

Everything else KSM can collect — secrets, configmaps, ingresses, storageclasses,
horizontalpodautoscalers, resourcequotas, certificatesigningrequests, … — is
**unused**. The `storageclass`
node type was removed; a claim's StorageClass name is read from
`kube_persistentvolumeclaim_info`, not from the `storageclasses` collector.

Pod phase / restart counts / container resource requests are not read either: the
graph carries no pod health signal from KSM.

## Helm values

Chart: [`prometheus-community/kube-state-metrics`](https://github.com/prometheus-community/helm-charts/tree/main/charts/kube-state-metrics).
Value keys below are verified against **chart 8.4.0 / KSM appVersion 2.20.0**; the
`endpointslices` collector needs KSM ≥ v2.7. The chart really does spell its two
allowlists inconsistently — `metricLabelsAllowlist` (lowercase `l`) vs
`metricAnnotationsAllowList` (capital `L`) — that is not a typo here.

```yaml
# ksm-values.yaml — minimal kube-state-metrics for kube-state-graph, with the
# default --application-source=label.

# The chart's ClusterRole template is generated FROM this list, so trimming the
# collectors is what trims the RBAC. Eleven collectors cover all 30 series;
# the last five serve pod ArgoCD Applications only and can be dropped
# individually (see "Pod ArgoCD Application" below).
collectors:
  - endpointslices
  - nodes
  - persistentvolumeclaims
  - pods
  - replicasets
  - services
  # Pod ArgoCD Application only — drop any of these and pods of that controller
  # kind carry no data.application. Nothing else in the graph changes.
  - cronjobs
  - daemonsets
  - deployments
  - jobs
  - statefulsets

# Optional cardinality guard: expose only the series this server reads. Drop this
# block if other consumers scrape the same KSM.
metricAllowlist:
  - kube_pod_info
  - kube_pod_owner
  - kube_pod_container_info
  - kube_pod_spec_volumes_persistentvolumeclaims_info
  - kube_node_info
  - kube_node_labels
  - kube_node_status_addresses
  - kube_node_status_condition
  - kube_service_info
  - kube_persistentvolumeclaim_info
  - kube_replicaset_owner
  - kube_endpointslice_endpoints
  - kube_endpointslice_labels
  # ArgoCD Application. Under --application-source=annotation, list the eight
  # kube_*_annotations names instead of the eight kube_*_labels ones.
  - kube_job_owner
  - kube_deployment_labels
  - kube_statefulset_labels
  - kube_daemonset_labels
  - kube_replicaset_labels
  - kube_job_labels
  - kube_cronjob_labels
  - kube_service_labels
  - kube_persistentvolumeclaim_labels
  # GET /v1/node-detail only; no graph build reads it.
  - kube_node_status_capacity

# Labels and annotations that are NOT KSM defaults.
metricLabelsAllowlist:
  # REQUIRED for service-selects-pod edges: joins an EndpointSlice to its Service.
  # Without it kube_endpointslice_labels carries no label_kubernetes_io_service_name
  # and a `service` node has no edge to its backing pods.
  - endpointslices=[kubernetes.io/service-name]
  # ArgoCD Application (data.application) under the default
  # --application-source=label: on service / PVC nodes and — through the pod's
  # controller — on pod nodes. The flag is per-resource, so each line can be
  # dropped on its own; without it objects of that kind have no Application. See
  # "Pod ArgoCD Application" below for which families are worth their cardinality.
  - services=[app.kubernetes.io/instance]
  - persistentvolumeclaims=[app.kubernetes.io/instance]
  - deployments=[app.kubernetes.io/instance]
  - statefulsets=[app.kubernetes.io/instance]
  - daemonsets=[app.kubernetes.io/instance]
  - replicasets=[app.kubernetes.io/instance]
  - jobs=[app.kubernetes.io/instance]
  - cronjobs=[app.kubernetes.io/instance]
  # Optional: propagates node labels into a node entry's data.labels.
  # - nodes=[topology.kubernetes.io/zone,topology.kubernetes.io/region]

# Only for --application-source=annotation, which reads these entries instead of
# the eight app.kubernetes.io/instance ones above. The default source reads none
# of them.
# metricAnnotationsAllowList:
#   - services=[argocd.argoproj.io/tracking-id]
#   - persistentvolumeclaims=[argocd.argoproj.io/tracking-id]
#   - deployments=[argocd.argoproj.io/tracking-id]
#   - statefulsets=[argocd.argoproj.io/tracking-id]
#   - daemonsets=[argocd.argoproj.io/tracking-id]
#   - replicasets=[argocd.argoproj.io/tracking-id]
#   - jobs=[argocd.argoproj.io/tracking-id]
#   - cronjobs=[argocd.argoproj.io/tracking-id]

# Generate RBAC from `collectors` above.
rbac:
  create: true

# Sharding adds a namespaced Role (`pods` get + name-scoped `statefulsets`
# get/list/watch) and the graph does not benefit from it. Leave off unless the
# cluster forces it.
autosharding:
  enabled: false
```

```bash
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
helm upgrade --install kube-state-metrics prometheus-community/kube-state-metrics \
  --namespace monitoring --create-namespace \
  -f ksm-values.yaml
```

## The ClusterRole this produces

Audit target for the values above — and the role to supply by hand when binding
an externally-managed one. Note the chart guard is
`rbac.create == true && !rbac.useExistingRole`: to reuse an existing role, keep
`rbac.create: true` and set `rbac.useExistingRole: <name>`. `rbac.create: false`
skips the ServiceAccount binding as well, leaving KSM unauthorised.

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: kube-state-metrics
rules:
  - apiGroups: [""]
    resources:
      - nodes
      - pods
      - services
      - persistentvolumeclaims
    verbs: ["list", "watch"]
  - apiGroups: ["apps"]
    resources:
      - replicasets
      # Pod ArgoCD Application only.
      - deployments
      - statefulsets
      - daemonsets
    verbs: ["list", "watch"]
  - apiGroups: ["batch"]
    # Pod ArgoCD Application only.
    resources: ["jobs", "cronjobs"]
    verbs: ["list", "watch"]
  - apiGroups: ["discovery.k8s.io"]
    resources: ["endpointslices"]
    verbs: ["list", "watch"]
```

Drop the `batch` rule and the three `apps` entries marked *Pod ArgoCD
Application only* — together with their collectors — if pod-level
`data.application` is not wanted; nothing else in the graph depends on them.

`list` + `watch` is the informer contract — KSM lists once and then watches, so
neither verb can be dropped. `get` is never used. The role must stay cluster-wide:
`nodes` is cluster-scoped, and the graph is an estate-wide view, so a
`--namespaces`-restricted KSM silently truncates it. Keep the chart default
`rbac.useClusterRole: true` — setting it to `false` emits one namespaced `Role`
per entry in `.Values.namespaces` instead, which cannot grant `nodes`.

The collector list can also be edited in place with `collectorsExclude` /
`collectorsExtra`, which layer onto `.Values.collectors` rather than onto KSM's
own defaults. Spelling out the eleven wanted collectors is the clearer form here:
the RBAC is a direct read of that list.

## What KSM cannot supply — `cluster`, `az`, `env`

Every ID in the graph is cluster-scoped (`<cluster>/<uid>`, `<cluster>/<node>`,
`<cluster>/<namespace>/<claim>`), and the `az` / `env` request filters are pushed
upstream as **raw** label matchers (`az="…"`, `env="…"`, configurable per key via
`--az-label` / `--env-label`). None of these three is a KSM label:

- KSM emits no `cluster` label. The scraping agent must stamp one per source
  cluster — `external_labels` on `vmagent` / Prometheus, or the remote-write
  path into the centralised VictoriaMetrics. A series without it lands in the
  `unknown` bucket, addressable as `?cluster=unknown`.
- `az` / `env` must likewise be agent-stamped **external** labels. A node label
  exposed through `metricLabelsAllowlist` arrives as `label_topology_kubernetes_io_zone`
  on `kube_node_labels` **only** — it reaches neither the pod/claim/service series
  nor the kubelet family, so it cannot serve as the `--az-label` key.
- The precondition is per-family: kube-state-metrics **and** kubelet must both
  carry the configured `az` / `env` labels. A family that does not matches
  nothing under those filters, and since the default projection keeps only
  connectivity-connected workload, one missing label can empty a filtered graph
  rather than thin it. The build logs `selector_family_empty` (Warn) when KSM
  matched but kubelet returned nothing. Harvest carries neither
  matcher and needs neither label: `az` only selects which `harvest` backend is
  asked (see `netapp-harvest-preconditions.md`). It is never named by that Warn:
  an empty Harvest read is also what a deployment without NetApp storage returns.

**The two labels also define cluster IDENTITY**, not just the filters. A
Kubernetes cluster is `<az>-<env>-<cluster>`, because the raw name is reused
across zones and environments and keying on it alone merges two estates into
one id space. The identity is composed from the four families that mint
cluster-labelled entities — `kube_pod_info`, `kube_node_info`,
`kube_service_info`, `kube_pod_spec_volumes_persistentvolumeclaims_info` — and
every other family (kubelet, owner, label, annotation, and the service-graph
trace label) resolves against that table:

- carries both labels → composes its own identity;
- lacks one or both, and its raw name maps to exactly one identity → adopts it;
- otherwise → stands as its own cluster under the raw name and joins nothing,
  logging one aggregated `cluster_identity_unresolved` per metric.

So an estate that stamps the pair on SOME families and not others still joins
while each raw name is unambiguous, and breaks visibly (an orphan cluster plus
that Warn) once one name spans two zones. Stamp both labels on every
kube-state-metrics and kubelet family. A family whose pair DISAGREES with the
entity families composes a different identity and joins nothing — every
stamper must agree exactly, the same rule the filters already require.

Sanity check — one row per cluster, all three labels populated:

```promql
count by (cluster, az, env) (kube_pod_info)
```

## Pod ArgoCD Application comes from the pod's controller

ArgoCD marks the resources it **applies** — the Deployment, StatefulSet,
DaemonSet, CronJob — and **not** the pods a controller spawns. Services and PVCs
are therefore straightforward: they are ArgoCD-managed objects themselves, so
`kube_service_labels` / `kube_persistentvolumeclaim_labels`, or the
`_annotations` families of the same names, carry the value directly.

For pods the value is joined from the pod's **controller**. The reader keys on
`(cluster, namespace, owner_kind, owner_name)` — the controller owner it has
already resolved for `data.owner`, with the ReplicaSet skipped to its
Deployment — against the controller's family in the selected source:

| Pod's resolved owner kind | `label` source (default) | `annotation` source | Identity label |
|---|---|---|---|
| `Deployment` | `kube_deployment_labels` | `kube_deployment_annotations` | `deployment` |
| `StatefulSet` | `kube_statefulset_labels` | `kube_statefulset_annotations` | `statefulset` |
| `DaemonSet` | `kube_daemonset_labels` | `kube_daemonset_annotations` | `daemonset` |
| `ReplicaSet` (bare, no owning Deployment) | `kube_replicaset_labels` | `kube_replicaset_annotations` | `replicaset` |
| `Job` | `kube_job_labels` | `kube_job_annotations` | `job_name` |
| `CronJob` (via the hop below) | `kube_cronjob_labels` | `kube_cronjob_annotations` | `cronjob` |

**One source, no fallback.** `--application-source` / `KSG_APPLICATION_SOURCE`
is `label` (default) or `annotation`, for pods, Services and claims alike. Under
`label` the `label_app_kubernetes_io_instance` value is the Application, taken
verbatim. Under `annotation` it is the segment of the tracking-id before its
first `:`. The other source is neither queried nor used: where the selected one
gives nothing (no series, no allowlist entry, an empty value), the object has no
Application of its own.

**Choosing the source.** `label` needs the eight `app.kubernetes.io/instance`
entries of `--metric-labels-allowlist` above, and `annotation` the eight
tracking-id entries of `--metric-annotations-allowlist`. A `metricAllowlist` must
let the series of the selected source through as well. Set `annotation` where
ArgoCD tracks resources by annotation
(`application.resourceTrackingMethod` in `argocd-cm`, the default since ArgoCD
3.0) and the label holds something else: Helm charts commonly set
`app.kubernetes.io/instance` to the release name. A label value also ends at 63
characters, so a longer Application name is cut there; `annotation` avoids it.

**`az` / `env` on these series.** The Application families are matched by `az` /
`env` like every other `kube_*` series. A series that lacks those external
labels matches no filtered request, which then shows no Application for that
object, while an unfiltered `/v1/graph` can still read it: stamp them on these
families too.

The Job families' identity label is **`job_name`**, not `job` —
kube-state-metrics avoids Prometheus' reserved `job` target label.

**The Job → CronJob hop.** The Kubernetes CronJob controller copies only
`spec.jobTemplate.metadata` annotations onto the Jobs it creates, never the
CronJob object's own annotations, so ArgoCD's tracking-id never reaches a Job.
When a Job has no Application of its own in the selected source,
`kube_job_owner` resolves it to its owning CronJob and the CronJob's Application
is used. A Job ArgoCD manages
directly keeps its own Application — the hop runs only on a miss. The hop is
**resolution-only**: a CronJob-managed pod's `data.owner` still names the Job.

Under `label`, a Job more often has a value of its own: labels in
`spec.jobTemplate.metadata` reach the Jobs, and Helm charts commonly set
`app.kubernetes.io/instance` there. That value decides before the CronJob's. In
the same way a claim created from a StatefulSet's volume claim template can carry
the label, which decides before the Application of its pods.

The hop is **suppressed for a build in which the selected source's Job query
(`kube_job_labels` or `kube_job_annotations`) itself errored** (that family
degrades on `/v1/graph` rather than failing the request — see
`docs/upstream-metrics.md`). A miss is only evidence that a Job has no
Application of its own when the family was actually read, so while the leg is
degraded, CronJob-managed pods carry no `data.application` instead of being attributed to
their CronJob.

**Kinds that cannot be covered.** `ReplicationController` has no
label or annotation family in kube-state-metrics, and third-party CRD
controllers (argo-rollouts `Rollout`, OpenKruise `CloneSet`, …) have none
either; for `Node` (static / mirror pods) the server reads no Application. Pods owned by those kinds
keep their `owner` and carry no `application`.

**Nothing here is required.** Absence degrades gracefully and **per family**,
because both allowlists are per-resource: enable `deployments`
alone and Deployment-managed pods get Applications while every other kind stays
absent. A pod with no Application carries no `data.application` and no
`application` compound group; the only knock-on is the PVC *inheritance* path
(an app-less PVC borrows the lexically-smallest Application among its mounting
pods), which then has nothing to borrow.

**Cardinality.** The ReplicaSet and Job families of the selected source are the
two expensive ones — old ReplicaSets are retained under a Deployment's
`revisionHistoryLimit`, and Jobs accumulate under a CronJob's history limits —
and the ReplicaSet family is only ever consulted for a **bare** ReplicaSet, since
the normal case is already collapsed to its Deployment. Under `label` they cost
more: a ReplicaSet copies its Deployment's pod template labels, so every retained
one can carry the instance label. If you run no
ArgoCD-managed bare ReplicaSets or Jobs, omit those two entries from
`metricLabelsAllowlist` or `metricAnnotationsAllowList` (and, if you also run
`metricAllowlist`, drop the two series from it) and pay nothing —
kube-state-metrics emits an empty family when nothing is
allowlisted for that resource. Do **not** drop the `replicasets` or `jobs`
*collectors* to achieve this: `replicasets` also carries `kube_replicaset_owner`,
without which the ReplicaSet → Deployment owner skip stops and every
Deployment-managed pod loses both its `data.owner` collapse and its Application,
and `jobs` also carries `kube_job_owner`, without which the Job → CronJob hop
stops and CronJob-managed pods lose their Application. The per-resource
allowlist is the lever; the API server has no knob, because which families are
worth their cardinality is a deployment-shaped question.

**A note for deployments migrating off a custom exporter.** An earlier
arrangement had a customised exporter copy each pod's tracking-id annotation onto
`kube_pod_owner` as an `argocd_tracking_id` label. That label is **no longer
read**. It never had a stock producer — both allowlist flags write only to their
own metric family (`--metric-labels-allowlist` adds `label_*` to
`kube_<resource>_labels`, `--metric-annotations-allowlist` adds `annotation_*` to
`kube_<resource>_annotations`) and neither can enrich `kube_pod_owner`, while
scrape-time `metric_relabel_configs` rewrites one series in isolation and cannot
join a value in from another. Configure the families of one Application source
above instead.

## HA and duplicate series

Running two KSM replicas (or a rollout landing inside the query window) yields
duplicate series that differ only in target labels. The builder is
duplicate-tolerant by construction: nodes dedupe by `(cluster, node)`, pod→PVC
bindings by `(PodID, PVCID)`, and duplicates that differ only in target labels
carry the same facts into every join, so the response stays byte-identical. No `honor_labels` or
deduplication rule is required for correctness.

## Verifying an install

Against the centralised VictoriaMetrics, per source cluster:

```promql
# 1. All 22 series the selected Application source leaves in use are present, and
#    the `cluster` external label is stamped.
count by (__name__, cluster) (
  {__name__=~"kube_(pod|node|service|endpointslice|persistentvolumeclaim|replicaset|deployment|statefulset|daemonset|job|cronjob)_.+"}
)

# 2. The one REQUIRED non-default label — empty result means no
#    service-selects-pod edges: a `service` node has no edge to its pods.
count(kube_endpointslice_labels{label_kubernetes_io_service_name!=""})

# 3. Optional instance labels, read under the default --application-source=label:
#    service / PVC nodes, then one probe per controller kind for pod nodes. An
#    empty result for a family is not an error: objects of that kind have no
#    Application of their own. Grouped by az / env: a row without them is
#    invisible to a filtered request.
count by (az, env) (kube_service_labels{label_app_kubernetes_io_instance!=""})
count by (az, env) (kube_persistentvolumeclaim_labels{label_app_kubernetes_io_instance!=""})
count by (az, env) (kube_deployment_labels{label_app_kubernetes_io_instance!=""})
count by (az, env) (kube_statefulset_labels{label_app_kubernetes_io_instance!=""})
count by (az, env) (kube_daemonset_labels{label_app_kubernetes_io_instance!=""})
count by (az, env) (kube_replicaset_labels{label_app_kubernetes_io_instance!=""})
count by (az, env) (kube_job_labels{label_app_kubernetes_io_instance!=""})
count by (az, env) (kube_cronjob_labels{label_app_kubernetes_io_instance!=""})

# 4. Optional ArgoCD annotations, read under --application-source=annotation
#    instead of the labels of probe 3.
count(kube_service_annotations{annotation_argocd_argoproj_io_tracking_id!=""})
count(kube_persistentvolumeclaim_annotations{annotation_argocd_argoproj_io_tracking_id!=""})
count(kube_deployment_annotations{annotation_argocd_argoproj_io_tracking_id!=""})
count(kube_statefulset_annotations{annotation_argocd_argoproj_io_tracking_id!=""})
count(kube_daemonset_annotations{annotation_argocd_argoproj_io_tracking_id!=""})
count(kube_replicaset_annotations{annotation_argocd_argoproj_io_tracking_id!=""})
count(kube_job_annotations{annotation_argocd_argoproj_io_tracking_id!=""})
count(kube_cronjob_annotations{annotation_argocd_argoproj_io_tracking_id!=""})

# 5. The Job → CronJob hop that CronJob-managed pods depend on.
count(kube_job_owner{owner_kind="CronJob",owner_is_controller="true"})

# 6. az / env reach the pod family too, not just nodes.
count by (az, env) (kube_pod_info)
```

The probes in step 3, the six controller probes in step 4 and the one in step 5
carry the fixed matcher the builder itself issues, so the
`raw_series_counts` debug map counts **labelled** objects for the eight label
families, **annotated** objects for the six controller-annotation families and
**CronJob-controlled** Jobs for `kube_job_owner`,
not every object of that kind. Once a resource IS allowlisted,
kube-state-metrics emits one series per object of that kind whether or not
the object holds the label or annotation; the fixed matcher drops the rest
before it is counted. (It saves nothing on an **un**-allowlisted
resource — as noted above, KSM already emits an empty family
for one.)

The cost is that `0` is **ambiguous** and cannot, on its own,
tell an install fault from an ordinary state. A `0` means any of:

- the collector is off / not scraped / RBAC-blocked (the install fault),
- the per-resource `--metric-labels-allowlist` (or, for an annotation family,
  `--metric-annotations-allowlist`) entry is missing,
- there simply are no ArgoCD-managed workloads of that kind (no CronJob-owned
  Jobs, for step 5),
- the request's own `?az=` / `?env=` / `?cluster=` / `?namespace=` narrowed
  the family to nothing, **or**
- for the ReplicaSet and Job families of the selected source only, the query
  errored on a `/v1/graph` build and the leg degraded to an empty vector — look for the
  `optional topology query failed; continuing with empty vector` Warn.

Probe 1 (all 22 series present) narrows it down, because it queries the bare
family names with no matcher: a family it returns rules out the first two
causes; a family it does not return means one of those two, or a cluster with no
object of that kind.
