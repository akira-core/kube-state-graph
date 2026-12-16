# Design

## Context

See `proposal.md` (Why) for motivation, and `specs/node-pod-usage/spec.md` together with the two routing / cache deltas for the requirements. The current state that shapes the approach:

- **Instant reads only.** `promql.Querier` has the single method `Instant(ctx, name, query, ts) (model.Vector, error)` (`pkg/promql/querier.go:17`). Every layer in the dispatch chain is typed to `model.Vector`:
  - `Client.Instant` asserts the result type (`client.go:240`);
  - `fanoutQuerier.issue` and `mergeVectors` work on vectors (`fanout.go:114-162`, `:268-350`);
  - the guard's cache entry, flight map and cost model all count series (`querycache.go:65-87`, `:145-147`; `flight.go:33`).

  `ClientFactory` returns a plain `Querier` (`router.go:18`).
- **Precedent for a Go-only routed API.** `Router.QueryLabels` (`labelquery.go:78`) reaches the dispatch core through `r.querier(st, az).issue(...)`. Its embedder consumer `build.ResolvePodApplication` takes a small `build.LabelQuerier` interface (`pkg/build/podapplication.go:21-23`, registered in `.mockery.yaml`) and has no `kubegraph.Engine` method.
- **No existing renderer fits.** `Render(q, window, keys, sel)` (`queries.go:785`) takes no restriction, and `RenderOnLabel` (`scope.go:132`) always emits `last_over_time(<q>{…}[w])` with the `Query` value as the metric name. Neither can emit a `rate` / `sum by` aggregation. `RenderQoSVolumeScopedRollup` (`qosscope.go:64`) is the precedent for a dedicated, scoped renderer.
- **cAdvisor shares the `kubelet` store.** `kubelet` is a required family (`queries.go:427`), so every valid routing table serves it.
- **Zone-routed families.** `ksm` and `kubelet` are zone-routed and render `az` / `env` / `cluster` matchers; every kubelet entry is `dimsNamespaced` (`queries.go:293-330`).
- **Label keys.** `LabelKeys` holds only `AZ` and `Env` (`selector.go:37-40`). The cluster label is the literal `cluster` everywhere. The selector renders the raw cluster `unknown` as `cluster=~"unknown|"` (`appendClusterMatcher`, `selector.go:220`), while a label-query filter is always exact.
- **Cluster identity.** It is composed as `<az>-<env>-<cluster>` (`pkg/build/clusteridentity.go:74-82`).
- **cAdvisor network semantics** (verified against cAdvisor and kubelet source):
  - Network statistics exist only on the pod sandbox series, `container=""` under containerd and `"POD"` under CRI-O (`RemoveNetMetrics` in the containerd and CRI-O handlers).
  - Interfaces whose names start with `lo`, `veth`, `docker` or `nerdctl` are dropped.
  - A host-network pod's sandbox reads the node's `/proc/<pid>/net/dev` (cadvisor#2615, unfixed).

## Goals / Non-Goals

**Goals:**

- Add a range-query path that reuses the existing backend selection, fail-closed semantics, per-store concurrency slot, response-size bound and evaluation timeout, without changing any existing interface signature.
- Keep the new contract small: no new family, no change to the `Querier` interface, and no new self-metric or label.
- Make wrong data loud: a store or label mismatch and a mistyped identity fail the request, and misattributed host-network traffic is withheld.

**Non-Goals:**

- A range-result cache, or any cache or coalescing for range queries.
- A generic "range query for any PromQL" surface. The range path accepts only the eight node usage queries.
- A `kubegraph.Engine` method, an HTTP route, or a golden.
- Packet-drop and error counters, requests/limits overlays, CFS throttling, OOM events, and a per-container breakdown.
- Runtime-stats (`PodAndContainerStatsFromCRI`) series shapes.
- Series without a `cluster` label (the `unknown` bucket).

## Decisions

### D1. A free function in `pkg/build`, behind a small querier interface

```go
type NodeUsageQuerier interface { // *promql.Router satisfies it; add to .mockery.yaml
    QueryLabels(ctx context.Context, req promql.LabelQuery) ([]map[string]string, error)
    QueryRange(ctx context.Context, req promql.RangeQuery) (model.Matrix, error)
}
func ResolveNodePodUsage(ctx context.Context, q NodeUsageQuerier, req NodePodUsageRequest) (NodePodUsage, error)
```

The function has the same shape as `ResolvePodApplication`. `NodePodUsageRequest` carries:

- `Cluster`, `AZ`, `Env`, `Node`;
- `Start`, `End`, `Step`;
- `MinLookback` (zero means `DefaultNodeUsageMinLookback`, 2 minutes);
- `MaxSeries` (zero means `DefaultNodeUsageMaxSeries`, 1000);
- `LabelKeys`.

`NodePodUsage` carries `Cluster` (the composed identity), `Node`, `Start`, `End`, `Step`, `Lookback` (the effective window), `NodeUsage NodeUsage` and `Pods []PodUsage`. Each `PodUsage` carries:

- `Namespace`, `Pod`, `UIDs []string`, `HostNetwork bool`;
- the series `CPUCores`, `MemoryWorkingSetBytes`, `NetworkReceiveBytesPerSecond` and `NetworkTransmitBytesPerSecond`, each a `[]UsagePoint{At time.Time; Value float64}`.

`NodeUsage` carries:

- the series `CPUCores` and `MemoryWorkingSetBytes`;
- `Interfaces []InterfaceUsage{Interface string; ReceiveBytesPerSecond, TransmitBytesPerSecond []UsagePoint}`, sorted by `Interface`. There is no summed node network field; see D3a.

**Alternatives:**

- **A method on `kubegraph.Engine`.** Rejected: `Engine` holds one hidden `Querier`, and an Engine built with `New(plainQuerier)` has no router to range through.
- **A method on `promql.Router`.** Rejected: the function joins KSM and cAdvisor data, which is semantic work that belongs in `pkg/build`, as it does for `ResolvePodApplication`.

### D2. The range path is a Router method plus an optional client capability

```go
type Range struct { Start, End time.Time; Step time.Duration }
type RangeQuery struct {
    Query     Query
    Window    time.Duration // the rollup lookback, a whole number of seconds, at least 1 s
    LabelKeys LabelKeys
    Selector  Selector      // az / env / cluster; AZ also selects backends
    Node      string        // required, exactly one node
    Range     Range
}
```

`Router.QueryRange` works as follows:

1. Validate the request: the query is one of the eight node usage queries, `Node` is non-empty, `Window` is a whole number of seconds and at least 1 s, and the range has a non-zero start and end, end after start and a step of at least 1 s. A failure returns before any upstream call.
2. Look the family up with `FamilyOf(Query)`. All eight are `kubelet`, which every valid table serves.
3. Render the query with `RenderNodeUsage` (D3).
4. Dispatch through `r.querier(st, az)` into a new `issueRange`, with `az` taken from `Selector.AZ`.

`issue` and `issueRange` share backend selection, the empty-on-unmatched-zone Warn, the errgroup fail-closed rule, backend naming, the `kube_state_graph_backend_query_failures_total{backend}` increment on a leg error that is not a sibling-cancel, and the `kube_state_graph.backend_fanout` span attribute when more than one backend is selected. They differ only in the per-leg call and the merge.

Range support on a client is an **optional** interface:

```go
type RangeQuerier interface {
    QueryRange(ctx context.Context, name, query string, r Range) (model.Matrix, error)
}
```

`*Client` implements it. The guard does not. `issueRange` dispatches each leg through `rangeVia(ctx, q, backend, name, query, r)`, which mirrors `instantVia`: a `*guard` goes to its unexported `queryRange(ctx, backend, name, query, r)`, another `RangeQuerier` is called directly, and anything else fails with `ErrRangeUnsupported`. Carrying the backend name matters: the guard's inflight and slot-wait metrics are labelled with it, and the recorder drops a name the live table does not hold, so a `""` label would discard every range observation. The guard's range path:

- asserts its inner client implements `RangeQuerier`, else returns an error wrapping `ErrRangeUnsupported` (the fan-out wraps it with the backend name);
- holds one slot through the existing slot logic, extracted from `fetch` into `acquire` so instant and range share it;
- records the inflight and slot-wait metrics under the routed backend name;
- skips the cache and the flight map.

`Client.QueryRange` reuses, from `Client.Instant`:

- the bounded statement, the `prometheus.query` span with the same attributes (including `kube_state_graph.backend`) and the warnings log;
- `evaluationTimeout`, sent as the `timeout` option;
- the duration and failure metrics;
- `kube_state_graph.result_series_count` and `ObserveQuerySeries` from `len(matrix)`, the series count and not the point count, once per backend on success.

It calls `v1.API.QueryRange` and asserts `model.Matrix`.

**Alternatives:**

- **Widen `Querier`.** Rejected: it breaks every mock, test helper and embedder implementation.
- **A second `ClientFactory` type.** Rejected: it doubles the router's client map for no gain, because the optional assertion already lets a plain custom client keep working for instant queries.
- **Accept any classified query.** Rejected: most constants render `last_over_time` instants, `QAppMetadata` renders `""`, and the probe bypasses the guard by name. Restricting the range path to the eight usage queries leaves no undefined combination.

### D3. Four pod-level `Query` constants and a dedicated renderer

The constants are declared in `pkg/promql/queries.go`, the file the completeness tests parse. Their values are the metric names:

| Constant | Value |
|---|---|
| `QContainerCPUUsage` | `container_cpu_usage_seconds_total` |
| `QContainerMemoryWorkingSet` | `container_memory_working_set_bytes` |
| `QContainerNetworkReceive` | `container_network_receive_bytes_total` |
| `QContainerNetworkTransmit` | `container_network_transmit_bytes_total` |

Each gets a `queryFamily` entry of `FamilyKubelet` and a `queryDims` entry of `dimsNamespaced`, like every other kubelet query. The resolver never sets a namespace, so no namespace matcher is rendered.

All eight usage queries (these four and D3a's four) are rendered by one dedicated function:

```go
func RenderNodeUsage(q Query, window time.Duration, keys LabelKeys, sel Selector, node string) (string, bool)
```

It maps each constant to its metric name and aggregation template. The matchers are composed in this order:

1. the query's fixed selector;
2. the request matchers, `sel.render(queryDims[q], keys)`;
3. exactly one `node="<escaped>"`.

`ok` is false for an empty node or any query outside the eight. `Render` gets an explicit `""` arm for the eight constants, so its switch stays exhaustive, and `TestRender_EmptySelectorMatchesBaseline` excludes them by name, as it already does for `QAppMetadata` (`selector_test.go:347`).

Expressions (`{S}` stands for the composed matchers, `W` for the window):

```
CPU   sum by (namespace,pod) (rate(container_cpu_usage_seconds_total{container!="",container!="POD",namespace!="",pod!="",S}[W]))
Mem   sum by (namespace,pod) (max by (namespace,pod,container) (max_over_time(container_memory_working_set_bytes{container!="",container!="POD",namespace!="",pod!="",S}[W])))
RX    sum by (namespace,pod) (rate(container_network_receive_bytes_total{namespace!="",pod!="",S}[W]))
TX    sum by (namespace,pod) (rate(container_network_transmit_bytes_total{namespace!="",pod!="",S}[W]))
```

`W = max(Step, MinLookback)`. Step and `MinLookback` are whole seconds (D7), so `FormatDuration` renders `W` exactly.

`rate` is applied per series before `sum`, so a recreated container or sandbox, which has a new cgroup `id`, never contributes a counter jump. On VictoriaMetrics, `rate` divides by the span of a series' own samples, so for up to one lookback after a recreation both incarnations report their full rate and the sum can read up to both rates (spec: "Recreated cgroups overlap for at most one lookback"). The inner `max by (…, container)` is what makes the memory requirement's "a restarted container contributes once" hold.

The fixed matchers define the pod-level aggregation semantics: no Go reader sees per-container series, and the CPU, memory, network and root-cgroup scenarios pin them. `image!=""` is deliberately absent: it is not needed once `container!=""` is present, and it is unverified on this estate.

The resolver rejects the raw cluster `unknown` (D7), so the selector always renders the cluster as an exact matcher, the same form discovery's filter uses.

### D3a. Four more constants for the node's root cgroup

The node series read the same four metrics, restricted to the cAdvisor root cgroup with the fixed matcher `id="/"`. A `Query` value doubles as the self-metric `query` name and must be unique, so these four use logical names, following the `QAppMetadata` = `app_metadata` precedent. `RenderNodeUsage` maps each to its real metric; the logical name is never sent as a metric name.

| Constant | Value | Metric |
|---|---|---|
| `QNodeRootCPUUsage` | `node_root_cpu_usage` | `container_cpu_usage_seconds_total` |
| `QNodeRootMemoryWorkingSet` | `node_root_memory_working_set` | `container_memory_working_set_bytes` |
| `QNodeRootNetworkReceive` | `node_root_network_receive` | `container_network_receive_bytes_total` |
| `QNodeRootNetworkTransmit` | `node_root_network_transmit` | `container_network_transmit_bytes_total` |

All four are `FamilyKubelet` with `dimsClusterScoped`, since the root cgroup carries no namespace.

```
NodeCPU  sum by (node) (rate(container_cpu_usage_seconds_total{id="/",S}[W]))
NodeMem  max by (node) (max_over_time(container_memory_working_set_bytes{id="/",S}[W]))
NodeRX   sum by (node,interface) (rate(container_network_receive_bytes_total{id="/",S}[W]))
NodeTX   sum by (node,interface) (rate(container_network_transmit_bytes_total{id="/",S}[W]))
```

The pod queries already exclude the root cgroup through `pod!=""`, so no series is counted on both sides.

**Node network stays per interface.** For the root container, cAdvisor reads the network statistics of pid 1, which is the host network namespace. It drops only interfaces whose names start with `lo`, `veth`, `docker` and `nerdctl`. CNI host-side interfaces therefore survive: Calico `cali*`, Cilium `lxc*` / `cilium_*`, `cni0`, `flannel.1`, `tunl0`, `vxlan.calico`. Pod traffic is counted on both the host-side interface and the physical NIC, so a single sum would be wrong by an amount that depends on the CNI.

**Alternatives:**

- **A fixed interface exclusion regex.** Rejected: it guesses the CNI.
- **A caller-supplied interface filter.** Rejected: it is a request knob, and the caller can filter the returned slice itself.

Grouping `by (node, interface)` keeps the series count at the number of interfaces. That number is not small on every CNI: Calico `cali*` and Cilium `lxc*` give each pod its own host-side interface, so the node network queries grow with the pod names seen over the range and count toward the same series bound as the pod queries (D8).

The node-level reading of pid 1's network namespace is inferred from cAdvisor's raw handler and is not yet verified on this estate. The integration fixture pins the shape, and the docs state the prerequisite.

**Alternative: a caller-declared family (like `LabelQuery.Family`).** Rejected now that the store is known. It adds a request knob, loses `RendersAZ` and `FamilyOf` routing, and contradicts the repo's "fixed selector contracts, no knobs" stance.

The `upstream-backend-routing` delta updates the "seven families" pins only where membership is enumerated. The family count is unchanged.

### D4. Range results are not cached or coalesced

The cache key holds one `ts` and the cost model counts series. A 200-pod node at 11 000 points would be charged 200 units against a 100 000-unit budget while holding about 2.2 M samples. A correct range cache needs a point-based cost and a range key, which is a separate design.

Coalescing exists only behind the cache (`guard.go:166-168`), so it goes too. The per-store slot still bounds upstream load. This is pinned in the `upstream-query-cache` delta.

### D5. Cross-backend matrix merge is first-wins per label set

Series identity is the stream's `Metric` with `__name__` removed, hashed and then confirmed by equality. It cannot reuse `seenIndex` / `FastFingerprint` as-is, because those key on the full label set including `__name__`; whether `__name__` survives `rate` varies by engine. The stream kept is the one from the lowest backend name, distinct streams are concatenated in ascending backend-name order, and a dropped duplicate whose points differ is counted in one Debug log per query, as the instant merge does.

**Alternative: a point-wise union.** Rejected: it fills one store's gaps with another's samples but needs a tie rule for equal timestamps with different values, and it allocates new `SampleStream`s for every merge.

A single-part result is returned as-is, as `mergeVectors` does (`fanout.go:130`). There is no cache, so no shared-slice hazard exists, but the resolver still copies points into `UsagePoint`s (D9).

### D6. Pod discovery through the existing label query

The resolver discovers pods with this call, where `keys := req.LabelKeys.OrDefault()`:

```go
promql.LabelQuery{
    Metric:    "kube_pod_info",
    Family:    promql.FamilyKSM,
    AZ:        req.AZ,
    Filters:   map[string]string{keys.Env: req.Env, "cluster": req.Cluster, "node": req.Node},
    At:        req.End,
    Window:    req.End.Sub(req.Start) + W,
    LabelKeys: req.LabelKeys,
}
```

This renders `last_over_time(kube_pod_info{…}[End-Start+W])` at `End`, which covers `(Start-W, End]`: every pod any usage point's lookback can see. On VictoriaMetrics an `End` within `-search.latencyOffset` of now moves the instant back by up to that offset; the pods that misses are still listed through the union rule (D9), as usage-only pods. It returns every label set seen on the node in that span, `uid` and `host_network` included. The limit is the label query's default, `DefaultLabelQueryLimit` (10000).

The cluster label key is the literal `cluster`, as in the topology reader (`clusterResolver`) and `ResolvePodApplication`. Only the az / env keys come from `LabelKeys`. The `az` value travels in the `AZ` field and is not duplicated as a filter (spec rule in `metrics-label-query`).

Rows are grouped by `(namespace, pod)`. A row with an empty `uid`, `namespace` or `pod` is dropped, and "discovery is empty" below means no pod remains after that drop. `host_network="true"` on any row of a pod sets `HostNetwork`.

**Alternatives:**

- **Reuse `BuildK8s` with a node root.** Rejected: it builds a whole graph, issues PVC and owner legs, and `podsNewestOn`-style "newest node" logic drops a pod that left mid-range.
- **A range read of `kube_pod_info`.** Rejected: it is not needed for presence, because a lookback covering the whole range answers "was it there at all".

### D7. Validation, bounds and errors

Validation runs before any query, in this order:

1. The identity fields (`cluster`, `az`, `env`, `node`): non-empty, at most `promql.MaxLabelQueryValueLen` (1024) bytes, valid UTF-8, no control characters. This reuses `validateLabelQueryValue`'s rules through an exported `promql` helper. The cluster must not be `promql.ClusterUnknownValue`.
2. `LabelKeys.OrDefault()`: `AZ` and `Env` each match the label-name grammar `LabelQuery.validate` applies (exported as `promql.IsLabelName`) and do not start with `__` (so `__name__`, which discovery rejects as a filter key, never reaches it), differ from each other, and are neither `cluster` nor `node`. Without this, discovery would reject a bad key inside its own leg after the range legs had already been sent.
3. The range: start and end non-zero, end after start, step a whole number of seconds and at least 1 s, and start and end each a multiple of the step from the epoch.
4. `MinLookback`: zero means the default; otherwise a whole number of seconds from 1 s to `MaxNodeUsageMinLookback` (1 h). Negative values fail.
5. `MaxSeries`: zero means the default; otherwise from 1 to `promql.DefaultLabelQueryLimit` (10000). Negative values fail. The ceiling keeps the usage bound no larger than discovery's own.
6. The point count, at most `MaxNodeUsagePoints = 11000`. That value is Prometheus' per-series limit, below VictoriaMetrics' default of 30 000, so the request is portable across both. The count, and a check that the range plus the lookback fits a `time.Duration`, are computed in Unix seconds, so a span past ~292 years cannot saturate `Time.Sub` into a smaller count or a negative discovery window. End must also be after start in Unix seconds, since near the int64 extremes `Time.After`, which counts from year 1, can order two instants the other way; once it is, a non-positive difference can only be the subtraction overflowing, and is rejected too. Alignment (step 3) is likewise judged in Unix seconds, valid outside the years 1678–2262 where `UnixNano` wraps, and `ResolveNodePodUsage` strips monotonic readings first so every comparison is on the wall clock.

No alignment helper is exported. One would have no caller in the repository: the resolver rejects an unaligned instant rather than moving it, so only an embedder would call it, and production code here carries no symbol only tests reach. The caller floors its own instants; for a step that divides 24 h, `Time.Truncate` already lands on the grid, because year 1 is a whole number of days before the Unix epoch. The rejection message says how to floor.

The number of series is bounded after all legs return, in the fixed leg order (D8):

- each usage matrix, after the cross-backend merge, is checked against `MaxSeries`. After `sum by (namespace, pod)` this counts distinct pod names over the whole range, pod churn included;
- discovery uses `QueryLabels`' own default limit.

Errors are plain wrapped errors prefixed `node pod usage:`, which can be tested with `errors.Is`. There are three exported sentinels:

- `ErrInvalidNodePodUsageRequest`, which wraps every validation failure;
- `ErrNodeNotObserved`;
- `ErrNoUsageSeries`.

No `build.Reason` is added: that type exists to map onto HTTP statuses in `internal/api/errors.go`, and this function has no HTTP route.

### D8. Concurrency: one errgroup of nine legs

The nine legs run in one errgroup:

- discovery (`ksm`);
- pod CPU, memory, RX and TX (`kubelet`);
- node CPU, memory, RX and TX (`kubelet`).

Rules:

- Any leg's error cancels the others and fails the request. This includes a node leg (a query error is not "no series").
- After all nine return, the series bound is checked over the eight usage matrices in the fixed leg order (pod CPU, memory, RX, TX, then node CPU, memory, RX, TX), and the first one over it fails the request. Checking after the wait, not as each leg returns, makes the error name the same query whichever leg finished first.
- After all nine return, the outcome checks run in the spec's order. First, `ErrNodeNotObserved`: no pod remains from discovery (after the empty-field drop) and all eight usage matrices hold no series. Then `ErrNoUsageSeries`: discovery is non-empty and both pod CPU and pod memory hold no series. Both count matched series, before non-finite points are dropped.
- Each range leg holds one slot per selected backend, on that backend's store guard. Backends that name the same store each take a slot there, because range queries are not coalesced. Discovery is an instant label query and follows the instant guard order (cache, then coalescing, then slot), so a cache hit or a coalesced wait holds no slot. With the implicit single backend, all nine legs share one store, against its default limit of 32.
- Each leg loads the live routing state itself. A table reload in the middle of a request can send discovery and usage through different tables. This is a known limitation: binding one snapshot would need a different querier interface, and a reload is rare and operator-driven.

### D9. Assembly and determinism

The pod set is the union of discovery keys and the `(namespace, pod)` keys of every usage matrix.

- A pod known only from usage gets no UIDs, `HostNetwork = false` and empty network series, as the spec requires.
- Host-network pods get empty network series.
- A usage stream with an empty `namespace` or `pod` label is dropped. The fixed `namespace!="",pod!=""` matchers already exclude it, so this only guards the reader.
- A non-finite point is dropped, as every reader in `pkg/build` does (`netapp.go` `finite`), so a returned value always marshals as JSON.
- Points are copied out of each `SampleStream` into fresh `UsagePoint` slices, so no returned value aliases query-layer data.
- Pods are sorted by namespace and then pod, UIDs ascending, points ascending.
- No point is added, interpolated, zero-filled or carried forward.

After `sum by (namespace, pod)` and the label-set merge, two streams of one matrix cannot share a `(namespace, pod)` key.

The result carries the composed cluster identity built from the request, not from a series label, so it is defined even for an idle node.

Node assembly:

- `NodeUsage.CPUCores` and `MemoryWorkingSetBytes` take the series of each node matrix, empty when the matrix is empty. Each matrix holds at most one series by construction: a single-value node matcher, aggregation `by (node)`, and the label-set merge.
- `Interfaces` is the union of the `interface` values across the RX and TX matrices. An interface present in one matrix only gets an empty slice for the other.

### D10. Testing

The repo's test-stack rules apply.

**`pkg/promql` unit tests:**

- `Client.QueryRange`:
  - extend the `fakeAPI` in `client_warnings_test.go` with `QueryRange`, for a result-type mismatch and the warnings log;
  - extend `client_timeout_test.go`'s capture handler to answer `/api/v1/query_range` with a matrix, covering the `timeout`, `start`, `end` and `step` form parameters, including the routing delta's 9.7 s → `timeout=9s` scenario;
  - extend `responselimit_test.go` with an oversized `query_range` body (`ErrResponseTooLarge`).
- `issueRange`, with `ClientFactory` fakes:
  - zone selection;
  - fail-closed naming the backend, and the backend failure counter;
  - an unmatched zone returning empty with a Warn;
  - first-wins merge, ascending concatenation, `__name__`-insensitive identity, the Debug count of disagreeing duplicates;
  - `ErrRangeUnsupported`;
  - a query outside the eight, an empty node and an invalid range refused with no upstream call.
- The guard's range path: it holds a slot, two backends on one store take two slots, and it never touches the cache.
- `RenderNodeUsage` table tests for the eight expressions, with and without `az`, with non-default label keys and with an escaped node name; `ok` false for an empty node and for another query.
- `queryFamily` / `queryDims` completeness, through the existing tests, and the baseline test's exclusion of the eight constants.

**`pkg/build` unit tests** use `MockNodeUsageQuerier`, generated by `make mocks`, to cover:

- a pod that moved off the node is kept, and the discovery window is `End - Start + W`;
- two UIDs for one pod name, and an empty-UID row dropped;
- host-network withholding, including incarnations that disagree;
- the union rule, and a stream with an empty pod label dropped;
- `ErrNodeNotObserved`, `ErrNoUsageSeries` and their order, including a query error winning over both;
- network missing without an error;
- a non-finite point dropped, still counting as matched;
- the series bound: default, raised and exceeded;
- zero upstream calls on every validation failure, including `unknown`, bad label keys, fractional step and lookback, and an out-of-range `MaxSeries`;
- non-default `LabelKeys` reaching the discovery `LabelQuery` and every `RangeQuery`;
- shuffled input giving an identical result, and caller mutation being isolated;
- node series: empty node matrices degrade without error, a node leg error fails the request, interfaces form a sorted union, and an idle node with root-cgroup series succeeds.

**Integration tests** (`internal/integration/`) use the VictoriaMetrics container with timestamped cAdvisor and `kube_pod_info` fixtures. They cover:

- the computed rate values;
- a series that stops and never resumes, pinning that points continue for at most one lookback;
- a container restart, pinning the VictoriaMetrics value at the overlapping steps;
- a sandbox-only network series with `container=""`;
- a host-network pod;
- root-cgroup `id="/"` node series on `eth0` and a `cali*` interface;
- a one-minute scrape with one missed sample still giving a point at every step;
- a pod that starts mid-range having no point before its first sample;
- series without a `cluster` label leaving the node unobserved.

Cross-backend duplicates are covered by the `issueRange` unit tests, since the integration harness runs one store.

The scenario "One-minute scrape on Prometheus" is documentation-only: it describes Prometheus' own `rate`, which the engine neither produces nor prevents, and the harness has no Prometheus container. Its engine half, that a step missing upstream stays missing, is pinned by the unit tests' exact point lists, and the operator guidance (a 30 s scrape, or a larger `MinLookback`) is in `docs/upstream-metrics.md`.

## Risks / Trade-offs

- **cAdvisor series lack `cluster` or the configured `az` / `env` labels, so every usage query returns empty.** → `ErrNoUsageSeries` (pods discovered) or `ErrNodeNotObserved` (none) turns this into a loud error. The cAdvisor labelling contract is documented in `docs/upstream-metrics.md` beside the kubelet prerequisites.
- **A deployment whose series carry no `cluster` label cannot use this query at all**, because `unknown` is rejected. → Documented as a prerequisite. Adding bucket semantics later needs discovery to drop its exact cluster filter, which is a separate change.
- **`PodAndContainerStatsFromCRI` is enabled, so `/metrics/cadvisor` comes from the runtime with unverified names and labels.** → Documented as an unsupported configuration. A miss of both pod CPU and pod memory surfaces through `ErrNoUsageSeries`; a miss of only one of them, or of pod network, goes silently empty. This is accepted because network is a secondary signal.
- **VictoriaMetrics `rate` overlaps a recreated container's two incarnations for up to one lookback**, so a restart can read up to double for that span. → Stated in the spec, pinned by the integration test, and bounded by the lookback. `increase(W)/W` was rejected: VictoriaMetrics' `rollupDelta` has its own boundary rule for series that start inside the window.
- **VictoriaMetrics emits a zero `rate` over an empty window when the series resumes later, and copies the previous value onto points inside `-search.latencyOffset` of now.** → The resolver returns the upstream's points as-is, so these appear in the result. The field docs name both.
- **Pod churn over a long range exceeds the series bound.** → The bound counts distinct pod names over the range, and on a per-pod-interface CNI the node network interfaces too. The error names the bound and the count, the caller can raise `MaxSeries` up to 10000, or shorten the range.
- **Uncached range reads load the store under repeated dashboards.** → Each request is bounded by points and series, and the per-store slot caps concurrency. A range cache stays possible later without changing this API.
- **The first-wins merge hides gaps in the lexically-first store when two stores hold the same series.** → This matches the instant merge's documented rule. Duplicated kubelet stores are already an anomaly the routing docs warn about.
- **A large bound over a long range multiplies points.** → At most eight queries × `MaxSeries` streams × 11 000 points (the node network queries carry one stream per interface, per-pod CNI interfaces included) still stops at `--upstream-max-response-bytes`. The caller picks the step, and the error names the bound.
- **`max_over_time` memory reports the peak within each lookback, not the instantaneous value.** → This is intentional (a peak is what predicts OOM), and it is documented on the field.
- **Host-network pods lose network data entirely.** → They are flagged, and the node's per-interface series carry the host-namespace traffic they share.
- **The root-cgroup series are absent, or differ on some cgroup v2 hosts.** → An absent series is returned empty without failing the request; if only the memory series is absent, node memory is empty and the CPU and network series still answer. A differing figure is returned as reported. The prerequisite is documented, and pod series are unaffected. Only when every root-cgroup series is absent does a pod-less node fail with `ErrNodeNotObserved`, since nothing names it.
- **A caller sums node interfaces naively and double counts CNI traffic.** → The API deliberately offers no sum. The field doc names the CNI interface prefixes that carry duplicate pod traffic.
- **Up to nine concurrent legs per request.** → This is within the per-store limit, and each leg is individually bounded by points and series.
- **A routing reload mid-request can split legs across two tables.** → Accepted (D8); reloads are rare and operator-driven.

## Migration Plan

The change is additive only:

- no existing routing table, flag, route, body or signature changes;
- the backends file needs no edit, because cAdvisor rides the already-required `kubelet` family.

Rollback is reverting the change; nothing persists. Docs to update:

- `docs/upstream-metrics.md`: a cAdvisor section with the labelling prerequisites, stating that the eight usage queries are not graph inputs and sit outside the graph inventory and its verification check;
- `docs/upstream-backend-routing.md`: the `kubelet` family contents and range dispatch;
- the README embedding section, in English and zh-TW;
- a `# NOT breaking —` entry at the top of `docs/BREAKING.md`;
- `CLAUDE.md`'s per-store-guard bullet and the matching rule in `.claude/rules/upstream-queries.md`: instant queries pass cache → coalescing → slot, range queries take only the slot.

## Open Questions

- Whether a later change should expose a convenience step (for example, auto-deriving the step from a target point count). This can be added as a helper without changing this contract.
