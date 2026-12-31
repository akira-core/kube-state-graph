# Busy node

Contents: [check the series](#check-the-series) · [node usage](#node-usage) · [node pressure](#node-pressure) · [pod usage](#pod-usage) · [pod waiting](#pod-waiting) · [throttling](#throttling) · [while the node was waiting](#while-the-node-was-waiting) · [reading them together](#reading-them-together) · [trends](#trends)

`<N>` stands for `<K>,node="<NODE>"`. Use a window of at least 2 minutes. `<RES>` is `cpu`, `memory` or `io`.

Pressure (PSI) is the share of time, 0 to 1, in which work **waited** for a resource: `waiting` = at least one task waited, `stalled` = all of them did. It shows who waited, **not who caused it**.

Each cAdvisor selector below picks a different population. Copy it exactly:

| Selector | Picks |
|---|---|
| `id="/"` | the whole node, system daemons included |
| `container!="",container!="POD",namespace!="",pod!=""` | containers: for CPU and memory. Without it each pod counts twice |
| `container="",image="",namespace!="",pod!=""` | the pod's own cgroup: for pod pressure. Never add up containers' pressure |

## Check the series

```promql
count by (__name__) (last_over_time({__name__=~"kube_pod_info|container_cpu_usage_seconds_total|container_memory_working_set_bytes|container_pressure_cpu_waiting_seconds_total|node_pressure_cpu_waiting_seconds_total|container_cpu_cfs_periods_total|kube_node_status_capacity",<N>}[<W>]))
```

A missing name makes its figures **unknown**.

- `node_pressure_*` missing: node_exporter often lacks a `node` label. Look for the node in `instance` (`label_values` of `instance`, match `node_pressure_cpu_waiting_seconds_total{<K>}`). Then use `<K>,instance="<INSTANCE>"` in the `node_pressure_*` selectors **only**, also inside `w` of the `WITH` queries; every other selector keeps `<N>`. Say so.
- `container_pressure_*` missing: it needs Kubernetes 1.34 or later, and some charts drop it.

Is cAdvisor scraped once? The result must be 1. With 2 or more, every sum below is multiplied: add a `job` or replica matcher that leaves one, to every `container_*` selector:

```promql
count(last_over_time(container_cpu_usage_seconds_total{id="/",<N>}[5m]))
```

Is pod pressure really collected? Exactly 0 means that the kernel does not measure it, so every pod's pressure is unknown:

```promql
max(last_over_time(container_pressure_cpu_waiting_seconds_total{container="",image="",namespace!="",pod!="",<N>}[<W>]))
```

## Node usage

CPU cores used, memory bytes used (means over the window), and capacity:

```promql
sum(increase(container_cpu_usage_seconds_total{id="/",<N>}[<W>])) / <WS>
```

```promql
max(avg_over_time(container_memory_working_set_bytes{id="/",<N>}[<W>]))
```

```promql
max by (resource) (last_over_time(kube_node_status_capacity{resource=~"cpu|memory",<N>}[<W>]))
```

The first two empty: the scrape configuration drops `id="/"`, as several charts do. A sum over pods is then only a lower bound; call it that.

## Node pressure

```promql
label_replace(max(rate(node_pressure_cpu_waiting_seconds_total{<N>}[<W>])), "signal", "cpu_waiting", "", "") or label_replace(max(rate(node_pressure_memory_waiting_seconds_total{<N>}[<W>])), "signal", "memory_waiting", "", "") or label_replace(max(rate(node_pressure_memory_stalled_seconds_total{<N>}[<W>])), "signal", "memory_stalled", "", "") or label_replace(max(rate(node_pressure_io_waiting_seconds_total{<N>}[<W>])), "signal", "io_waiting", "", "") or label_replace(max(rate(node_pressure_io_stalled_seconds_total{<N>}[<W>])), "signal", "io_stalled", "", "")
```

There is no CPU `stalled` for a node. The worst two minutes, for windows up to 5 hours:

```promql
max_over_time((max(rate(node_pressure_<RES>_waiting_seconds_total{<N>}[2m])))[<W>:1m])
```

Keep these as separate `rate` calls: a `__name__` regex inside `rate` mixes different metrics without an error.

## Pod usage

Cores, then bytes. Both are means over the whole window: a pod that ran a sixth of it shows a sixth of its use.

```promql
topk(20, sum by (namespace, pod) (increase(container_cpu_usage_seconds_total{container!="",container!="POD",namespace!="",pod!="",<N>}[<W>])) / <WS>)
```

```promql
topk(20, sum by (namespace, pod) (sum_over_time(container_memory_working_set_bytes{container!="",container!="POD",namespace!="",pod!="",<N>}[<W>])) / on () group_left () max(count_over_time(container_memory_working_set_bytes{<N>}[<W>])))
```

Do not shorten the memory query to `avg_over_time`: each restart is a new series, and the sum would count the pod's memory once per restart. For a peak use `max_over_time` with one container per row. A pod that `kube_pod_info` lists on the node but that is missing here has unknown usage.

## Pod waiting

Share of the window in which each pod waited. `_stalled_` instead of `_waiting_` works for all three resources:

```promql
topk(20, sum by (namespace, pod) (increase(container_pressure_<RES>_waiting_seconds_total{container="",image="",namespace!="",pod!="",<N>}[<W>])) / <WS>)
```

Values slightly above 1 are scrape timing: read them as 1. For the containers of one pod, use the container selector and add `container` to `by`.

## Throttling

Share of scheduling periods in which the CPU **limit** stopped a pod; the most throttled cgroup counts. No row means no CPU limit. `container=""` stays in on purpose: it is the pod-level limit.

```promql
topk(20, max by (namespace, pod) (sum by (namespace, pod, container) (increase(container_cpu_cfs_throttled_periods_total{container!="POD",namespace!="",pod!="",<N>}[<W>])) / sum by (namespace, pod, container) (increase(container_cpu_cfs_periods_total{container!="POD",namespace!="",pod!="",<N>}[<W>]))))
```

## While the node was waiting

Means over the window hide a short incident. These weight each minute by the node's own waiting. Both need node_exporter and cAdvisor in the same store. Steps of `1m` and lookback `2m` fit windows up to 5 hours; for a day use `5m` for both and 300 instead of 120.

Which pods waited at those moments (0.1 and more is worth naming):

```promql
WITH (n = {<N>}, w = max(rate(node_pressure_<RES>_waiting_seconds_total{n}[2m]))) topk(20, sum_over_time((w * on () group_right () sum by (namespace, pod) (increase(container_pressure_<RES>_waiting_seconds_total{container="",image="",namespace!="",pod!="",n}[2m]) / 120))[<W>:1m]) / on () group_left () sum_over_time((w)[<W>:1m]))
```

Whose CPU it was at those moments, as a share of the node's use:

```promql
WITH (n = {<N>}, w = max(rate(node_pressure_cpu_waiting_seconds_total{n}[2m]))) topk(20, sum_over_time((w * on () group_right () sum by (namespace, pod) (increase(container_cpu_usage_seconds_total{container!="",container!="POD",namespace!="",pod!="",n}[2m])))[<W>:1m]) / on () group_left () sum_over_time((w * sum(increase(container_cpu_usage_seconds_total{id="/",n}[2m])))[<W>:1m]))
```

How full the node was at those moments, 1 = all cores in use:

```promql
WITH (n = {<N>}, w = max(rate(node_pressure_cpu_waiting_seconds_total{n}[2m]))) sum_over_time((w * sum(increase(container_cpu_usage_seconds_total{id="/",n}[2m]) / 120))[<W>:1m]) / sum_over_time((w)[<W>:1m]) / max(last_over_time(kube_node_status_capacity{resource="cpu",n}[<W>]))
```

Empty or NaN: the node never waited, or a series is missing; the node pressure recipe tells which. Near gaps in scraping these are approximate. Check for gaps with `count_over_time(container_cpu_usage_seconds_total{id="/",<N>}[<W>])` against window / scrape interval: pods look calm when cAdvisor was not scraped during the incident.

## Reading them together

| Node waiting on CPU, and | Points to |
|---|---|
| node full, one large share | one pod used most of the node in those minutes |
| node full, many small shares, many pods waiting | too many pods for the node |
| node full, shares add up to much less than 1 | work outside pods, or pods without series |
| node **not** full, a pod throttled | that pod's own limit; one such pod can raise the node's figure a lot |

"In the same minutes" is the strongest statement these figures support. I/O has waiting only, no usage per pod; for a pod on NetApp continue in `storage.md`. High I/O waiting is evidence, low is not proof: waits of direct I/O on NFS are not counted.

## Trends

Send with `query_range`. `<L>` is the larger of the step and `2m`. Pin one pod or use `topk_avg(5, …)`:

```promql
sum by (namespace, pod) (rate(container_cpu_usage_seconds_total{container!="",container!="POD",namespace!="",pod="<POD>",<N>}[<L>]))
```

```promql
max by (node) (rate(node_pressure_<RES>_waiting_seconds_total{<N>}[<L>]))
```

```promql
max by (namespace, pod) (rate(container_pressure_<RES>_waiting_seconds_total{container="",image="",namespace!="",pod="<POD>",<N>}[<L>]))
```

Network of a pod, bytes per second. Here the series sit on the sandbox, so use no `container` matcher. Ignore it for pods with `host_network="true"` in `kube_pod_info`: it is the whole node's traffic.

```promql
sum by (namespace, pod) (rate(container_network_receive_bytes_total{namespace!="",pod="<POD>",<N>}[<L>]))
```
