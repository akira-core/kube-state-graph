# Access and backend differences

## Tools

| MCP server | Instant query | Range query | Lists |
|---|---|---|---|
| VictoriaMetrics (`mcp-victoriametrics`) | `query(query, time)` | `query_range(query, start, end, step)` | `metrics`, `labels`, `label_values`, `series` |
| Grafana (`mcp-grafana`) | `query_prometheus(datasourceUid, expr, queryType="instant", endTime)` | the same with `queryType="range"`, `startTime`, `stepSeconds` | `list_prometheus_metric_names`, `list_prometheus_label_values` |
| Prometheus (`prometheus-mcp-server`) | `execute_query(query, time)` | `execute_range_query(query, start, end, step)` | `list_metrics` |

Leave `step` out of instant queries: VictoriaMetrics uses it as the lookback. List tools can cut their output at a small default limit, so a name missing there is not proof; use the `count by (__name__)` query of step 2.

Without an MCP server, use the HTTP API. Send the query as POST, the sweep queries are too long for a URL:

```bash
curl -sS --fail-with-body -H @<header file> --data-urlencode 'query=<promql>' --data-urlencode 'time=<T>' <base>/api/v1/query
```

| Backend | `<base>` |
|---|---|
| Prometheus, Thanos Query, VictoriaMetrics single node | `http://<host>:<port>` |
| Mimir, Cortex | `http://<host>:<port>/prometheus`; the tenant goes in the header `X-Scope-OrgID` |
| VictoriaMetrics cluster | `http://<vmselect>:8481/select/<tenant>/prometheus` |

Keep credentials in a header file with mode 600 that the user creates. Never ask for them in the chat, print the file or put them on the command line.

If neither works, ask the user which backend to use and stop.

## Load

- At most three queries at a time. On HTTP 429 or 503 wait 10 seconds and send it again, twice at most. On a timeout or a "too many samples" error, add a matcher (`node`, `namespace`) or split the `or` parts into separate queries.
- The sweep returns at most five or ten rows per check. Keep `topk` in your own queries too.

## Same query, different answer

- **Empty** can mean: nothing matches the condition, the metric is not collected, a label is missing, or the window is too short. Drop the comparison, then the matchers one by one, before you call it healthy.
- **`increase()` on a series born in the window** misses its first event on Prometheus, Thanos and Mimir. VictoriaMetrics counts it from zero, so a restarted exporter with a new `instance` can turn an old total into a recent increase. For rare events also look at the plain value.
- **`increase()` returns fractions** on Prometheus. Read 1.03 restarts as 1.
- **`a or b` drops `b`** where both have the same labels, because the metric name is ignored. Tag each side with `label_replace`, as the sweep does.
- **"many-to-many matching not allowed"**: an object has two series on the "one" side of a join (two kube-state-metrics replicas, a pod that moved). Wrap that side in `topk by (<join labels>) (1, max by (…) (…))`.
- **Doubled sums**: one target is scraped by two jobs or two replicas. Check with `count by (job, prometheus, replica) (up{job=~".*(kubelet|cadvisor).*"})` and add a matcher that leaves one.
- **Thanos and Mimir** can answer 200 with partial data and a `warnings` field. Report it.
- **Recent data**: VictoriaMetrics hides the last 30 seconds. This is why T is a minute in the past.
- Write subqueries with a step, `[30m:1m]`; the default differs per backend.
- Use no MetricsQL functions (`label_copy`, `topk_avg`, `WITH`, `keep_metric_names`, `default`) unless you know that the backend is VictoriaMetrics.
- `/api/v1/alerts` and `/rules` are empty on VictoriaMetrics without vmalert. An empty `ALERTS` can also mean that alerts are not written to this store.
