# kube-state-graph

Traditional Chinese: [README.zh-tw.md](README.zh-tw.md).

A Go REST API server that returns a unified pod / node / PVC graph for one or
more Kubernetes clusters, including pod-UID-resolved RPC edges that may cross
cluster boundaries.

```
cluster A: kube-state-metrics ──┐
           service-graph source ┤
                                 │  (vmagent / Prometheus
cluster B: kube-state-metrics ──┤   with external_labels:
           service-graph source ┤   { cluster: "<name>" })
                                 │
       ...                       ├──► centralised VictoriaMetrics ◄── kube-state-graph
                                 │                                     (Prometheus HTTP API)
cluster N: kube-state-metrics ──┤
           service-graph source ─┘
```

## What it does

- Reads `kube_*` topology, Harvest / kubelet storage series, and
  `traces_service_graph_*` runtime metrics from a single centralised
  VictoriaMetrics, on demand for a caller-specified `[start, end]` time range.
  Every series the builder queries is listed in
  [`docs/upstream-metrics.md`](docs/upstream-metrics.md).
- Joins them into a multi-cluster graph keyed by cluster-scoped pod UIDs and
  node names.
- Returns the graph as Cytoscape.js JSON (`/v1/graph`), a storage-flow
  view of it (`/v1/storage-graph`), and the Kubernetes-only neighbourhood of a
  pod or node (`/v1/k8s-graph`).
