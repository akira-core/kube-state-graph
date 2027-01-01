# CPU and memory

Everything here is for one node: `node="<NODE>"` on cAdvisor and kubelet series, `instance="<INST>"` on node_exporter series. If cAdvisor series have no `node` label, use `instance` of the kubelet, or `pod=~"…"` with the node's pods from `kube_pod_info`.

## CPU

**Saturated?** Cores in use, cores present, and the share of time in which something waited:

```promql
label_replace(sum(rate(node_cpu_seconds_total{instance="<INST>",mode!~"idle|iowait|steal",<K>}[<W>])), "value", "cores_used", "", "")
or label_replace(count(node_cpu_seconds_total{instance="<INST>",mode="idle",<K>}), "value", "cores_total", "", "")
or label_replace(sum(rate(container_cpu_usage_seconds_total{node="<NODE>",container!="",image!="",<K>}[<W>])), "value", "cores_used_by_pods", "", "")
or label_replace(max(rate(node_pressure_cpu_waiting_seconds_total{instance="<INST>",<K>}[<W>])), "value", "waiting_share", "", "")
```

`cores_used` far above `cores_used_by_pods`: the load is outside pods (kubelet, container runtime, kernel, daemons on the host). Blame no pod for it.

**Who is hog, victim or throttled?** All three show high `cpu_waiting`, and the hog often waits longer than its victims. Get four figures per pod:

```promql
topk(10, sum by (namespace, pod) (rate(container_cpu_usage_seconds_total{node="<NODE>",container!="",image!="",<K>}[<W>])))
```

```promql
topk(10, max by (namespace, pod) (rate(container_pressure_cpu_waiting_seconds_total{node="<NODE>",pod!="",<K>}[<W>])) > 0.05)
```

Seconds waited per CPU second used:

```promql
topk(15, (max by (namespace, pod) (rate(container_pressure_cpu_waiting_seconds_total{node="<NODE>",pod!="",<K>}[<W>])) > 0.05) / on (namespace, pod) (sum by (namespace, pod) (rate(container_cpu_usage_seconds_total{node="<NODE>",container!="",image!="",<K>}[<W>])) > 0))
```

Share of periods in which its own CPU limit stopped it. No row: no limit:

```promql
topk(10, sum by (namespace, pod) (increase(container_cpu_cfs_throttled_periods_total{node="<NODE>",container!="",<K>}[<W>])) / (sum by (namespace, pod) (increase(container_cpu_cfs_periods_total{node="<NODE>",container!="",<K>}[<W>])) > 0))
```

Cores used per core requested. Below 1, it uses what it reserved. No row: no request:

```promql
topk(10, sum by (namespace, pod) (rate(container_cpu_usage_seconds_total{node="<NODE>",container!="",image!="",<K>}[<W>])) / on (namespace, pod) (sum by (namespace, pod) (max by (namespace, pod, container) (kube_pod_container_resource_requests{node="<NODE>",resource="cpu",<K>})) > 0))
```

| Cores used | Waited per CPU second | Throttled | It is |
|---|---|---|---|
| large part of the node, above its request or without one | low, below about 0.2 | no | the **hog** |
| large part of the node, within its request | low | no | entitled to it. Look for those that exceed their requests |
| large part of a **saturated** node, at its limit | any | above 0.25 | the **hog** all the same: its limit is too high for this node, do not advise raising it |
| small part of the node, at its limit | high | above 0.25 | held back by its **own limit**; raising the limit is the remedy, and no neighbour is to blame |
| small part of the node, did not grow | high, above about 0.5, and more than `<B>` ago (ask without the `> 0.05`, it hides the baseline) | no | a **victim**. If it is above its own request, add that the request is too low to protect it |

No single hog: add the pods up by workload. One workload with a large part that grew, in replicas or in use, is the hog. Only if none stands out is the node overcommitted; then say so and do not pick one:

```promql
topk(5, sum by (namespace, workload) (sum by (namespace, pod) (rate(container_cpu_usage_seconds_total{node="<NODE>",container!="",image!="",<K>}[<W>])) * on (namespace, pod) group_left (workload) topk by (namespace, pod) (1, max by (namespace, pod, workload) (label_replace(kube_pod_info{node="<NODE>",created_by_kind="ReplicaSet",<K>}, "workload", "${1}", "created_by_name", "(.+)-[0-9a-z]+") or label_replace(kube_pod_info{node="<NODE>",created_by_kind!="ReplicaSet",<K>}, "workload", "${1}", "created_by_name", "(.+)")))))
```

Requests and limits. A pod that uses far more than it requests was placed on the node under a false assumption. No row: none set:

```promql
sum by (namespace, pod, resource) (max by (namespace, pod, container, resource) (kube_pod_container_resource_requests{node="<NODE>",resource=~"cpu|memory",<K>}))
```

