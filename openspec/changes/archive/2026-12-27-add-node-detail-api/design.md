# Design

## Context

See `proposal.md` (Why) for the motivation and `specs/` for the requirements. What shapes the approach:

- **What exists.** `build.ResolveNodePodUsage` answers "which pods ran on this node and how did their use move" with one `kube_pod_info` label query and eight cAdvisor range queries. The range path is closed to those eight (`pkg/promql/range.go`, `IsNodeUsageQuery`), and range queries skip the result cache and coalescing.
- **Earlier decisions this reverses.** `archive/2026-12-16-add-node-pod-usage/design.md` listed an HTTP route, an `Engine` method and a golden as non-goals. Its reasons were that range results cannot be cached and that an `Engine` built from a plain querier has no router. D1 and D8 answer both.
- **What PSI measures.** `waiting` (kernel "some") is the fraction of time at least one task waited, `stalled` ("full") the fraction in which all non-idle tasks did. `rate()` of the cumulative counter gives that fraction directly. It is charged to the waiting task's cgroup and every ancestor, so it marks victims, and a pod throttled by its own limit raises the node's figure.
- **Measured example of the trap.** On an 8-core Linux VM, one container limited to 0.5 CPU raised the machine's CPU waiting ratio to 0.74 with about 0.5 cores in use. Adding four unlimited busy loops **lowered** it to 0.25. Node PSI is therefore neither the sum nor the maximum of pod PSI, and "pod X caused N % of it" cannot be computed.
- **What the target store holds.** Checked by its operator: pod-level `container_pressure_*` with non-zero values; `node_pressure_*` from node_exporter with `cluster` / `az` / `env` / `node`; the root cgroup's CPU series; throttled periods; node allocatable and node capacity. The root cgroup's own `container_pressure_*` is absent for an unknown reason.

## Goals / Non-Goals

**Goals:**

- Give the evidence that separates the four cases an operator must tell apart: a pod taking most of the node and hurting others, a node with too many pods, a pod held back by its own limit, and a daemon outside any pod.
- Make the HTTP answer cheap to poll, and leave existing calls, bodies and queries untouched.
- Keep "unknown" distinct from "zero" in every figure.

**Non-Goals:**

- A verdict, a ranking order, a severity or an alert threshold.
- Pressure time series per container. The Go opt-in (D11) stays at node and pod level; containers are in the summary only.
- Time series over HTTP, a range-result cache, or a generic instant query for Go callers.
- How much I/O a pod did (D13).
- Container requests, and usage compared with them. A pod that takes most of a node within its reservation therefore reads the same as one far beyond it. Both figures can be added later without changing this contract.
- `CacheKey` / `BuildResult` for node details. `Endpoint` and `Result` are typed to graphs; support can be added later without changing this contract.
- ArgoCD Applications on the route, out-of-memory kills, evictions, node conditions other than those already read, and network, PID or disk-space contention, none of which PSI shows.

## Decisions

### D1. Two shapes: a summary from instant queries, series from range queries

The route returns a window summary computed by **instant** queries; the Go lookup keeps returning series from **range** queries.

Instant queries already pass the result cache, coalescing and the per-store slot, and the end-alignment grid gives viewers in the same 30 seconds identical queries. Serving the range lookup over HTTP would send 12 uncached queries per viewer per refresh, and a day of points for a full node is tens of megabytes.

**Alternatives.** A range-result cache with a point-based cost: larger than this change and not needed for the question. Computing the summary in Go from range results: same uncached load.

### D2. Sources and selectors

`M` is the `az`, `env`, `cluster` and `node` matchers, `L` the lookback, `W` the window, and `inc(x) = increase(x[L]) / <L in seconds>` (D3 says why not `rate`). `C` is `container!="",container!="POD",namespace!="",pod!=""`, the containers of a pod.

