---
name: query-k8s-graph
description: Answers questions about Kubernetes state, now or in a past window, from VictoriaMetrics through its MCP server - where a pod ran and what owns it, its ArgoCD Application, who calls whom, which NetApp volume and aggregate back a PVC, what a failing node or aggregate affects, which pods waited on a busy node. Use when investigating pods, nodes, PVCs, Services, Applications, alerts or storage with VictoriaMetrics tools. Not for changing this repository's Go code.
---

# Query the Kubernetes graph by hand

VictoriaMetrics holds separate series; the relationships between them are not in any one series. This skill gives the joins that kube-state-graph does in Go, as MetricsQL you send through the VictoriaMetrics MCP server. The kube-state-graph server does not have to run.

Tools: `query`, `query_range`, `labels`, `label_values`, `series` of the VictoriaMetrics MCP server (`mcp__<server name>__query` and so on). If none is available, read [references/setup.md](references/setup.md) and stop.

## Placeholders

| Written | Replace with |
|---|---|
| `<K>` | `az="…",env="…",cluster="…"`, the three labels that identify one Kubernetes cluster |
| `<C>` | `cluster, az, env`, in every `by (…)` and `on (…)` |
| `<W>` | the window, END − START, as `6h`, `90m` or `5400s` |
| `<WS>` | the same window in seconds, as a plain number |

## Steps

1. **Fix the window once.** Choose START and END, and send every query with the `query` tool, `time` = END and `<W>` = END − START. Use the same END and `<W>` for the whole investigation; otherwise joined rows describe different moments. Take END at least one minute in the past. For "now", use `<W>` = `5m`.
2. **Identify the cluster.** Run this before any other query:

   ```promql
   count by (<C>) (group by (<C>, node) (last_over_time(kube_node_info[<W>])))
   ```

   One row is one cluster; the value is its number of nodes. The same `cluster` value with another `az` or `env` is **another cluster**. A name like `us-dev-c1` is composed output of kube-state-graph and matches no label: find the row with az `us`, env `dev`, cluster `c1`. If rows carry no `az` / `env`, call `labels` with match `kube_node_info` to find the real label names, or leave both out when they do not exist. If several rows fit the question, ask which one is meant.
3. **Read the reference for the question** (table below) and run its recipe.
4. **Explain every empty result** with "When a result is empty" before using it.
5. **Answer** as "Answering" says.

| Question about | Read |
|---|---|
| pod, owner, node, claim, image, ArgoCD Application, alerts, status | [references/kubernetes.md](references/kubernetes.md) |
| who calls whom, error ratio, latency, pods behind a Service | [references/calls.md](references/calls.md) |
| NetApp volume, aggregate, SVM, IOPS, latency, QoS limit, what a storage failure affects | [references/storage.md](references/storage.md) |
| busy node, CPU / memory / I/O pressure, throttling, noisy neighbour, usage trends | [references/node.md](references/node.md) |

A question that crosses areas starts where its named object is and follows the labels a recipe returns. Example: slow PVC → storage (volume, aggregate) → storage in reverse (other claims on it) → kubernetes (their pods).

## Which matcher fits which series

A matcher on a label the series lacks gives an empty result, not an error.

| Series | `<K>` | `namespace` | Note |
|---|---|---|---|
| `kube_pod_*`, `kube_persistentvolumeclaim_*`, `kube_service_*`, `kube_endpointslice_*`, controllers, `kubelet_volume_stats_*`, pod `container_*` | yes | yes | |
| `kube_node_*`, `node_pressure_*`, `container_*{id="/"}` | yes | **no** | select by `node` |
| `ALERTS` | `az`, `env` only | `namespace=~"<NS>\|"` | rules can drop `cluster`; node and storage alerts have no namespace. Check `cluster` on the rows |
| NetApp: `volume_labels`, `qos_*`, `aggr_*`, `node_labels`, `node_new_status`, `node_cpu_busy`, `node_total_*` | **no** | **no** | `cluster` is the **ONTAP** cluster, `node` an ONTAP controller; `az` / `env` may be absent |
| `traces_service_graph_*` | **no** | **no** | scope by pod UID; `cluster` is only where the trace came from |

If one family lacks `az` / `env` while `kube_node_info` has them, query it by `cluster` alone, but only when that name belongs to one row of step 2. Say that you assumed it.

## Rules for every query

- **Wrap info and state series in `last_over_time(…[<W>])`.** A bare selector misses everything that ended before END. The result means "seen in the window", not "present at END": for that, use `tlast_over_time`, whose value is the time of the last sample, and compare it with END.
- **Reduce each side with `group by (…)` before a join, a `count` or a `sum`.** Restarts and duplicate exporters leave several series for one object; a raw join then fails with `duplicate time series`, and a raw sum counts twice.
- **At most 100 values in one `=~"a|b"`**; split longer lists. Escape regex characters (`prod\\.eu`). With two alternations (namespaces and names), drop the pairs you did not ask for.
- **Bound the output.** The tools apply no limit: aggregate to the labels you need, use `topk`, and send `count(…)` first for a whole cluster or a long window. Pass `limit` (a number) to `series`, `labels` and `label_values`; a list of exactly that length is probably cut. Always give these three the `start` and `end` of the window: without them they read only today (UTC). They work in whole days, so they do not prove that something existed in the window.
- **Trends**: `query_range` with an explicit `step`. Keep the window divided by the step at about 100 points or fewer, and only a few series.
- `time`, `start` and `end` are strings, RFC 3339 with `Z` or Unix seconds. `step` is one unit, such as `5m`. Leave `tenant` out unless the user names one.
- **Send at most three queries at a time.** On HTTP 429 wait 10 seconds and send the same query again, twice at most. On a timeout, 422 or a size error, narrow the matchers or shorten the window instead.

## When a result is empty

Empty is not zero and not "healthy". Drop one matcher at a time, at the same END:

1. without `namespace` and the object name: a wrong name;
2. without `az` / `env`: this family lacks those labels;
3. `count(last_over_time(<metric>[<W>]))`: the family is not in this store, its exporter is not installed, or its kube-state-metrics allowlist is not set;
4. `count(last_over_time(kube_node_info[<W>]))` empty while `count(up)` at the current time answers: the window is outside retention, or topology lives in another store.

One MCP server sees one store. Kubernetes, NetApp, traces and alerts, and each zone, can be in different stores. If other VictoriaMetrics MCP servers are connected, look there; join across stores by carrying the values over yourself.

## Answering

- Give the window with its time zone, the cluster as az / env / cluster, and the values with units.
- Separate **observed** (a query returned it) from **inferred**, and **unknown** (no series, failed query, other store) from zero.
- Name each failed read. The rest of the answer is then partial.
- Metrics show that things happened together. Name a cause only as a hypothesis, with the evidence for it.
- No alert means "no alert fired in the window", not "healthy".
- Remove credentials (`user:password@`, `password=`, `token=`) from any label value you quote. If you saw one, say that the metrics expose it, without the value.
