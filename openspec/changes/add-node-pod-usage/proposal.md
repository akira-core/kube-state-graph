# Proposal

## Why

A Go embedder of the graph engine that is looking at one Kubernetes node has no way to ask "which pods ran here between `start` and `end`, and how did their CPU, memory and network use move over that range". The engine reads only instant vectors, so a caller has to rebuild routing, zone selection, fan-out merge and selector escaping against a hand-built client just to get a trend. The cAdvisor series needed for this already sit in the same upstream store as the `kubelet` family the engine already routes.

## What Changes

- New Go-only API (no HTTP route) in `pkg/build`, in the same shape as `ResolvePodApplication`:
  - **Input:** one node identified as raw cluster name + `az` + `env` + node name, a time range `[Start, End]`, a `Step`, an optional minimum lookback and an optional series bound.
  - **Output, per pod:** every pod that ran on the node during the range, de-duplicated by `(namespace, pod)` with the UIDs seen and a host-network flag. Each pod carries four series: CPU cores, memory working-set bytes, network receive bytes per second and network transmit bytes per second.
  - **Output, for the node itself:** a CPU-cores series, a memory working-set-bytes series, and receive and transmit series for each host network interface.
  - The result is deterministic: pods are sorted, and points are ascending in time.
- Pod discovery is a routed label query of `kube_pod_info` filtered on the node, over the whole range plus one lookback, so a pod that left the node mid-range or just before it is still listed. The same label sets carry `host_network`, so the host-network flag needs no extra query.
- CPU and memory come from cAdvisor `container_cpu_usage_seconds_total` (as a rate) and `container_memory_working_set_bytes`, summed per pod and excluding the pause and pod-level cgroup series.
- Network comes from cAdvisor `container_network_receive_bytes_total` and `container_network_transmit_bytes_total`:
  - Each counter is rated per series, then summed per pod across all of the pod's interfaces.
  - The selector deliberately carries no `container` matcher, because cAdvisor reports network statistics only on the pod sandbox series (`container=""` under containerd, `"POD"` under CRI-O). The CPU and memory exclusion would drop them.
  - A host-network pod returns empty network series and is flagged instead. It shares the node's network namespace, so cAdvisor attributes the whole node's NIC traffic to each such pod; a misattributed figure is worse than none.
  - A pod with no network series yields empty network series, not an error.
- On VictoriaMetrics, a recreated container or sandbox can read up to both incarnations' rates for up to one lookback. This is stated in the spec and pinned by a test, not hidden.
- Node usage comes from the cAdvisor root-cgroup series (`id="/"`) of the same four metrics. This is whole-machine use, including the kubelet and system daemons, read from the same root-cgroup source `kubectl top node` reads. Memory is reported as the peak working set within each lookback, not the instantaneous value.
  - Node network is returned **per interface**, never summed. The root cgroup reads the host network namespace, where CNI virtual interfaces (for example `cali*`, `lxc*`, `cni0`, `flannel.1`) carry the same pod traffic a physical NIC does. A sum over all interfaces would double count, and the right exclusion set depends on the CNI, which only the caller knows.
  - Missing node series yield empty node series and do not by themselves fail the request.
- Node capacity and allocatable, node-exporter series, packet-drop and error counters are out of scope for this change.
- New range-query path in `pkg/promql`:
  - `Client.QueryRange` and `Router.QueryRange` return a matrix.
  - The range path accepts only the eight node usage queries, each for exactly one node, rendered by a dedicated `RenderNodeUsage`.
  - Backends are chosen by the same rules as the instant path, and a failed backend fails the query.
  - When several backends return the same series, the result is merged by label set (ignoring the metric name) and the stream from the lowest backend name wins (no point-wise union).
  - The existing `Querier` interface is unchanged.
- Eight new `Query` constants are classified under the existing `kubelet` family: pod CPU, memory, network receive and network transmit, plus the same four for the node's root cgroup under logical names, since a query name must be unique. No new family is introduced, so every existing routing table stays valid.
- Range queries pass the per-store concurrency slot. They are neither cached nor coalesced: the result cache's key and cost model only fit a single instant.
- Bounds and validation happen before any query is sent:
  - required single-valued identity fields, with the raw cluster `unknown` rejected;
  - valid, distinct `az` / `env` label keys;
  - `End > Start`;
  - a step and minimum lookback in whole seconds, the lookback at most one hour;
  - `Start` and `End` aligned to `Step`, else rejected, with an exported alignment helper for callers;
  - a maximum point count per series;
  - a series bound settable from 1 to 10000, default 1000.

  After the queries return, the series bound is enforced per merged result in a fixed query order, counting every pod name seen over the range and, on a CNI with a host-side interface per pod, every node interface. Exceeding it is an error rather than a truncation.
