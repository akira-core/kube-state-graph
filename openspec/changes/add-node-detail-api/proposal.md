# Proposal

## Why

An operator looking at a slow node wants to know whether one pod affected the whole node. Today the engine can only list a node's pods with their CPU, memory and network trends, and only to Go callers. It has no signal that work on the node was waiting, so a busy node and a contended node look the same. The same holds for storage: pods can stand still waiting for I/O, and nothing shows it.

Kernel pressure stall information (PSI) is that signal, and Kubernetes now exports it per pod through cAdvisor. On its own it misleads: PSI marks the pods that **waited**, not the pod that made them wait. A pod held back by its own CPU limit even raises the whole node's pressure on an idle machine. The answer needs pressure and consumption side by side.

## What Changes

- Add `GET /v1/node-detail`: for one node and one time window, a summary of evidence, never a verdict.
  - The node: how much of the window work was waiting (CPU, memory, I/O), its CPU and memory usage over the window and while work was waiting, and its capacity.
  - Each pod: usage over the window and while the node had waiting work, its share of the node's use, how long it waited and how long it stood still, for the pod and for each of its containers, how often its own CPU limit throttled it, and how many **other** pods were waiting.
  - Every ratio read from PSI sits in an object named `psi`, so a reader sees which figures come from it.
  - Whether pressure data was available, absent, all zero or failed to load, separately for the node and for the pods. "Unknown" never reads as "no pressure".
- Add the same summary to the Go package, as a lookup and as an `Engine` method that takes the route's query parameters.
- Add an opt-in to `build.ResolveNodePodUsage`, off by default, that adds pressure and CPU-throttling **time series** for the node and each pod.
- Read node pressure from node_exporter (`node_pressure_*`) and pod pressure from cAdvisor (`container_pressure_*`). Both are looked up in the stores serving the existing `kubelet` family, so no routing table changes.
- Reverse one earlier decision: node usage data was deliberately given no HTTP route. The time-series lookup still has none; only the summary is served.

Not in this change: a yes/no answer or a "culprit" field, container requests and comparisons with them, bytes or operations of I/O (I/O is shown as pressure only; the load of NetApp volumes stays on `/v1/storage-graph`), alert thresholds, ArgoCD Applications on the new route, time series over HTTP, time series per container, and storing node details through `BuildResult` / `CacheKey`.

Nothing here is breaking. Existing routes, bodies and Go calls are unchanged, and no new module dependency is added.

## Capabilities

### New Capabilities

- `node-detail`: the per-node evidence summary, covering its request contract, what each figure means, how missing data is reported, its response body and errors, and its Go entry points.

### Modified Capabilities

- `node-pod-usage`: gains the pressure opt-in. The rules that fix the query set, the failure behaviour, the bound order and the self-metric names are widened for it, and the "no HTTP route" rule is narrowed to the time-series lookup.
- `upstream-backend-routing`: the `kubelet` family also holds the PSI and throttling series and the node_exporter pressure series. Range queries accept the new pressure queries, and a routed instant query for the node summary is added. An unmatched zone gives an empty graph on the graph routes but a 404 on the new one.
- `graph-api`: the build timeout and the optional window cap also cover the new route.
- `embedded-result-caching`: the body version and the rule that failed inputs stay out of the body are scoped to graph bodies.

## Impact

- **HTTP**: one new route under `/v1/`, kept for v1's lifetime, with new error reasons `missing_node`, `node_not_observed`, `no_usage_series` and `too_many_series`. OpenAPI files are regenerated.
- **Go packages**: `pkg/promql` (new closed query set and renderer), `pkg/build` (summary lookup, pressure opt-in), `pkg/kubegraph` (parser, `Engine` method), a new small package for the JSON body. All additions; no exported interface gains a method.
- **Upstream load**: one summary issues 12 instant queries, all served by the existing result cache and coalescing, so many viewers of one node share them. The Go opt-in adds four uncached range queries to the current eight.
- **Data prerequisites**: Kubernetes 1.34 or later for pod pressure (on by default from there), node_exporter's pressure collector with `cluster` / `az` / `env` / `node` labels, and scrape rules that keep the pod-level cgroup series. Some popular chart defaults drop them; the documentation will name those charts.
- **Self-metrics**: new fixed values of the existing `query` label only.