| Signal | Source | Per-step expression |
|---|---|---|
| Node pressure | node_exporter | `P(r) = max(rate(node_pressure_<r>_waiting_seconds_total{M}[L]))` |
| Pod pressure | cAdvisor pod cgroup | `sum by (namespace,pod) (inc(container_pressure_<r>_<k>_seconds_total{container="",image="",namespace!="",pod!="",M}))`, `<k>` being `waiting` and `stalled` |
| Container pressure | cAdvisor | `sum by (namespace,pod,container) (inc(container_pressure_<r>_<k>_seconds_total{C,M}))` |
| Pod CPU | cAdvisor | `sum by (namespace,pod) (inc(container_cpu_usage_seconds_total{C,M}))` |
| Node CPU | cAdvisor | `sum(inc(container_cpu_usage_seconds_total{id="/",M}))` |
| Pod memory | cAdvisor | `sum by (namespace,pod) (sum_over_time(container_memory_working_set_bytes{C,M}[L])) / on() group_left() max(count_over_time(container_memory_working_set_bytes{M}[L]))` |
| Node memory | cAdvisor | `max(avg_over_time(container_memory_working_set_bytes{id="/",M}[L]))` |
| Throttling | cAdvisor | `sum by (namespace,pod,container) (inc(...))` of `container_cpu_cfs_throttled_periods_total{T,M}` and of `container_cpu_cfs_periods_total{T,M}`, `T` being `container!="POD",namespace!="",pod!=""`, divided as D3 describes |
| Capacity | kube-state-metrics | once per window: `max by (resource) (last_over_time(kube_node_status_capacity{resource=~"cpu\|memory",M}[W]))` |
| Node observed | cAdvisor | `seen = count(last_over_time(container_cpu_usage_seconds_total{M}[2m])) and on() count(last_over_time(container_cpu_usage_seconds_total{M}[2m] offset L))` |

- **`image=""` matters.** containerd's pause container also has `container=""` but carries an image. Without the matcher its pressure would be taken for the pod's.
- **A pod's PSI is never summed over its containers.** It is a fraction of time, so two containers waiting together are not two waits. The pod's own cgroup is read.
- **`sum` over successive runs.** Every container restart starts a new series, and so does a pod recreated under its name. The runs follow one another, so their waits do not overlap. `max` keeps only the longest run in a lookback: a container, or a pod, that is replaced every two minutes read 0.08 instead of 0.2. This holds for `increase / L` only; D11 uses `rate` and needs `max`.
- **Mean memory, not peak.** The series lookup takes `max_over_time` per step. Over a 5-minute or 1-hour step that would report a pod holding 4 GiB for one minute in five as 4 GiB instead of 0.8 GiB.
- **Period counters, not seconds, for throttling.** kube-prometheus-stack drops `container_cpu_cfs_throttled_seconds_total` by default and keeps the periods. The ratio is per cgroup and the pod carries its highest one, because summing periods would let an unthrottled sidecar halve the figure. The selector is `container!="POD",namespace!="",pod!=""`, which keeps the pod's own cgroup beside its containers: a pod-level CPU limit stops that cgroup while no container is stopped, and read per container it showed 0.
- **node_exporter, not the root cgroup, for the node.** Both read the same kernel counters. The root cgroup's series are absent in the target store, and node_exporter exports nothing rather than zeros when the kernel does not collect PSI, so the node status needs no `all_zero`.

**Where each PSI series ends up:**

| PSI series | Read from | Fields it feeds |
|---|---|---|
| `node_pressure_<r>_waiting_seconds_total` | node_exporter | node `psi.waiting`, `psi.waiting_peak`; the weight of every `..._under_pressure` figure, and through it `share`, `unattributed_share` and `utilization_under_pressure` |
| `node_pressure_{memory,io}_stalled_seconds_total` | node_exporter | node `psi.stalled` |
| `container_pressure_<r>_waiting_seconds_total` | cAdvisor, pod and container rows | `psi.waiting` and `psi.waiting_under_pressure` of pods and containers; `other_waiting_pods` from the pod rows; the raw CPU counter gives `all_zero` |
| `container_pressure_<r>_stalled_seconds_total` | cAdvisor, pod and container rows | `psi.stalled` and `psi.stalled_under_pressure` of pods and containers |

The kernel defines a stalled ratio for CPU in a cgroup but not for a whole machine, so pods and containers carry one and the node does not.

### D3. The under-pressure figures are pressure-weighted means

For a per-step value `u` and node waiting ratio `P`, over window `W` at spacing `S`:

```text
mean           = sum_over_time((u and on() seen)[W:S]) / steps,    steps  = count_over_time(seen[W:S])
under pressure = sum_over_time((u * Ps)[W:S])          / weight,   weight = sum_over_time(Ps[W:S])
                 where Ps = P and on() seen
```