- Summarises one Kubernetes node over the window (`/v1/node-detail`): the
  evidence for whether work on it was waiting, and which pods used it. See
  [Node detail](#node-detail).
- The set of clusters with data is the `clusters` field of any `/v1/graph`
  response.
- Builds the graph on every request — v1 ships **no built-graph or response
  cache** and **no HTTP cache validators** (`ETag` / `If-None-Match` / `304`).
  Upstream query results are cached in-process per backend store for a short
  TTL, and identical concurrent queries are coalesced (on by default; see
  [`docs/upstream-backend-routing.md`](docs/upstream-backend-routing.md)). A
  horizontally scalable cache mechanism for distributed deployment is
  anticipated as a future change. Caller-supplied
  `start` / `end` accept RFC 3339 or Unix seconds; the server enforces
  `end > start` and, only when `--max-window` is set, a maximum window length
  (`400 invalid_range`; off by default). There is no future-time guard.
  **Deployment precondition:** bounded query cost is delegated to
  VictoriaMetrics search limits — set `-search.maxQueryDuration` and
  `-search.maxSamplesPerQuery` (and `-search.maxPointsPerTimeseries`) on
  vmselect whatever `--max-window` says, because the window cap bounds only
  the requested window (an `io_delta=true` storage request reads twice it).
  Each of `cluster`, `namespace`, `az` and `env` accepts at most 100 distinct
  values (`400 invalid_scope`), and at most `--max-inflight-builds` `/v1/*`
  requests run at once per replica (default 32; past it `503 overloaded` with
  `Retry-After: 1`). The graph routes produce a deterministic body
  (`apiVersion`, `clusters`, `elements` only — no echoed time fields). Pod,
  node, and service IPs appear on the top-level `ipaddress` attribute, not in
  `labels`. Pods additionally carry typed `data` attributes — `owner`
  (`{kind, name}`), `application` (the ArgoCD Application, read from the
  controller's `app.kubernetes.io/instance` label, or from its tracking-id
  annotation under `--application-source=annotation`), and `containers`
  (`[{name, image}]`) — all `omitempty` and never inside `labels`.
- Narrows the build **at the source**: `cluster`, `namespace`, `az` and `env`
  are rendered into the upstream PromQL queries as label matchers, so
  VictoriaMetrics does the filtering before a sample crosses the wire. The
  service-graph series are deliberately read in full (see
  [Request filters](#request-filters)).

## Quick start

```bash
make build
./bin/kube-state-graph \
  --prom-url=http://victoria-metrics.example:8428 \
  --listen-addr=:8080
```

Then (`start` / `end` are Unix seconds; this form works on both macOS and Linux):

```bash
end=$(date -u +%s)
start=$((end - 300))
curl "http://localhost:8080/v1/graph?start=${start}&end=${end}" | jq '.elements'

# One namespace's storage topology, including workload with no traffic.
curl "http://localhost:8080/v1/graph?start=${start}&end=${end}&namespace=payments&prune=false" | jq '.elements'

# One zone / environment.
curl "http://localhost:8080/v1/graph?start=${start}&end=${end}&az=eu-west-1a&env=prod" | jq '.clusters'
```

When the server is started with API keys configured (`--api-keys-file` or
`--api-keys`), every `/v1/*` request must carry an `X-API-Key: <key>` header:

```bash
curl -H 'X-API-Key: my-secret-key' \
  'http://localhost:8080/v1/graph?start=2026-05-05T11:00:00Z&end=2026-05-05T12:00:00Z'
```

Health probes (`/livez`, `/readyz`), `/metrics`, and the docs routes
(`/openapi.*`, `/docs`) are exempt and require no key. With no keys configured
the middleware is a no-op and every route is open.

## Request filters

`GET /v1/graph` takes `start`, `end` (both required) plus five optional
parameters. Values within one parameter are OR-combined, different parameters
are AND-combined.

| Parameter | Applied | Notes |
|---|---|---|
| `cluster` | upstream **and** projection | Repeatable. `unknown` addresses series carrying no `cluster` label. |
| `namespace` | upstream **and** projection | Repeatable. Narrows the pod-, claim-, Service- and EndpointSlice-scoped series; nodes and NetApp aggregates follow **by reference**. |
| `az` | upstream | Repeatable. Matched against `--az-label` (default `az`) on every topology query except the NetApp Harvest ones, which it only routes. |
| `env` | upstream | Repeatable. Matched against `--env-label` (default `env`). |
| `prune` | projection | `true` (default) keeps only workload on a connectivity edge. `false` returns the inventory: every loaded pod with its node / PVC / NetApp chain, plus unreferenced infrastructure when no `cluster` or `namespace` filter narrows it. |

**Which matcher reaches which series** is a hardcoded contract:

| Series | `az` | `env` | `cluster` | `namespace` |
|---|---|---|---|---|
| pod / claim / Service / EndpointSlice KSM series, kubelet volume stats | ✅ | ✅ | ✅ | ✅ |
| `kube_node_*` | ✅ | ✅ | ✅ | — (no such label) |
| NetApp Harvest (`volume_labels`, `qos_*`, `aggr_*`, `node_new_status`) | routes only — no matcher | — | — (its `cluster` is the **ONTAP** cluster) | — |
| `traces_service_graph_*`, `up` | — | — | — | — |

The service-graph family is read **in full for every request**: its `cluster`
label is the frequently-missing trace-source cluster and its namespace labels
describe only the caller's own view, so narrowing there would drop edges the
loaded topology still needs. Instead, a filtered build applies two rules:

- an endpoint whose pod is **not loaded** resolves as if its UID were empty —
  a `"://"` label can still reach a loaded Service, anything else becomes
  `external/<label>` (with empty `labels`), and **no synthesised pod is ever
  created**;
- a series is kept only if **at least one** endpoint reaches loaded topology,
  so the out-of-scope estate never renders as a web of external nodes.

The visible consequence: under `?cluster=` or `?namespace=`, a peer outside the
filter appears as an `external` node rather than a real pod — the request's
inbound and outbound dependencies stay visible without loading the rest of the
estate.

> **Operator precondition.** The kube-state-metrics and kubelet families must
> carry the configured `az` / `env` labels. A family that does not simply matches
> nothing under those filters, and because the default projection keeps only
> connectivity-connected workload, a missing label can turn a filtered request
> into an empty graph rather than a partial one. Harvest is not required to
> carry them: `?az=` selects which `harvest` backend is asked and the query
> carries no matcher. A series that does carry the labels takes part in zone
> preference. Its `cluster` is the ONTAP cluster.

## Kubernetes graph around a pod or node

`GET /v1/k8s-graph` returns the Kubernetes neighbourhood of a pod or a node —
where the pods run, the claims they mount, and the namespace and ArgoCD
Application each piece belongs to — in the same `{apiVersion, clusters,
elements}` body as `/v1/graph`. It reads no NetApp, service or service-graph
series.

| Parameter | Required | Notes |
|---|---|---|
| `start`, `end` | yes | Validated and aligned exactly as on `/v1/graph`. |
| `cluster` | yes | The **raw** cluster name, repeatable. A `clusters[]` identity sent here selects nothing (empty 200). |
| `az`, `env` | yes | Repeatable. The selected cluster identities `<az>-<env>-<cluster>` are the Cartesian product of `cluster`, `az` and `env`. |
| `pod` / `node` | exactly one kind | `pod=<namespace>/<name>`, or `node=<name>` (a Kubernetes node). Repeatable, OR-combined. None is `400 missing_root`; both is `400 invalid_scope`. |
| `namespace` | no | Repeatable. Narrows the drawn pods and claims. |

`prune` and every other parameter are ignored.

Only what a root reaches is drawn: a pod when it is a root or runs on a root
node, a claim when a drawn pod mounts it (an unmounted claim never is), a node
when a drawn pod runs on it or it is a root. The other mounters of a shared
claim are read — so the claim carries the same `data.application` as on
`/v1/graph` — but are not drawn. A root no series names is absent, and an
unmatched request is an empty `200`.

The body carries `pod`, `node` and `pvc` nodes, `pod-to-node` and
`pod-mounts-pvc` edges and the `cluster` / `namespace` / `application` /
`controller` groups, with the attributes `/v1/storage-graph` gives them
(`data.owner`, `data.application`, `data.ready_status`, `data.usage`,
`data.storageclass`, `data.alerts`, `data.status`); there is no
`data.containers`, `data.qos` or PVC
`labels.aggr` / `labels.svm`. The build fails closed like `/v1/storage-graph`
(`502 upstream query failed: <family>` for any family but `ALERTS`), and a root
set past the query cap is `400 invalid_scope` before any query. In-process, use
`kubegraph.Engine.BuildK8sFromValues`.

## Node detail

`GET /v1/node-detail` answers for one node and one window: how much of the time
work was waiting for CPU, memory and I/O (kernel pressure stall information,
PSI), the node's usage and capacity, and for each pod its usage, its share of the
node's use, its own and its containers' waiting, its CPU throttling and how many
other pods were waiting. It is evidence, never a verdict: PSI shows who waited,
not who caused it.

```bash
curl "http://localhost:8080/v1/node-detail?cluster=c1&az=zone-a&env=prod&node=worker-1&start=${start}&end=${end}"
```

| Parameter | Required | Notes |
|---|---|---|
| `start`, `end` | yes | At least 2 minutes apart. Aligned as on `/v1/graph`; `--max-window` applies. |
| `cluster` | yes | The **raw** cluster name. `unknown` is `400 invalid_scope`. |
| `az`, `env`, `node` | yes | One value each. |

Every other parameter is ignored. A node no series names is `404
node_not_observed`, pods without any cAdvisor usage series `404
no_usage_series`, and more than 1000 pods or 5000 containers `400
too_many_series`. A failed read of pressure, capacity or controller data is
named in `failed_inputs` and the rest is still answered. Each listed pod also
carries its ArgoCD Application as `application` where one resolves.

It needs cAdvisor pressure series (Kubernetes 1.34 or later), node_exporter's
`node_pressure_*` series with a `node` label in the same store, and several
charts drop or mislabel them by default. See the
[series, requirements and chart settings](docs/upstream-metrics.md#node-detail)
and [how to read the answer](docs/upstream-metrics.md#reading-a-node-detail).
In-process, use `kubegraph.Engine.NodeDetailFromValues`.

## Upstream metrics consumed

The complete operator catalog — all **55** series, PromQL wrappers, fixed
selectors, query-error vs empty-vector semantics, and the per-request fan-out
— is [`docs/upstream-metrics.md`](docs/upstream-metrics.md).

Summary: one `/v1/graph` request fans out **37** topology queries in parallel
(19 kube-state-metrics abort-on-error + 3 kube-state-metrics
log-and-continue — the accumulating-cardinality ReplicaSet and Job families of
the selected Application source, and `kube_pod_container_info` — + 12 Harvest +
2 kubelet + `ALERTS` log-and-continue; the count is the same under either
`--application-source`, and the other source's families are not queried), plus **3** service-graph queries (beside the topology queries when
unfiltered; after them when filtered, and skipped when a filtered
build loaded neither pods nor services), plus `count(up)` only for an unfiltered
empty topology. There is **no metric-name prefix**; every series is queried at
its bare name. Query results are cached per backend store for a short TTL (see above); built graphs are not cached.

Every Kubernetes-shaped series is expected to carry a `cluster` external label
(injected by `vmagent` / Prometheus `external_labels` per source cluster).
Harvest's `cluster` is the **ONTAP** cluster and is never used as
`?cluster=`.

The **"Required?"** column below is about an **empty vector** (the series is
absent from the store, or matched nothing in the window). A **query error**
(timeout / 5xx) on any of the 19 abort-on-error kube-state-metrics legs or on
`traces_service_graph_request_total` **fails the build**;
the ReplicaSet and Job families of the selected Application source
(`kube_{replicaset,job}_labels` or `kube_{replicaset,job}_annotations`; cardinality
accumulates with history, not live object count), `kube_pod_container_info`
(cardinality multiplies with containers, image variants and pod churn), Harvest, kubelet, and the two RED series log-and-continue on `/v1/graph`.
`/v1/storage-graph` fails closed instead: a query error of any family but
`ALERTS` returns 502 `upstream` with `message: "upstream query failed:
<family>"`. Details in the catalog. `/v1/storage-graph` reads less: it never issues
`kube_pod_container_info` or the four Service / EndpointSlice families (its
body carries no `data.containers` and no service node), and it reads pods,
Kubernetes nodes and controllers **by reference**: `kube_pod_info` /
`kube_pod_owner` only for pods a claim binding names, a `pod=` root names, or — when the request roots at `application=<argo-app>` — the pods that recovery read found for that Application (loaded even when they mount nothing); a `node=` root also reads `kube_pod_info` for the pods on that node. An `application=` root is workload-side: a path is kept when its pod or its claim carries the Application. The other by-reference reads are unchanged:
the four `kube_node_*` families only for the Kubernetes nodes those pods are
scheduled on or a `node=` root names; and the two controller-owner families
and the selected Application source's six controller families only for the owner names those
pods' resolved owners carry. A request rooted at `ontap_cluster=`, `ontap_node=`, `aggr=` or `svm=` is read
through the **volume hub**: the claim families are read FROM the rooted
`volume_labels` rows (a FlexVol name embedding `pvc_<uid>` names the PV
`pvc-<uid>`). The claim queries carry the request's `az` / `env` matchers;
Harvest is routed by `az` and carries none. No query reaches a store of
another zone, so a filer shared across zones is drawn with the requested
zone's claims only. A
statically provisioned PV is not
reached from a storage root — see
[`docs/netapp-harvest-preconditions.md`](docs/netapp-harvest-preconditions.md).

### Topology metrics — produced by [`kube-state-metrics`](https://github.com/kubernetes/kube-state-metrics)

| Metric | Used for | Labels read | Required? |
|---|---|---|---|
| `kube_pod_info` | Pod nodes (`node` label drives the `pod-to-node` edge; pods nest under the `cluster > namespace > application > controller > pod` workload hierarchy) | `cluster`, `namespace`, `pod`, `uid`, `node`, `pod_ip` (→ `data.ipaddress`; `host_ip` not exported) | **Yes** |
| `kube_node_info` | K8sNode nodes | `cluster`, `node` | **Yes** |
| `kube_node_status_addresses{type=~"ExternalIP\|InternalIP"}` | Node `data.ipaddress` — ExternalIP preferred, InternalIP fallback when the node has no ExternalIP | `cluster`, `node`, `type`, `address` | Optional (absent ⇒ no `ipaddress`) |
| `kube_node_status_condition{condition="Ready"}` | Node Ready status `data.ready_status` ∈ {`Ready`, `NotReady`, `Unknown`} from the active (`status` value 1) row; omitted when no Ready data — distinct from `Unknown` (kubelet lost contact) | `cluster`, `node`, `condition`, `status` | Optional (absent ⇒ no `data.ready_status`); a KSM default |
| `kube_node_labels` | Node label propagation (`kubernetes.io/*` etc.) | `cluster`, `node`, `label_*` | Optional |
| `kube_pod_spec_volumes_persistentvolumeclaims_info` | PVC nodes; pod-mounts-pvc edges | `cluster`, `namespace`, `pod`, `persistentvolumeclaim`, `volume` | Optional (no PVCs ⇒ no PVC nodes/edges) |
| `kube_persistentvolumeclaim_info` | PVC `data.storageclass` (the policy name, never a node) + `labels.volumename` (bound PV name; roots the Harvest join) | `cluster`, `namespace`, `persistentvolumeclaim`, `storageclass`, `volumename` | Optional (absent ⇒ no `data.storageclass` / `volumename`; no Harvest join) |
| `kube_pod_owner` | Pod controller-owner attribute `data.owner` = `{kind, name}` (ReplicaSet skipped to its Deployment; omitted when no controller owner). The resolved owner is also the join key for the pod's ArgoCD Application, and both drive the `application` / `controller` compound groups in the workload hierarchy | `cluster`, `namespace`, `pod`, `owner_kind`, `owner_name`, `owner_is_controller` | Optional (absent ⇒ no `data.owner`, and no `data.application` — the Application is keyed on the controller) |
| `kube_replicaset_owner` | Resolves a ReplicaSet pod-owner up to its owning Deployment | `cluster`, `namespace`, `replicaset`, `owner_kind`, `owner_name` | Optional (absent ⇒ ReplicaSet kept as owner) |
| `kube_job_owner{owner_kind="CronJob",owner_is_controller="true"}` | Resolves a Job up to its owning CronJob, **for pod ArgoCD Application resolution only**, when the Job has no Application of its own — the Kubernetes CronJob controller copies only `spec.jobTemplate.metadata` labels and annotations onto the Jobs it creates, so ArgoCD's tracking-id never reaches a Job, and the instance label does only when the template carries it. Not followed when the query of the selected source's Job family failed. Never alters `data.owner` | `cluster`, `namespace`, `job_name`, `owner_kind`, `owner_name`, `owner_is_controller` | Optional (absent ⇒ CronJob-managed pods whose Job has no Application of its own carry no `data.application`); a KSM default |
| `kube_{deployment,statefulset,daemonset,replicaset,job,cronjob}_labels{label_app_kubernetes_io_instance!=""}` | Under `--application-source=label` (the default): Pod ArgoCD Application `data.application`, the `app.kubernetes.io/instance` label value of the pod's resolved controller owner, joined on `(cluster, namespace, kind, name)`. Nests the pod under the `application` compound group. Not queried under `annotation` | `cluster`, `namespace`, the family's identity label (`deployment` / `statefulset` / `daemonset` / `replicaset` / **`job_name`** / `cronjob`), `label_app_kubernetes_io_instance` | Optional, **per family** (absent ⇒ no `data.application` for pods of that controller kind). Each **requires** `--metric-labels-allowlist=<plural-resource>=[app.kubernetes.io/instance]` (NOT a KSM default). On a **query error** on `/v1/graph`, `replicaset` / `job` log-and-continue (cardinality accumulates with history); the other four fail the build |
| `kube_{deployment,statefulset,daemonset,replicaset,job,cronjob}_annotations{annotation_argocd_argoproj_io_tracking_id!=""}` | Under `--application-source=annotation` only: Pod ArgoCD Application `data.application` (segment before the first `:` of the tracking-id), joined on `(cluster, namespace, kind, name)` against the pod's resolved controller owner — ArgoCD stamps the annotation on the workload object it applies, never on the pods a controller spawns. Nests the pod under the `application` compound group | `cluster`, `namespace`, the family's identity label (`deployment` / `statefulset` / `daemonset` / `replicaset` / **`job_name`** / `cronjob`), `annotation_argocd_argoproj_io_tracking_id` | Optional, **per family** (absent ⇒ no `data.application` for pods of that controller kind). Each **requires** `--metric-annotations-allowlist=<plural-resource>=[argocd.argoproj.io/tracking-id]` (NOT a KSM default). On a **query error** on `/v1/graph`, `replicaset` / `job` log-and-continue (cardinality accumulates with history); the other four fail the build |
| `kube_pod_container_info` | Pod container list `data.containers` = `[{name, image}]`, sorted by `(name, image)`; on a mid-window image change the latest-seen image wins per container | `cluster`, `namespace`, `pod`, `container`, `image` | Optional (absent or a query error ⇒ no `data.containers`); a KSM default. Never read by `/v1/storage-graph` |
| `kube_service_info` | Service nodes for `://` connection-string resolution; `cluster_ip` (headless `None` ⇒ no `data.ipaddress`) | `cluster`, `namespace`, `service`, `cluster_ip` | Optional (absent ⇒ `://` endpoints fall back to `external`) |
| `kube_service_labels{label_app_kubernetes_io_instance!=""}` | Under `--application-source=label` (the default): Service ArgoCD Application `data.application` (the `app.kubernetes.io/instance` label value), which nests the service under the `application` compound group | `cluster`, `namespace`, `service`, `label_app_kubernetes_io_instance` | Optional (absent ⇒ no `data.application`). **Requires** `--metric-labels-allowlist=services=[app.kubernetes.io/instance]` (NOT a KSM default) |
| `kube_service_annotations` | Under `--application-source=annotation` only: Service ArgoCD Application `data.application` (segment before the first `:` of the tracking-id), which nests the service under the `application` compound group | `cluster`, `namespace`, `service`, `annotation_argocd_argoproj_io_tracking_id` | Optional (absent ⇒ no `data.application`). **Requires** `--metric-annotations-allowlist=services=[argocd.argoproj.io/tracking-id]` (NOT a KSM default) |
| `kube_persistentvolumeclaim_labels{label_app_kubernetes_io_instance!=""}` | Under `--application-source=label` (the default): PVC ArgoCD Application `data.application` (the `app.kubernetes.io/instance` label value), which nests the PVC under the `application` compound group. An app-less PVC additionally **inherits** the lexically-smallest Application among the pods that mount it | `cluster`, `namespace`, `persistentvolumeclaim`, `label_app_kubernetes_io_instance` | Optional (absent ⇒ no own label; inheritance may still fill `data.application`). **Requires** `--metric-labels-allowlist=persistentvolumeclaims=[app.kubernetes.io/instance]` (NOT a KSM default) |
| `kube_persistentvolumeclaim_annotations` | Under `--application-source=annotation` only: PVC ArgoCD Application `data.application` (same parse as the service), with the same nesting and inheritance | `cluster`, `namespace`, `persistentvolumeclaim`, `annotation_argocd_argoproj_io_tracking_id` | Optional (absent ⇒ no own annotation; inheritance may still fill `data.application`). **Requires** `--metric-annotations-allowlist=persistentvolumeclaims=[argocd.argoproj.io/tracking-id]` (NOT a KSM default) |
| `kube_endpointslice_endpoints` | Service → backing-pod fan-out (`service-selects-pod` edges) | `cluster`, `namespace`, `endpointslice`, `targetref_kind`, `targetref_namespace`, `targetref_name` | Optional |
| `kube_endpointslice_labels` | Joins an EndpointSlice to its owning Service | `cluster`, `namespace`, `endpointslice`, `label_kubernetes_io_service_name` | Optional — **requires** `--metric-labels-allowlist=endpointslices=[kubernetes.io/service-name]` (NOT a KSM default); absent ⇒ no `service-selects-pod` resolution |

These 30 series, of which one request reads at most 22 (the eight Application
families of one source only), come from eleven kube-state-metrics collectors (`pods`, `nodes`,
`services`, `persistentvolumeclaims`, `replicasets`, `endpointslices`,
`deployments`, `statefulsets`, `daemonsets`, `jobs`, `cronjobs`), needing
`list` + `watch` on those resource kinds and nothing else. The last five exist
solely for pod ArgoCD Applications: skip them and the graph is unchanged except
that pods carry no `data.application`. A minimal Helm values
file, the exact ClusterRole it generates, and the `cluster` / `az` / `env`
external-label requirements are in `docs/kube-state-metrics-preconditions.md`.

### Harvest + kubelet storage metrics

| Metric | Used for | Labels read | Required? |
|---|---|---|---|
| `volume_labels` | **Hop A — the whole storage topology.** PVC→aggregate join (a token derived from the PV name matched against `volume`), the `netapp-aggr` / `netapp-node` entities, and the PVC `svm` label. An info series: its value is ignored, only its labels are read. Read unfiltered by `/v1/graph`. A `/v1/storage-graph` request rooted at `ontap_cluster=` / `ontap_node=` / `aggr=` / `svm=` first reads it restricted to those components (plus, for `ontap_node=` and `svm=`, every aggregate they touch, re-read whole for its owner vote) and reads the claims FROM those rows; any other root reads it restricted to the volumes of the claims it loaded (plus every aggregate those volumes sit on, re-read whole) | `cluster` (ONTAP cluster), `node`, `aggr`, `svm`, `volume` | Optional (absent ⇒ no NetApp nodes / edges / `svm`, and no QoS query is issued) |
| `qos_read_ops` / `qos_write_ops` / `qos_read_latency` / `qos_write_latency` / `qos_read_data` / `qos_write_data` | **Hop B — I/O** on `pvc-to-netapp-aggr` (`read_ops`, `write_ops`, `read_latency_us`, `write_latency_us`, `read_bytes_per_sec`, `write_bytes_per_sec`). Read **verbatim** — Harvest already resolves ONTAP counters (ops/s, average µs, bytes/s); never wrapped in `rate()`. **Scoped** to the FlexVol names hop A matched and carrying no other matcher. A LUN workload carries its FlexVol's `volume` and is fetched — on a SAN backend it is the only series naming the QoS policy — then discarded by the reader before any sum, so it is never added on top | `cluster`, `svm`, `policy_group`, `lun`, `volume` | Optional (absent ⇒ edge with no `metrics`) |
| `qos_policy_fixed_max_throughput_iops` / `qos_policy_fixed_max_throughput_mbps` | **Hop C — the declared ceiling** `max_iops` / `max_bytes_per_sec` on the same edge, joined on the `(cluster, svm, policy_group)` triple — cluster and svm from hop A, policy group from hop B. An unmatched or incomplete key is ignored, never widened to another policy group in the same SVM. The `mbps` figure is the one converted value (× 1048576 → bytes/s) so it shares the unit of `read_bytes_per_sec` | `cluster`, `svm`, `name` (or `policy_group`) | Optional (absent ⇒ no ceiling fields; never `0`) |
| `aggr_new_status` | Aggregate `data.health` (`online` if sample is `1`, else `degraded`; omitted if no series) | `cluster`, `node`, `aggr` | Optional |
| `aggr_space_used` / `aggr_space_total` | Aggregate `data.usage` `{used_bytes, capacity_bytes}` | `cluster`, `node`, `aggr` | Optional |
| `node_new_status` | Controller `data.health` (same mapping as aggregate) | `cluster`, `node` | Optional |
| `node_labels` | Controller `data.hardware` `{model, serial, version, vendor, location}` from like-named labels. An info series: its value is ignored, only its labels are read | `cluster`, `node`, `model`, `serial`, `version`, `vendor`, `location` | Optional (absent ⇒ no `data.hardware`) |
| `node_cpu_busy` | Controller `data.perf.cpu_busy_pct` (percent, verbatim) | `cluster`, `node` | Optional (absent ⇒ field omitted) |
| `node_total_ops` / `node_total_latency` / `node_total_data` | Controller `data.perf.total_ops`, `total_latency_us`, `total_bytes_per_sec` | `cluster`, `node` | Optional (absent ⇒ field omitted) |
| `kubelet_volume_stats_used_bytes` / `kubelet_volume_stats_capacity_bytes` | PVC `data.usage` `{used_bytes, capacity_bytes}` | `cluster`, `namespace`, `persistentvolumeclaim` | Optional |

Every label above is **stock Harvest output** — no relabel rule is required, and none is read. ONTAP volume names admit no `-`, so the bridge to Kubernetes is built in the backend: the PVC's bound PV name is rewritten into a match token (default: replace `-` with `_`) and matched against `volume` (always as a suffix, so the provisioner's `storagePrefix` need not be declared). Only the rewrite is configurable (`--netapp-volume-key-rewrite`). See `docs/netapp-harvest-preconditions.md`.

Each is wrapped in `last_over_time(<metric>[<window>]) @ <end>` so the result
reflects the most recent value within the requested `[start, end]` window — except
the six `qos_*` families under `/v1/storage-graph?io_rollup=max` / `avg`, which use
`max_over_time` / `avg_over_time`, and
`kube_pod_container_info`, which uses `tlast_over_time(...)` so each per-image
row carries its last-sample timestamp, letting the reader pick the latest image
per container (a recency pick that is accurate for near-now windows; for a
window far from the real wall clock VictoriaMetrics returns only one image
variant per container, so a far-past window surfaces whichever single variant
it returns). `/v1/graph` reads the largest kube-state-metrics families as `group by`
(or `max by`) the labels listed above, so the store does not send the others
(`docs/upstream-metrics.md`, "Wrappers").

### Service-graph metric — produced by [Tempo](https://grafana.com/docs/tempo/latest/metrics-generator/service_graphs/) or compatible generator

| Metric | Used for | Labels read | Required? |
|---|---|---|---|
| `traces_service_graph_request_total` | `pod-calls-pod` (intra/cross-cluster), `pod-calls-service` (may cross-cluster — the route-engine path anchors on the selected ingress cluster), `service-selects-pod` (may cross-cluster) edges; denominator for `data.metrics.rate`. A query **error** fails the build; an empty vector does not | `cluster`, `client`, `server`, `client_k8s_pod_uid`, `server_k8s_pod_uid`, plus peer-address labels used only for `server="unknown"` enrichment (`client_server_address`, then `client_network_peer_address`, then `client_net_peer_name`) | Optional as data (no series ⇒ no call edges); query error is fatal |
| `traces_service_graph_request_failed_total` | `data.metrics.error_rate` on measured edges | Same identity labels as `_total` (joined by exact series identity minus `__name__`) | Optional — absence / query error omits `error_rate` (never reports `0`) |
| `traces_service_graph_request_server_seconds_bucket` | `data.metrics.p90_server_ms` on measured edges (server-observed classic histogram) | Same identity labels as `_total`, plus `le` — read **raw**, no upstream aggregation, joined by identity minus `le` | Optional — absence / non-classic buckets omit `p90_server_ms` |
| `edge_relation` (a **dimension**, not a metric) | Value `link` marks a connector-materialised **span-link** edge: the edge is still emitted, but it measures a queue/DB hop rather than a request, so it contributes nothing to `data.metrics` | Read on all three series; excluded from the two RED selectors via `edge_relation!="link"` | Optional — a producer that does not set it is unaffected (a negative matcher retains series where the label is absent) |

Wrapped in `rate(traces_service_graph_request_total[<window>]) @ <end>`. Each
series carries a single `cluster` external label representing the trace source
(typically the cluster running Tempo's metrics-generator); this is the
**client-side** cluster of the call. The **server-side** cluster is recovered
at build time by joining `server_k8s_pod_uid` against the global topology
pod-UID index — Kubernetes pod UIDs are unique across clusters in practice,
so the lookup is unambiguous. Edges are only emitted when both endpoints
resolve. When an endpoint's pod-UID label is empty, the human-readable
`client`/`server` label is resolved by built-in **connection-string detection**
(no knob): a label containing the literal `://` is parsed as a URL — an
in-cluster `<service>.<namespace>.svc` name becomes a **single** `type="service"`
node **in the caller's own cluster** (so this connection-string path is always
intra-cluster; the route-engine path below may anchor on a family sibling, which
is why the edge type is registered `may_cross_cluster: true`), provided that
cluster holds the same-named Service. That service
node then fans out on-demand `service-selects-pod` edges to its backing pods
across **every same-family cluster** holding the same-named Service — so
`service-selects-pod` **may cross clusters**, modelling multi-cluster
service-mesh endpoint aggregation (clusters are one family when their names
match after collapsing digit runs, e.g. `prod-1` ↔ `prod-2`). A headless
`<pod>.<service>.<namespace>.svc` name resolves to the **same** service node (the
leading pod-hostname is dropped) — a `://` endpoint is never a specific pod. An
unresolvable URL, or one whose caller cluster does not hold the Service, becomes
an `external` node. A non-URL label (no `://`) also becomes an `external` node
via the missing pod-UID human-label fallback.

#### RED metrics on edges (`data.metrics`)

An edge receives RED fields in its typed `data.metrics` object **only when** it is trace-derived
(produced by at least one `traces_service_graph_request_total` series) **and**
both endpoints resolved to a `type="pod"` node (real or synthesised) or a
`type="service"` node. **How** the endpoint was identified does not matter — a
pod UID, a `://` connection string, a `server="unknown"` peer address matched to
a Service `ClusterIP` or straight to a Pod IP, and an Istio route-engine
resolution all qualify — so both `pod-calls-pod` and `pod-calls-service` edges
can be measured.

No `metrics` key at all on:

- any edge with an `external` endpoint (the external node collapses every
  destination sharing one label string onto one identity);
- synthesised edges: `service-selects-pod` fan-out, the ingress chain's
  gateway-pod → backend-service hop, and topology edges (`pod-to-node`,
  `pod-mounts-pvc`);
- the route-hit ingress chain's **caller → ingress-service entry hop**. One
  series produces both that hop and the retained caller → backend edge; they are
  two projections of the same call, so only the backend edge — the one naming
  the actual destination — is measured, and summing `rate` across the chain
  never double-counts;
- an edge whose contributing series **all** carry `edge_relation="link"`. Those
  are span-link virtual edges (the call crosses a queue or a database and the
  two spans belong to different trace contexts), so they measure nothing. A
  mixed edge is measured over its non-link series only.

When present:

| Field | Meaning |
|---|---|
| `rate` | RED family: requests per second over the window (always > 0). Schema-optional because `data.metrics` is a union |
| `error_rate` | RED: failed fraction in `[0, 1]`. **Absent** when the failure counter could not be read; **`0`** when it was read and reported no failures — do not conflate the two |
| `p90_server_ms` | RED: 90th percentile **server-observed** duration in milliseconds |
| `read_ops` / `write_ops` | I/O family (`pvc-to-netapp-aggr`, and `storage-flow` on `/v1/storage-graph`): Harvest ops/s, verbatim |
| `read_latency_us` / `write_latency_us` | I/O family: Harvest average latency in microseconds, verbatim |
| `read_bytes_per_sec` / `write_bytes_per_sec` | I/O family: Harvest throughput in bytes per second, verbatim |
| `max_iops` / `max_bytes_per_sec` | I/O family: declared QoS ceiling on the same edge. `max_bytes_per_sec` is `qos_policy_fixed_max_throughput_mbps × 1048576`. Neither field can appear without a measurement; absence means "no declared ceiling", never `0` |

Both new series are **optional** and degrade gracefully: a missing metric,
empty result, or query error omits only the affected field (or leaves
rate-only metrics) and never fails the build. All three values are JSON
numbers rounded to **6 significant digits** and **may appear in exponent
form** (e.g. `3.86e-7` for one request over a 30-day window). Consumers must
not assume fixed-decimal rendering (`toFixed`) and must treat `0` as
semantically distinct from a very small non-zero value.

**Producer prerequisites for RED coverage:** the collector's `dimensions` must
be **identical across all three series** — the failure counter and the histogram
join the request counter by exact label identity, so a relabel or an extra
dimension applied to only one family joins nothing (surfaced as its own warn:
`failed_total_label_set_mismatch` / `server_seconds_bucket_label_set_mismatch`).
`add_metric_suffixes` must be on so the histogram is named
`..._server_seconds_bucket` (not `..._server_bucket`). Pod UIDs
(`client_k8s_pod_uid` / `server_k8s_pod_uid`) are no longer required for
measurement, but they give the most precise endpoint identity; multi-replica
collectors need trace-ID-aware routing (`loadbalancing` exporter with
`routing_key: traceID`) or client/server spans never pair, and an unpaired edge
resolves through the peer-address ladder — still measured, but its
`_server_seconds` is what the **client** observed, so `p90_server_ms` then
includes network time the server never saw.

**Query cost.** The histogram is read raw (`rate(..._bucket{...}[w])`, no
`sum by`), so roughly `edge-cardinality × bucket-count` series cross the wire.
That is deliberate: no low-cardinality label subset identifies an edge once
endpoints may come from peer addresses or connection strings, and a group-by
would silently merge unrelated edges' latency distributions. The metric is
optional — a store that refuses the query degrades exactly like an absent one
(no `p90_server_ms`, no build failure).

The `servicegraph` connector's **virtual peers** — `client="user"` (an
uninstrumented caller) and `unknown` (an unresolved peer) — are dropped at the
query layer (`client!~"user|unknown",server!~"user"`) and normally never appear
as nodes or edges. The match is exact and case-sensitive, so a `://` host that
merely *contains* `user` is unaffected. The **server side is narrowed to
`server!~"user"`** so a `server="unknown"` series still reaches the reader: when
its client resolves to a **real** pod and the client-recorded peer address
(`client_server_address`, then `client_network_peer_address`, then
`client_net_peer_name` — first non-empty wins) names a Kubernetes Service,
that peer is recovered into a `pod-calls-service` edge (or a `pod-calls-pod` edge
for a Pod IP, or an `external` node
for a non-cluster address) instead of being dropped; every other
`server="unknown"` case is still dropped, byte-for-byte as before. The same
sentinel fragment is applied to the two RED series selectors, which carry one
matcher of their own — `edge_relation!="link"` (see the table above).

### Probes — diagnostics, not graph data

| PromQL | Purpose |
|---|---|
| `count(up)` | Backs `GET /readyz`, and distinguishes "no data in window" (`outside_retention`) from "upstream healthy but window empty". Issued only for an **unfiltered** build — under any request filter, zero rows means "nothing in scope" and returns an empty `200`. Not graph data. |

The three `traces_service_graph_*` queries are also **skipped** when a filtered
build loaded neither pods nor services — admission cannot keep any series, and
neither a request matcher nor zone routing narrows those three.

**Not VictoriaMetrics series, not graph-input metrics:** the optional ClickHouse
Istio route store (`--route-store-dsn`) resolves global FQDN peers to Services
(off by default; a miss degrades to `external`); `kube_state_graph_*` are the
API's own `/metrics` self-metrics.

### Edge → metric mapping

| Edge type | Source metric(s) |
|---|---|
| `pod-mounts-pvc` | `kube_pod_spec_volumes_persistentvolumeclaims_info` |
| `pod-to-node` | `kube_pod_info` (`node` label; one per scheduled pod, intra-cluster) |
| `pvc-to-netapp-aggr` | Harvest `volume_labels`, matching the stock `volume` label against a token derived from the PVC's `volumename` (PV name) |
| `pod-calls-pod` | `traces_service_graph_request_total` |
| `pod-calls-service` | `traces_service_graph_request_total` (when the target resolves to a service node — connection-string resolution, the `server="unknown"` peer-address ladder, or the route engine) |
| `service-selects-pod` | `traces_service_graph_request_total` (on-demand fan-out from a resolved service node + `kube_endpointslice_*` join) |

### Multi-cluster and cross-cluster coverage

Cross-cluster paths and service-graph scenarios are covered by
`internal/integration/` tests against a `testcontainers-go` VictoriaMetrics
container. The suite spins up a real VictoriaMetrics, pushes hand-crafted
fixture series via `POST /api/v1/import/prometheus`, and drives the in-process
API — this is the sole verification path for multi-cluster, cross-cluster, and
service-graph behaviour.

## Configuration

| Flag                            | Env                              | Default              | Notes |
|---------------------------------|----------------------------------|----------------------|-------|
| `--prom-url`                    | `KSG_PROM_URL`                   | `http://localhost:8428` | VictoriaMetrics Prometheus-compatible endpoint. |
| `--listen-addr`                 | `KSG_LISTEN_ADDR`                | `:8080`              | HTTP listen address. |
| `--build-timeout`               | `KSG_BUILD_TIMEOUT`              | `15s`                | Deadline of one `/v1/*` request (`/v1/graph`, `/v1/storage-graph`, `/v1/k8s-graph`, `/v1/node-detail`): the build or lookup, the projection, the serialisation and the encoding. Past it: `504 timeout`. |
| `--max-inflight-builds`         | `KSG_MAX_INFLIGHT_BUILDS`        | `32`                 | `/v1/*` requests admitted at once per replica, after API-key auth. Past it a request is answered `503` (`reason: "overloaded"`, `Retry-After: 1`) at once, with no upstream query. `/livez`, `/readyz`, `/metrics`, `/docs`, `/openapi.*` are never limited. `0` disables the bound. Self-metrics `kube_state_graph_inflight_builds`, `kube_state_graph_admission_rejected_total`. |
| `--max-window`                  | `KSG_MAX_WINDOW`                 | `0` (off)            | Longest `end - start` a `/v1/*` request may ask for (the caller's values, before end alignment); longer is `400 invalid_range`, after every other parameter check. Complements, never replaces, VictoriaMetrics' `-search.maxQueryDuration` / `-search.maxSamplesPerQuery`. |
| `--api-timeout`                 | `KSG_API_TIMEOUT`                | `5s`                 | Timeout of the `/readyz` and outside-retention probes. Every other upstream call is bounded by `--build-timeout`. |
| `--api-keys-file`               | `KSG_API_KEYS_FILE`              | (empty)              | Path to a file holding accepted API keys (one per line, `#` comments allowed). Designed for K8s `Secret` mounts. Reloaded periodically. |
| `--api-keys`                    | `KSG_API_KEYS`                   | (empty)              | Comma-separated literal keys. Dev only; ignored when `--api-keys-file` is set. Passing it as a command-line flag logs a startup Warn (the keys are visible in the process listing); the env var does not. A key source that yields zero keys logs a Warn that auth is disabled. |
| `--api-keys-reload-interval`    | `KSG_API_KEYS_RELOAD_INTERVAL`   | `30s`                | How often `--api-keys-file` is re-read. Set to `0` to disable hot reload. |
| `--log-level`                   | `KSG_LOG_LEVEL`                  | `info`               | `debug \| info \| warn \| error`. Applies to the OTLP log pipeline too: a record below it reaches neither sink. |
| `--application-source`          | `KSG_APPLICATION_SOURCE`         | `label`              | What the ArgoCD Application of a pod (through its controller), Service or PVC is read from: `label` reads the `app.kubernetes.io/instance` label, `annotation` the `argocd.argoproj.io/tracking-id` annotation. Only the chosen one is queried; neither falls back to the other. `label` needs `--metric-labels-allowlist` on kube-state-metrics for `deployments`, `statefulsets`, `daemonsets`, `replicasets`, `jobs`, `cronjobs`, `services` and `persistentvolumeclaims`; `annotation` needs `--metric-annotations-allowlist` for the same eight. Any other value fails startup. Embedders set `kubegraph.Options.ApplicationSource` and change their cache namespace with it. |
| `--az-label`                    | `KSG_AZ_LABEL`                   | `az`                 | Upstream label the `?az=` parameter is matched against. The request parameter name never changes — only the label binding. Must be a valid PromQL label name and differ from `--env-label`. |
| `--env-label`                   | `KSG_ENV_LABEL`                  | `env`                | Upstream label the `?env=` parameter is matched against. |
| —                               | `KSG_PROM_USERNAME`              | (empty)              | HTTP Basic Auth username for the upstream VictoriaMetrics endpoint. **Env-only — no flag exists**, because credential-carrying flags leak via `ps` and container specs. Must be set together with `KSG_PROM_PASSWORD`. |
| —                               | `KSG_PROM_PASSWORD`              | (empty)              | HTTP Basic Auth password for the upstream. Env-only, paired with `KSG_PROM_USERNAME` — setting exactly one of the two fails startup. Rotation requires a restart (no hot reload); changing a Secret-backed env var in a Deployment triggers a rollout anyway. |

OpenTelemetry export is configured by the standard `OTEL_*` variables only.
Each signal is enabled on its own: traces when `OTEL_EXPORTER_OTLP_ENDPOINT`
or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` is set, logs when
`OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` is set; a
signal with neither stays a no-op. The exported resource carries the process
id, executable name and Go runtime, never the command line. Server spans carry
the request's query string (`url.query`), and every span attribute value is cut
at 2048 characters unless `OTEL_SPAN_ATTRIBUTE_VALUE_LENGTH_LIMIT` or
`OTEL_ATTRIBUTE_VALUE_LENGTH_LIMIT` says otherwise. Telemetry is flushed on
shutdown inside the same grace period as the HTTP drain.

### Upstream basic auth

When VictoriaMetrics is protected by basic auth (`-httpAuth.*`, vmauth, or an
authenticating reverse proxy), set both env vars — in Kubernetes, source them
from a `Secret`:

```yaml
env:
  - name: KSG_PROM_USERNAME
    valueFrom:
      secretKeyRef: { name: ksg-upstream-auth, key: username }
  - name: KSG_PROM_PASSWORD
    valueFrom:
      secretKeyRef: { name: ksg-upstream-auth, key: password }
```

These two variables configure the single implicit backend used when no
`--backends-file` is set; every upstream request to it (topology,
service-graph, the `/readyz` probe) then carries `Authorization: Basic …`. The credential values
never appear in logs, traces, metrics, or error responses.

### Embedding the engine in-process

`pkg/kubegraph.Engine` runs the same parse → build → project → serialise
pipeline without HTTP, but **applies no default build deadline** and none of
the server's request bounds (`--build-timeout`, `--max-inflight-builds`,
`--max-window` live in the HTTP layer). A `Build*` call runs for as long as its
context allows, so pass one with a deadline (`context.WithTimeout`) and bound
your own concurrency. `Options.APITimeout` bounds only the retention probe
inside a build. The parser bounds — at most 100 distinct values of each
selector parameter, the root chunk caps — apply in-process too.

To store finished bodies outside the engine, use `Engine.CacheKey` for the key
and `Engine.BuildResult` for the body: the result also names the inputs whose
read failed, so that an incomplete graph is kept only briefly. The key describes
the request, not the engine, so put your own namespace in front of it. See
[storing results](docs/upstream-backend-routing.md#storing-results-outside-the-engine).

Importing the module raises your own requirements to its `go.mod` floors
(`go 1.27.1`, `prometheus/client_golang` v1.25, `go.opentelemetry.io/otel`
v1.48, `k8s.io/*` v0.37, `istio.io/istio` v1.32.2), and `pkg/` is built and
tested on Go 1.27.1. Build with the default `GOEXPERIMENT`: under `nojsonv2`
neither `pkg/` nor its `prometheus/common` dependency compiles, because both
import `encoding/json/jsontext`. The explicit `istio.io/api` downgrade that v0.6.0 through
v0.10.0 needed for `pkg/route` is no longer needed; do not run it, because it
takes this module back to v0.10.0 or older. If your code calls the Prometheus
`v1.API` itself, note that `client_golang` v1.25 added an `Infos` return to
`Query`, `QueryRange`, `LabelNames`, `LabelValues` and `Series` — see
[`docs/BREAKING.md`](docs/BREAKING.md).

Four lookups run without a graph build. `build.ResolvePodApplication` resolves
one pod's ArgoCD Application, and `build.ResolvePodApplications` the
Applications of up to 1600 pods of one cluster in one to three rounds of
queries. `build.ResolveNodePodUsage` returns every pod that
ran on one node over a time range with its CPU, memory and network trend, plus
the node's own root-cgroup CPU, memory and per-interface network, read from
cAdvisor through `promql.Router` range queries; with `ResolveApplications` set
it also names each pod's ArgoCD Application, degrading to none on an upstream
error, and with `ResolvePressure` set it adds pressure and CPU-throttling time
series for the node and each pod. `build.ResolveNodeDetail` is the summary behind
`/v1/node-detail`; `Engine.NodeDetailFromValues` takes the route's query
parameters and returns its body, and needs an engine built on a
`*promql.Router`. The first three have no HTTP route. See
[`docs/upstream-backend-routing.md`](docs/upstream-backend-routing.md#pod-argocd-application)
for the two Application lookups,
[its range query section](docs/upstream-backend-routing.md#range-query) for the
node usage request and its errors,
[its node detail section](docs/upstream-backend-routing.md#node-detail-query)
for the summary, and
[`docs/upstream-metrics.md`](docs/upstream-metrics.md#cadvisor-and-node_exporter)
for the cAdvisor labelling the usage lookup needs.

## Documentation

- **Upstream metrics catalog (all 55 series):** [`docs/upstream-metrics.md`](docs/upstream-metrics.md)
- **kube-state-metrics install / RBAC / allowlists:** [`docs/kube-state-metrics-preconditions.md`](docs/kube-state-metrics-preconditions.md)
- **NetApp Harvest relabel and hops:** [`docs/netapp-harvest-preconditions.md`](docs/netapp-harvest-preconditions.md)

The full API reference is served by the running server:

- **Interactive API reference (Scalar UI):** [`/docs`](http://localhost:8080/docs)
- **OpenAPI 3.1 spec:** [`/openapi.yaml`](http://localhost:8080/openapi.yaml) · [`/openapi.json`](http://localhost:8080/openapi.json)

The spec is generated from in-source annotations (`make docs`) and embedded into
the binary, so it always matches the running build. The Scalar UI loads its
front-end bundle from the jsDelivr CDN.

## Development

### First-time setup

Run **once** after cloning. Bootstraps the dev environment, downloads modules,
and installs host-level tools (`golangci-lint`, `govulncheck`). Mockery is
tracked via go.mod's `tool` directive (Go 1.24+) and invoked through
`go tool mockery` — no separate install step is required.

```bash
make init           # go mod download + dev tools
make doctor         # verify toolchain (go, golangci-lint, govulncheck, mockery, docker)
make init-hooks     # (optional) install the pre-commit (gofmt + golangci-lint + quick tests) and pre-push (make ci) hooks
```

Required: Go 1.27.1+. The toolchain pinned in `go.mod` (currently `go1.27.5`)
will be auto-fetched by Go on first build.

### Day-to-day commands

```bash
make build          # compile binary
make test           # unit + component + golden + property + integration (Docker required)
make lint           # golangci-lint
make vuln           # govulncheck
make cover          # coverage profile
```

### Mocks (mockery)

Production-side dependencies are exposed as small interfaces (`promql.Querier`,
`auth.Validator`, `clock.Clock`) so unit tests can substitute mockery-generated
mocks instead of fronting real services with `httptest.NewServer`. Mocks live
under `<pkg>/mocks/` next to each interface and are committed to git so CI does not need
mockery installed.

```bash
make mocks          # regenerate mocks after editing an interface
make verify-mocks   # CI-style freshness check (regen + git diff)
```

`.mockery.yaml` lists the configured interfaces. After **adding or editing any
interface** registered there, run `make mocks` and commit the regenerated
files — the `mocks-drift` CI job blocks merges otherwise.

### Test layout

| Suite | Where | Real I/O? |
|---|---|---|
| Unit | `pkg/{graph,build,promql,clock,cytoscape,kubegraph}/*_test.go` + `internal/{config,auth,telemetry}/*_test.go` | None — pure Go. |
| Component | `internal/api/*_test.go` | None — `MockQuerier` injected via interface; `httptest.NewServer` only wraps the server-under-test, never fakes upstream. |
| Golden | `internal/api/golden_test.go` + `testdata/golden/*.json` | None. Run with `-update` to refresh snapshots; a changed body also needs a higher `kubegraph.BodyVersion`, recorded with `-run Golden_BodyVersion -record-body-version`. |
| Integration | `internal/integration/*` | **Docker required.** testcontainers-go spins a real VictoriaMetrics container; `SkipIfDockerUnavailable` skips locally without Docker. CI runs the full suite. |

The boundary between unit and integration is strict: anything that touches a
TCP socket fronting an upstream service is integration. Unit tests must run
with no external dependencies.

## License

Apache-2.0
