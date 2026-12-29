# Proposal

## Why

Graphs and node details spend most of their time in VictoriaMetrics queries, and the slowest are the `kube_*` topology reads and the node detail. The store cannot be tuned, so the module has to ask it for less. Three costs are avoidable:

- A topology read returns every label kube-state-metrics exports, although the graph uses a few of them.
- Each node detail query finds out for itself which steps cAdvisor covered, by reading every CPU series of the node twice. That is most of its cost.
- The client library scans every answer several times while decoding it.

## What Changes

- **`/v1/graph` reads its ten largest kube-state-metrics families as an aggregation over the labels the graph uses.** Two body details change: the address of a pod that reported two in one window, and the image of a container that several stores hold at different times. `kubegraph.BodyVersion` is raised.
- **A node detail reads which steps cAdvisor missed once**, with the new query `node_detail_missing_steps`, and its figure queries leave those steps out by time. Its figures do not change. When that query fails, or stores differ, each figure query finds the steps itself, as today.
- **Instant answers are decoded in one pass.** The result is the one the client library gives, which still handles everything but plain rows.
- **BREAKING for Go callers of `Router.QueryNodeDetail` and `promql.Render`:** `node_detail_cpu_under_pressure` returns throttled and total periods per container instead of one ratio per pod, and `Render` returns new query strings for the ten families.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `cluster-topology-source`: which families are read as an aggregation, and over which labels; the address of a pod with two addresses.
- `graph-api`: what the result-size metric counts for an aggregated family.
- `node-detail`: the steps to leave out are read once.
- `upstream-backend-routing`: decoding, duplicate last-seen rows, and which store answers a node detail query.

## Impact

- `pkg/promql`, `pkg/build`, `pkg/kubegraph` (`BodyVersion`). No new dependency, setting or route.
- One new value of the self-metrics' `query` label. Result-size metrics count aggregated rows for the ten families.