```promql
sum by (namespace, pod, resource) (max by (namespace, pod, container, resource) (kube_pod_container_resource_limits{node="<NODE>",resource=~"cpu|memory",<K>}))
```

**What changed?** Growth in cores against `<B>` ago. New pods count from zero:

```promql
topk(5, sum by (namespace, pod) (rate(container_cpu_usage_seconds_total{node="<NODE>",container!="",image!="",<K>}[<W>])) - (sum by (namespace, pod) (rate(container_cpu_usage_seconds_total{node="<NODE>",container!="",image!="",<K>}[<W>] offset <B>)) or 0 * sum by (namespace, pod) (rate(container_cpu_usage_seconds_total{node="<NODE>",container!="",image!="",<K>}[<W>]))))
```

Timeline, as range queries with `step` `1m`: `cpu_waiting` of the node, cores of the hog, waiting of the victim.

## Memory

**Short?**

```promql
label_replace(max(node_memory_MemAvailable_bytes{instance="<INST>",<K>}), "value", "available_bytes", "", "")
or label_replace(max(node_memory_MemTotal_bytes{instance="<INST>",<K>}), "value", "total_bytes", "", "")
or label_replace(sum(container_memory_working_set_bytes{node="<NODE>",container!="",image!="",<K>}), "value", "used_by_pods_bytes", "", "")
or label_replace(max(rate(node_pressure_memory_waiting_seconds_total{instance="<INST>",<K>}[<W>])), "value", "waiting_share", "", "")
or label_replace(max(increase(node_vmstat_oom_kill{instance="<INST>",<K>}[1h])), "value", "oom_kills_1h", "", "")
```

`oom_kills_1h` also counts containers killed at their own limit, so alone it does not show that the node was short.

**Do pods explain it?** Memory in use outside pods (container runtime, daemons, kernel). 1 to 3 GB is common. If this is the larger part, or the part that grew, the culprit is on the host: blame no pod.

```promql
max(node_memory_MemTotal_bytes{instance="<INST>",<K>} - node_memory_MemAvailable_bytes{instance="<INST>",<K>}) - sum(container_memory_working_set_bytes{node="<NODE>",container!="",image!="",<K>})
```

**Hog.** Peak of the last hour above the request, which is also the order in which the kubelet evicts. A pod without a request counts in full. The peak keeps pods that were killed, evicted or finished; for an older event set `time` just after it:

```promql
topk(10, max by (namespace, pod) (max_over_time(sum by (namespace, pod) (container_memory_working_set_bytes{node="<NODE>",container!="",image!="",<K>})[1h:1m])) - on (namespace, pod) (sum by (namespace, pod) (max by (namespace, pod, container) (max_over_time(kube_pod_container_resource_requests{node="<NODE>",resource="memory",<K>}[1h]))) or on (namespace, pod) 0 * max by (namespace, pod) (max_over_time(sum by (namespace, pod) (container_memory_working_set_bytes{node="<NODE>",container!="",image!="",<K>})[1h:1m]))))
```

**OOMKilled: whose fault?** Highest use of the killed container and its own limit. No `limit_bytes`: it has none:

```promql
label_replace(max by (namespace, pod, container) (max_over_time(container_memory_working_set_bytes{namespace="<NS>",pod="<POD>",container!="",image!="",<K>}[1h])), "value", "peak_bytes", "", "")
or label_replace(max by (namespace, pod, container) (max_over_time(kube_pod_container_resource_limits{namespace="<NS>",pod="<POD>",resource="memory",<K>}[1h])), "value", "limit_bytes", "", "")
```

- It has a limit, and the node had memory to spare: killed at its **own limit**. A leak or a limit that is too low. A fast leak dies between two samples, so a low figure here does not clear it.
- It has no limit or was far below it, and the node was short **at that moment**: killed by the node. If it leads the hog query above, it is the **hog**, although it was killed. Otherwise it is a **victim**: the kernel kills by priority, not by guilt, and a small BestEffort pod dies for a large neighbour.
- The node had memory to spare at that moment and the container has **no limit at all**: unexplained. Say so; do not blame the hog of a later minute. With a limit it is the first case, however low the sampled peak.
- `oom_killed` stays set after the container recovers. The sweep counts it only with a restart in the last hour; keep that condition.

**Evicted pods** keep a failed pod object: `pod_reason="Evicted"` in the sweep. The reason is in `kubelet_evictions`, see [node-health.md](node-health.md).

A pod with high `mem_waiting` near its own limit is thrashing: it also shows high `io_waiting`, and looks like a storage victim without being one.

## Limits of these figures

- Pod waiting (`container_pressure_*`) needs Kubernetes 1.34 and cgroup v2. Missing: victims cannot be measured. All exactly 0 on every pod: the kernel does not measure it. In both cases name the suspects and say that no victim can be shown, or use the application's own latency metrics.
- On a large node a few starved pods barely move the node's `waiting_share`. Judge victims by their own waiting.
- Restarts within the window make a pod's use look smaller than it is.