- Two distinct errors make empty data loud:
  - when discovery lists pods on the node (rows with an empty `uid`, `namespace` or `pod` ignored) but neither the pod CPU nor the pod memory query matched any series (a store or label mismatch);
  - when discovery lists no pod and no pod or node usage series names the node at all (a mistyped identity or an unrouted zone).
- No change to any HTTP route, response body, graph build, existing `Querier` / `QuerierSource` signature, or existing self-metric label set. Not breaking.

## Capabilities

### New Capabilities

- `node-pod-usage`: the embedder-facing query covering one node and a time range. It owns the request contract and validation, how pods are discovered over the range, how cAdvisor CPU, memory and network are attributed to each pod (including the host-network exclusion) and to the node itself, the result shape and its determinism, the bounds, and the outcomes when data is missing or a query fails.

### Modified Capabilities

- `upstream-backend-routing`:
  - The `kubelet` family's membership grows to include the eight cAdvisor queries (four pod-level, four node root-cgroup).
  - A routed range query is added, accepting only those eight queries, with the same backend selection, fail-closed, unmatched-zone and per-store concurrency rules as the instant path, plus a matrix fan-out merge rule and the same series and backend-failure self-metrics.
  - The evaluation-timeout requirement now also covers range queries. The existing response-size bound already applies to every upstream response body, range responses included.
- `upstream-query-cache`: range queries are explicitly outside the result cache and miss coalescing; the cache stays defined for instant queries only.

## Impact

- **Code:**
  - `pkg/promql`: range client, router and guard path, the eight new query constants with their `queryDims` / `queryFamily` entries, `RenderNodeUsage`, and the alignment helper.
  - `pkg/build`: the new resolver and its querier interface.
  - `.mockery.yaml` plus regenerated `pkg/build/mocks/`.
  - `pkg/promql` family and selector completeness tests, with the eight constants excluded from the empty-selector baseline as `QAppMetadata` is.
- **Dependencies:** none new. client_golang's `v1.API.QueryRange` is already linked.
- **Operations:** cAdvisor series must be in the store(s) serving `kubelet` and carry `cluster`, the configured `az` / `env` keys, `node`, `namespace`, `pod` and `container`, the same labelling contract as `kubelet_volume_stats_*`.
  - A deployment whose series carry no `cluster` label cannot use this query: the `unknown` bucket is not addressable.
  - The series names assume the kubelet's built-in cAdvisor collector. With the `PodAndContainerStatsFromCRI` feature gate enabled (Beta, default off as of Kubernetes 1.37), `/metrics/cadvisor` is served from the container runtime, and the series and labels are unverified.
  - `kube_pod_info` must carry its stock `host_network` label.
  - Node series need the kubelet's cAdvisor endpoint to export the root cgroup (`id="/"`) with the same `cluster` / `az` / `env` / `node` relabelling. On some cgroup v2 hosts the root-cgroup memory figure may be absent or differ from the v1 figure. An absent memory series leaves node memory empty while the CPU and network series still answer; a differing figure is returned as reported. Only when every root-cgroup series is absent is a pod-less node reported as unobserved.
- **Docs:**
  - `docs/upstream-metrics.md`: cAdvisor prerequisites, outside the graph inventory;
  - `docs/upstream-backend-routing.md`: `kubelet` family contents and range dispatch;
  - the README embedding section, in English and zh-TW;
  - a `# NOT breaking —` entry at the top of `docs/BREAKING.md`;
  - `CLAUDE.md`'s per-store-guard bullet and `.claude/rules/upstream-queries.md`: range queries take only the slot.
- **Tests:**
  - `pkg/promql` unit tests for the range client, dispatch, merge and renderer, with `httptest` servers for the timeout parameter and the response bound.
  - `pkg/build` unit tests on the mockery mock.
  - A VictoriaMetrics integration test with timestamped cAdvisor and `kube_pod_info` fixtures, including a sandbox-only network series, a host-network pod, a container restart and root-cgroup node series on two interfaces.
  - No goldens, since there is no HTTP route.