The store returns numerators and denominators as signals; the reader divides. Each under-pressure query returns its own `weight`. Each query of plain sums (node usage, pod CPU, pod memory, pod pressure, container pressure) likewise returns its own `steps`, because two stores of one zone may cover different steps and a query is answered by one of them (D5). Both are the constant 1 put through the same expression, `label_replace(vector(1), "signal", "weight", "", "")`. That lets it tell the cases apart: a pod with no row beside a positive `weight` used nothing while the node waited (0), provided the signal has a row for some pod; a signal without any row is unknown, because the store that weighed may not hold it; a `weight` of 0 means no pressure was observed; and a missing `weight` means the figure is unknown.

- **A step the pod did not run in counts as zero.** It adds nothing to the numerator but stays in the denominator.
- **A step nobody measured does not count.** cAdvisor scrapes fail most when a node is starved. Counted as zero, such steps keep their high pressure weight and make a full node read as half used. `seen` removes them from both sides, for the node and every pod alike. It looks at both ends of the lookback, because the first step after a gap has no earlier sample to measure from.
- **`increase / L`, not `rate`.** VictoriaMetrics divides `rate` by the time between a series' own samples, so a container that ran for part of a lookback counts at full rate for all of it. A pod that restarts every 5 minutes and runs 60 seconds at 4 cores averages 0.8; `rate` gave 1.6 with 1-minute steps. `increase` divided by the lookback gave 0.8.
- The gap between the two is `Cov(P, u) / mean(P)`: positive when the pod used more while the node waited more. No threshold is involved.
- Waiting uses the same weights. With plain means, a five-minute incident in an hour would show a high usage share beside waiting figures that look harmless.
- Throttling is a ratio of two weighted sums, `sum(Ps * throttled periods) / sum(Ps * periods)` per container, divided in the query, which then keeps `max by (namespace,pod)`, so one row per pod leaves the store. A step without periods does not count, unlike usage. When every weight is 0 the result is NaN or no sample; the reader drops both.

`S` is the shortest entry of the ladder in the spec giving at most 300 steps, and `L = max(S, 2m)`, so from two-minute steps up the lookbacks tile a span of the window's length and no usage falls between steps. Both engines place subquery steps on whole multiples of `S` since the Unix epoch, so that span ends at the last such instant, up to `S` before `end`.

**Checked** by running the finished lookup against the known rates of synthetic data: 343 figures of one body, with a restarting container, a pod recreated under its name, a short-lived pod, a self-limited pod, a pod without usage, and a cAdvisor gap covering half of the incident:

| Engine | 24 hours, 5-minute steps | 1 hour, 1-minute steps |
|---|---|---|
| VictoriaMetrics v1.107.0 (the integration image) | all equal | 103 are 5 to 17 % off, all but 4 by at most 11 % |
| Prometheus engine | 27 are off, 25 to 44 %, all of the pod restarting every 5 minutes | 102 are 5 to 17 % off |

The one-hour deviation comes from the steps at the edge of the gap, whose lookback is only partly measured. The Prometheus one is its extrapolation of partly covered lookbacks. A small `unattributed_share` is a remainder, so an error of a few percent in the usage can take 0.02 to 0. With 300 pods and 900 containers over 24 hours each pressure query took under 50 ms on a local store, which is no production benchmark.

**Alternatives.** Correlation coefficients hide the size of the usage. Comparing "steps above a pressure threshold" with the rest needs a threshold. PSI alone names the victim: in five of the seven modelled incidents that had a real cause, the pod with the highest PSI was not the cause.

### D4. Twelve queries, merged by a `signal` label

One label query (discovery, unchanged) plus eleven logical queries:

| Logical query | Family | Required | Signals |
|---|---|---|---|
| `node_detail_pod_cpu` | kubelet | yes | sum per pod, `steps` |
| `node_detail_pod_memory` | kubelet | yes | sum per pod, `steps` |
| `node_detail_node_usage` | kubelet | yes | node CPU and memory sum, `steps` |
| `node_detail_node_pressure` | kubelet | no | five means, three peaks |
| `node_detail_pod_pressure` | kubelet | no | six sums per pod, `steps`, and the highest raw CPU waiting counter |
| `node_detail_container_pressure` | kubelet | no | six sums per container, `steps`, and the highest raw CPU waiting counter |
| `node_detail_container_under_pressure` | kubelet | no | six sums per container; one `weight` per resource |
| `node_detail_cpu_under_pressure` | kubelet | no | pod usage, waiting, stalled, throttling; node usage; `weight` |
| `node_detail_memory_under_pressure` | kubelet | no | pod usage, waiting, stalled; node usage; `weight` |
| `node_detail_io_under_pressure` | kubelet | no | pod waiting, stalled; `weight` |
| `node_detail_capacity` | ksm | no | per resource |

Signals are joined as `label_replace(<expr>, "signal", "<name>", "", "") or ...` **inside** the shared part, so `seen` and `Ps` appear once per resource and not once per signal:

```text
means          = sum_over_time((  (<signal> or <signal> or ...) and on() seen          )[W:S])
under pressure = sum_over_time((  (<signal> or <signal> or ...) * on() group_left() Ps  )[W:S])
```

`node_detail_node_pressure` is the exception: `avg_over_time((<five signals>)[W:S]) or max_over_time((<three waiting signals, named ..._peak>)[W:S])`. It has no `seen` gate and is not divided by `steps`, because node_exporter's data does not depend on cAdvisor; with the gate, a CPU waiting of 0.128 read 0.066 in the check.

Repeating the shared part per signal instead gave the same ratios. The throttled ratio is a quotient of two such sums and stands beside the others.

- A `__name__` regex under `rate()` is **not** an option: Prometheus rejects it, and VictoriaMetrics silently adds different metrics together. The integration suite runs only VictoriaMetrics and would not catch it.
- Merging saves slots and round trips, not store work. Queries are split where a failure should cost different things: the required usage reads never share a query with pressure, and container pressure never shares one with pod pressure.
- The names are fixed values of the existing `query` self-metric label.
- The longest query is about 3 KB with 16 selectors before real label values. VictoriaMetrics refuses queries over 16 KB by default, which leaves about 830 bytes per selector for the four identity values. Repeating `Ps` per signal gave 4.9 KB with 33 selectors, which passes 16 KB at 100 bytes per value.

**Alternative.** One query per signal: about 50 queries, more than one store's 32 slots.

### D5. `pkg/promql`: a second closed set, reached through one new Router method

```go
type NodeDetailQuery struct {
    Query     Query         // one of the eleven
    At        time.Time
    Window    time.Duration // whole seconds, at least Step
    Step      time.Duration
    Lookback  time.Duration
    LabelKeys LabelKeys
    Selector  Selector      // az / env / cluster; AZ also selects backends
    Node      string        // required
}
func (r *Router) QueryNodeDetail(ctx context.Context, req NodeDetailQuery) (model.Vector, error)
```

It validates, renders from a table like `nodeUsageRenders`, and dispatches through the same guard and fan-out as `Instant`. The capacity query merges like any other.

A `kubelet` query is not merged: the first backend by name that returned a row supplies the whole answer. Its rows are sums beside their divisor, and a row-by-row merge of two stores with unequal history divides one store's sum by the other's count, which gave 50 cores on a 16-core node. The choice is made per query, so three rules keep every figure right for the store it came from: each query carries its own divisor; the pod and container queries return `steps` only where the store holds one of the summed series, so a store without them does not answer for one that has them (`node_detail_node_usage` returns `steps` wherever a step was observed, so a first store without the root cgroup leaves the node's usage unknown); and the raw counter is returned only where a step was observed, so a store that was just added does not hide a complete one. Choosing one store for all eleven queries would need a round of its own before them.

The new `Query` constants get `queryDims` (`dimsClusterScoped`: no namespace is ever set) and `queryFamily` entries, and `Render` returns `""` for them, as it does for the node usage queries.

`Render` itself cannot serve: it has no node argument and applies one function to one selector.

### D6. node_exporter series belong to the `kubelet` family

A new required family would invalidate every existing routing file. A new optional one would let the node's half go missing without a word, and would allow a split that D3 cannot work across, because the weighting is one expression evaluated in one store.

The cost: node_exporter must be ingested where the cAdvisor series are. If a zone has two `kubelet` stores with one half each, the under-pressure figures are omitted with a Warn, as the spec requires. The reader detects this for all resources at once: node CPU waiting above 0 while `node_detail_cpu_under_pressure` succeeded without a `weight`. CPU is the probe because its usage read is required.

### D7. `pkg/build`: the summary lookup

```go
type NodeDetailQuerier interface { // *promql.Router satisfies it; add to .mockery.yaml
    QueryLabels(ctx context.Context, req promql.LabelQuery) ([]map[string]string, error)
    QueryNodeDetail(ctx context.Context, req promql.NodeDetailQuery) (model.Vector, error)
}
func ResolveNodeDetail(ctx context.Context, q NodeDetailQuerier, req NodeDetailRequest) (NodeDetail, error)
```

- `NodeDetailRequest` carries `Cluster`, `AZ`, `Env`, `Node`, `Start`, `End` and `LabelKeys`. The step is derived, not requested. The window is rounded down to whole seconds before the step is chosen, as `FormatDuration` does for the graph routes; RFC 3339 instants may carry fractions, and `QueryNodeDetail` refuses them.
- Discovery over the label query's own limit of 10000 is the series bound too, not a failed read. `pkg/promql` wraps a new testable error for it, message unchanged, and `ResolveNodeDetail` maps it to `too_many_series`. Its goroutine records that error and returns nil; it is checked with the series bound, after the wait, so it neither cancels the other reads nor overtakes a required read failure.
- All twelve reads start in one errgroup. Required reads return their error to the group; optional reads record it and return nil. After the wait, an ended context fails the request before any optional failure is considered.
- Figures that can be unknown are pointers, so 0 and "not known" stay apart in Go as they do on the wire.
- Outcomes, in order: validation, required read failure or ended context, series bound, `ErrNodeNotObserved`, `ErrNoUsageSeries`, success. The first two sentinels are the existing ones; `ErrTooManySeries` is new.
- Failures are returned as `*build.Error` with a `Reason`, wrapping the sentinel, so the HTTP mapping needs no second classification. New reasons: `node_not_observed`, `no_usage_series`, `too_many_series`. A validation failure wraps a new `ErrInvalidNodeDetailRequest` and carries no `Reason`, so `mapBuildError` answers 500 `internal`; `invalid_scope` would blame the client for a server setting.
- A reload of the routing table may fall between the twelve reads, as it may in `ResolveNodePodUsage`. Binding one snapshot would need a third querier interface for a case the next request corrects.
- The label keys must not collide with any label the queries match on or group by: `cluster`, `node`, `namespace`, `pod`, `container`, `image`, `id`, `resource`, `signal`. A collision is a server configuration error (500), never the client's.
- Vectors come from the shared cache and are never modified.

### D8. `pkg/kubegraph` and the HTTP handler

- `ParseNodeDetailValues(url.Values)` is the single request contract, reusing `parseWindow` and the value checks. The two-minute minimum lives there; `--max-window` stays in `internal/api`.
- `Engine.NodeDetailFromValues(ctx, url.Values) (nodedetail.Body, error)` parses, aligns, resolves and serialises. An `Engine` whose querier is not a `build.NodeDetailQuerier` returns `ErrNodeDetailNeedsRouter`. This answers the earlier objection: the gap is a testable error rather than a missing method, and an `Engine` is already given the label keys (it must now keep them; today only its `Builder` does) and the grid, which a free function would have to take again.
- The handler applies `--max-window`, then `--build-timeout` around everything through encoding, with the same between-stage context checks as the graph routes. It counts a passed deadline in `kube_state_graph_build_rejected_total{reason="timeout"}`, which today only `runBuild` and `stageErr` do. It does not observe `kube_state_graph_build_duration_seconds`, which is documented as a graph build.
- `api.New` takes a `build.NodeDetailQuerier` explicitly. `internal/api` is not importable, so the signature is free to change, and a missing dependency fails at compile time rather than on the first request.
- 404 for an unobserved node, unlike the empty 200 of `/v1/k8s-graph`: that route describes what matched a filter, this one describes one named thing.

### D9. A small package for the body

`pkg/nodedetail` holds the JSON types and `Serialise(build.NodeDetail) Body`, as `pkg/cytoscape` does for graphs. Rounding to 6 significant digits, clamping ratios to 1 and dropping unknown figures happen here or in `pkg/build`'s assembly, never in PromQL, so an aggregation mistake stays visible.

The PSI ratios sit in a `psi` object inside each resource, apart from the usage, for the node, the pods and their containers. A container carries nothing but its name and its ratios; usage and throttling per container can be added later. `other_waiting_pods` stays outside it: it counts other pods and is not a ratio of this one. The names `waiting` and `stalled` are those of the metrics.

`build.NodeDetail` and `build.NodePodUsage` get no JSON tags: adding them would silently change what an embedder who marshals them today receives.

The example is shortened: one of the node's pods is shown.

```json
{
  "apiVersion": "v1",
  "node": {
    "cluster": "zone-a-prod-c1", "name": "worker-1", "psi_status": "available",
    "cpu": {"psi": {"waiting": 0.133, "waiting_peak": 0.6},
            "usage": 7.22, "usage_under_pressure": 15.2,
            "capacity": 16, "utilization_under_pressure": 0.95, "unattributed_share": 0.03},
    "memory": {"psi": {"waiting": 0, "waiting_peak": 0, "stalled": 0}, "usage": 7.1e9, "capacity": 6.7e10},
    "io": {"psi": {"waiting": 0.21, "waiting_peak": 0.8, "stalled": 0.12}}
  },
  "pod_psi_status": "available",
  "container_psi_status": "available",
  "waiting_threshold": 0.1,
  "pods": [
    {"namespace": "batch", "name": "hog", "uids": ["…"], "host_network": false,
     "cpu": {"psi": {"waiting": 0.02, "waiting_under_pressure": 0.02, "stalled": 0, "stalled_under_pressure": 0},
             "usage": 3.5, "usage_under_pressure": 12.1, "share": 0.796, "other_waiting_pods": 2},
     "memory": {"psi": {"waiting": 0, "stalled": 0}, "usage": 3.5e9},
     "io": {"psi": {"waiting": 0.02, "waiting_under_pressure": 0.05, "stalled": 0.005, "stalled_under_pressure": 0.01},
            "other_waiting_pods": 3},
     "containers": [
       {"name": "app",
        "cpu": {"psi": {"waiting": 0.02, "waiting_under_pressure": 0.02, "stalled": 0, "stalled_under_pressure": 0}},
        "memory": {"psi": {"waiting": 0, "stalled": 0}},
        "io": {"psi": {"waiting": 0.02, "waiting_under_pressure": 0.05, "stalled": 0.005, "stalled_under_pressure": 0.01}}}
     ]}
  ]
}
```

### D10. The waiting-pod cutoff is 0.1 and is stated in the body

`other_waiting_pods` answers the literal question, how many others were affected. Almost every pod waits a little, so a count needs a floor. 0.1 is a judgement, not a measured limit: the pod waited at least 6 seconds of every minute that mattered. The value is in the body, and every pod's own ratio is too, so a client can count with another cutoff.

**Alternative.** Counting pods whose waiting rose under pressure has no constant, but noise makes about half of all pods qualify, and constant pressure makes none qualify.

### D11. The Go opt-in: four merged range queries that degrade

`NodePodUsageRequest.ResolvePressure bool`, following `ResolveApplications`. Logical queries `node_usage_cpu_pressure`, `node_usage_memory_pressure`, `node_usage_io_pressure` (pod and node branches, plus the raw pod CPU waiting counter on the first) and `node_usage_cpu_throttling`.

- New result fields: `NodePodUsage.NodePressure` (status and five series), `NodePodUsage.PodPressureStatus`, and `PodUsage.Pressure` (six series and the throttled ratio).
- A failed pressure query degrades. Otherwise a new optional signal could take away CPU and memory answers that work today. An ended context still fails the call.
- A failed throttling query marks the pod status failed and leaves the node status alone.
- A bound breach on a pressure query fails the call like any other, checked after the eight in the order above, per signal.
- The throttled ratio is that of the pod's most throttled cgroup, its own included, as in D2. Pod pressure takes `max by (namespace,pod)` here, not `sum`: with `rate` a sum would double the ratio at the step in which a pod is recreated. The series keep `rate`, like the eight existing queries, so a short-lived pod's points can read higher here than in the summary.
- The eight-query array, its order and every message stay as they are, so all tests that pin "eight" keep passing with the opt-in off.
- The new queries join the range path's closed set, so an embedder's direct `Router.QueryRange` accepts them too. They get `dimsClusterScoped`, as in D5, and the `kubelet` family.

### D12. Goldens apart from the graph goldens

Node-detail goldens go in `internal/api/testdata/golden-node-detail/`. `kubegraph.BodyVersion` versions stored graph bodies, and its test covers every file in `testdata/golden`. A node-detail change must not invalidate the graphs embedders have stored, and a node detail has no key that could carry a version. The `embedded-result-caching` delta scopes the version, and the rule that failed inputs stay out of a body, to graphs.

### D13. I/O is pressure only

The target nodes mount NetApp volumes over both block protocols and NFS. cAdvisor's `container_fs_*` series count block devices only: a volume over iSCSI is in them, one over NFS is not. On a node with both, a share computed from them could name the wrong pod, which is worse than no share.

Reading the volumes' own load from Harvest needs further dependent rounds (pod, claim, volume, workload) and a store the pressure weighting cannot reach, because `harvest` may be served apart from `kubelet`. `/v1/storage-graph?node=<name>`, with its required `az` and `env`, already gives the operations and bytes of a NetApp FlexVol that one pod mounts, as the last value in the window unless `io_rollup=avg` or `max` is asked for. It has limits: a volume several pods mount shows an even split over its mounters (`attribution: split`), of which only this node's pods are listed, so it does not say which pod used it; and a FlexGroup volume has no figure.

I/O usage can be added later without changing this contract.

## Risks / Trade-offs

- **[The figures show coincidence, not cause.]** → Field names say what was measured; the documentation gives a reading guide for the four cases and says why no verdict is offered.
- **[I/O figures name who waited, not who caused it.]** → D13; the reading guide points to `/v1/storage-graph?node=<name>` for the load of NetApp volumes, with its limits. Heavy use of a local disk stays invisible.
- **[Not every wait for storage counts as I/O pressure.]** In Linux 6.12 a task counts only while the kernel marks it as waiting for I/O. Buffered reads and writeback, on NFS too, and synchronous direct I/O on block devices are marked. Direct I/O on NFS, the wait for an NFS commit, and `io_getevents` (libaio) on any storage are not. → A pod working that way, as some databases do, can be held up with an I/O `waiting` near 0. Documented: a high value is evidence, a low one is not proof.
- **[A pod reclaiming inside its own memory limit may raise node memory pressure.]** No series read here shows it directly. → `other_waiting_pods` of 0 beside that pod's high waiting is the available hint; documented.
- **[Containers make the body and the cache larger.]** A container entry is about 400 bytes, so 900 containers add about 0.4 MB. One answer for such a node, with 300 pods, is about 16 000 series in the query cache, whose default budget is 100 000 (`--query-cache-max-series`). A client that polls every 30 seconds keeps about two answers resident, some 32 000. At the bound of 1000 pods and 5000 containers one answer is about 78 000, so polling it pushes other results out. → Documented with the setting to raise. No parameter leaves containers out in the first version; a node with 100 pods is about a third of the first figure.
- **[Popular charts drop the series.]** Grafana's k8s-monitoring chart keeps no `container_pressure_*` and no `node_pressure_*` series; kube-prometheus-stack drops the root cgroup, and victoria-metrics-k8s-stack drops the `id` label that identifies it, which also empties today's node usage. → The status fields say so in the answer, and `docs/upstream-metrics.md` gets the required keep rules and one check query per series.
- **[Kubernetes 1.34 and 1.35 export zeros when the kernel does not collect PSI.]** → `all_zero`, from the raw counter.
- **[Another store may lack `kube_node_status_capacity`.]** → Only `capacity` and `utilization_under_pressure` are omitted. Allocatable is not used in its place, because the node's usage includes the system daemons allocatable excludes.
- **[Averaging hides a burst shorter than a step in a long window.]** → A shorter window gives shorter steps; `waiting_peak` is the highest step, so it shows a burst of a step or more in a long window but averages out a shorter one.
- **[The newest part of a long window is missing.]** Steps fall on multiples of their spacing, so a window can end up to one step early: 5 minutes for 24 hours, an hour for a week, 6 hours for 30 days. → Documented; a shorter window shows a fresh incident.
- **[A cAdvisor gap shifts figures near its edges, by up to 17 % in the check.]** → Only at steps next to the gap. A node whose cAdvisor series began less than one lookback before the last step has no observed step yet and is answered as without usage.
- **[A cache miss starts 12 queries at once, over a third of a store's 32 slots.]** → Same order as today's nine; repeated requests are answered from the cache. The queries are heavier than a graph build's single rollups, and their cost on a production store is unmeasured. `--max-window` bounds it.
- **[A `/v1` route is permanent.]** → No optional parameter is added in the first version, and unknown figures are absent, so later additions stay additive.

## Migration Plan

Additive. A deployment upgrades without configuration changes; without the new series the route answers with statuses that say so. Rollback is the previous release. `docs/BREAKING.md` gets a "NOT breaking" entry that names the prerequisites.

## Open Questions

- Why the root cgroup's own pressure series are missing from the target store. It does not affect this design, which does not read them.
