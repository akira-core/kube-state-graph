---
name: diagnose-k8s-cluster
description: Diagnoses the state of a Kubernetes cluster from metrics in any PromQL backend (kube-state-metrics, kubelet, cAdvisor, node_exporter, NetApp Harvest, OpenTelemetry eBPF Instrumentation (OBI) or other service graph metrics) - which node is broken and which pods it hurts, which pod eats CPU or memory, which workload or NetApp volume eats storage I/O or network, which slow or failing service drags down the services that call it, and who suffers from it. Use for a cluster health check, a slow or restarting pod, a slow or failing service, a busy or NotReady node, slow storage, or a suspected noisy neighbour. Not for changing this repository's Go code.
---

# Diagnose a Kubernetes cluster from metrics

Goal: find what is wrong now, who causes it and who is hurt by it, and prove the link with numbers.

## The proof

"A hurts B" needs three findings about **one shared resource** (a node's CPU, memory, disk or NIC; a NetApp controller, aggregate, port or QoS policy), at the same time:

1. **Saturated**: work is queueing for the resource. Busy alone is not enough.
2. **Culprit**: A takes a large share of it, and its use rose when the trouble began.
3. **Victim**: B uses the same resource, takes little of it, and waits.

With one missing, call A a *suspect* and name the missing finding. Pain also travels along calls: whoever calls a slow service waits without sharing any resource with the culprit. Those callers are *indirect victims*, see [references/service-calls.md](references/service-calls.md). A pod that waits because of its **own** limit (CPU limit, memory limit, QoS policy) is no victim: the cause is the limit.

## Placeholders

<!-- Editors: write ${1} in label_replace. Claude Code replaces a dollar sign followed directly by a digit with the skill's arguments. -->

Queries are standard PromQL. Replace:

| Written | With |
|---|---|
| `<K>` | the matcher of one Kubernetes cluster, such as `cluster="prod"`. Nothing if the store holds one cluster; the comma left behind is valid |
| `<W>` | rate window: `5m`, or four scrape intervals if that is longer |
| `<B>` | how far back "before" is. It must lie before the trouble began: start with `1h`, then `1d`, then `7d` (step 4) |
| `<NODE>`, `<INST>`, `<IP>` | a Kubernetes node name, the `instance` of its node_exporter, its `internal_ip` (step 2) |
| `<NS>`, `<POD>`, `<PVC>` | namespace, pod and claim name; after `=~` a regular expression for several |
| `<ONTAP>`, `<CTRL>`, `<AGGR>`, `<VOLUME>` | `cluster`, `node`, `aggr` and `volume` of a NetApp row |

## Steps

### 1. Get access and fix the time

Use any tool that runs PromQL: an MCP server (`query`, `execute_query`, `query_prometheus`) or the HTTP API. For tool names, URLs, authentication and backend differences read [references/access.md](references/access.md).

Choose T, one minute ago or the time the user names, and evaluate **every** query at T. Then all rows describe the same moment. Without a clock, run `time()` and subtract 60.

### 2. Find out what you can see

Which sources exist, and how many clusters are in the store:

```promql
count by (__name__, cluster) ({__name__=~"kube_node_info|kube_pod_info|kube_node_status_condition|container_cpu_usage_seconds_total|container_pressure_cpu_waiting_seconds_total|container_fs_writes_bytes_total|container_network_receive_bytes_total|kubelet_volume_stats_available_bytes|node_cpu_seconds_total|node_pressure_cpu_waiting_seconds_total|node_mountstats_nfs_total_read_bytes_total|volume_labels|volume_avg_latency|qos_latency|node_filesystem_files|kubelet_volume_stats_inodes|container_cpu_cfs_periods_total|headroom_aggr_current_utilization|headroom_cpu_current_utilization|nic_util_percent|traces_service_graph_request_total|ALERTS"})
```

- A missing name makes that check **unknown**, never healthy. The same holds for a `check` of the node, NIC or claims sweep that returns no row at all.
- Several values of `cluster` on `kube_node_info`: pick one and set `<K>`; ask if the question does not tell. The label can have another name (`k8s_cluster`, plus `az` or `env`): look at one full `kube_node_info` series. On `volume_*`, `qos_*`, `headroom_*`, `nic_*`, `aggr_*`, `cluster` is the **ONTAP** cluster and `node` a storage controller, so these never take `<K>`.
- `count(kube_pod_info{exported_pod!=""})` not empty: kube-state-metrics labels are renamed. Use `exported_namespace`, `exported_pod`, `exported_node` for `kube_*`.

Nodes that node_exporter does not measure, and targets that vanished in the last hour:

```promql
max by (node, internal_ip) (kube_node_info{<K>}) unless on (node) label_replace(node_uname_info{<K>}, "node", "${1}", "nodename", "(.+)") unless on (internal_ip) label_replace(node_uname_info{<K>}, "internal_ip", "${1}", "instance", "(.+):[0-9]+")
```

```promql
group by (job, instance) (last_over_time(up{<K>}[1h])) unless group by (job, instance) (up{<K>} == 1)
```

node_exporter series mostly have no `node` label, only `instance`. Translate the instances you need, after the sweep: the address in `instance` is the `internal_ip` of `kube_node_info`, or `nodename` of `node_uname_info` is the node.

```promql
max by (node, internal_ip) (kube_node_info{<K>}) * on (internal_ip) group_left (instance) topk by (internal_ip) (1, max by (internal_ip, instance) (label_replace(node_uname_info{instance=~"<INST>",<K>}, "internal_ip", "${1}", "instance", "(.+):[0-9]+")))
```

From a node to its `<INST>` and `<IP>`, also for a node that is gone:

```promql
max by (node, internal_ip) (kube_node_info{node=~"<NODE>",<K>}) * on (internal_ip) group_left (instance) topk by (internal_ip) (1, max by (internal_ip, instance) (label_replace(last_over_time(node_uname_info{<K>}[6h]), "internal_ip", "${1}", "instance", "(.+):[0-9]+")))
```

### 3. Sweep

Run all of these, also when the question names one pod: its cause is often elsewhere. Each returns the worst few objects per `check`; a row is not yet a problem, compare it with the table in step 4.

**Nodes, as Kubernetes sees them.** Any row is a problem:

```promql
max by (node, condition, status) (kube_node_status_condition{condition=~".*Ready",status!="true",<K>}) == 1 or max by (node, condition, status) (kube_node_status_condition{condition!~".*Ready",status="true",<K>}) == 1
```

**Pods in trouble, by node.** Then the reasons:

```promql
count by (node) ((max by (namespace, pod) (kube_pod_status_ready{condition="true",<K>}) == 0 and on (namespace, pod) max by (namespace, pod) (kube_pod_status_phase{phase=~"Running|Pending",<K>}) == 1) * on (namespace, pod) group_left (node) topk by (namespace, pod) (1, max by (namespace, pod, node) (kube_pod_info{<K>})))
```

```promql
label_replace(topk(10, max by (namespace, pod, container) ({__name__=~"kube_pod_(init_)?container_status_restarts_total",<K>}) - min by (namespace, pod, container) (min_over_time({__name__=~"kube_pod_(init_)?container_status_restarts_total",<K>}[1h])) > 0), "check", "restarts_1h", "", "")
or label_replace(topk(10, max by (namespace, pod, container, reason) (max_over_time({__name__=~"kube_pod_(init_)?container_status_waiting_reason",reason!~"ContainerCreating|PodInitializing",<K>}[5m])) > 0), "check", "waiting", "", "")
or label_replace(topk(10, max by (namespace, pod, container) ({__name__=~"kube_pod_(init_)?container_status_last_terminated_reason",reason="OOMKilled",<K>}) == 1 and on (namespace, pod, container) (max by (namespace, pod, container) ({__name__=~"kube_pod_(init_)?container_status_restarts_total",<K>}) - min by (namespace, pod, container) (min_over_time({__name__=~"kube_pod_(init_)?container_status_restarts_total",<K>}[1h])) > 0)), "check", "oom_killed", "", "")
or label_replace(topk(10, max by (namespace, pod, container) ({__name__=~"kube_pod_(init_)?container_status_terminated_reason",reason="OOMKilled",<K>}) == 1 unless on (namespace, pod, container) max by (namespace, pod, container) ({__name__=~"kube_pod_(init_)?container_status_terminated_reason",reason="OOMKilled",<K>} offset 1h) == 1), "check", "oom_killed_now", "", "")
or label_replace(topk(10, max by (namespace, pod) (kube_pod_status_unschedulable{<K>}) == 1), "check", "unschedulable", "", "")
or label_replace(topk(10, max by (namespace, pod, reason) (kube_pod_status_reason{<K>}) == 1), "check", "pod_reason", "", "")
or label_replace(topk(10, max by (namespace, pod) (kube_pod_container_status_waiting_reason{reason=~"ContainerCreating|PodInitializing",<K>}) == 1 and on (namespace, pod) max by (namespace, pod) (kube_pod_container_status_waiting_reason{reason=~"ContainerCreating|PodInitializing",<K>} offset 10m) == 1), "check", "stuck_starting", "", "")
```

A failing init container has its own row; the app container then only says `PodInitializing`. Replicas that are missing, also when no pod could be created at all:

```promql
label_replace(topk(10, max by (namespace, deployment) (kube_deployment_spec_replicas{<K>}) - on (namespace, deployment) max by (namespace, deployment) (kube_deployment_status_replicas_available{<K>}) > 0), "check", "deployment_missing", "", "")
or label_replace(topk(10, max by (namespace, statefulset) (kube_statefulset_replicas{<K>}) - on (namespace, statefulset) max by (namespace, statefulset) (kube_statefulset_status_replicas_ready{<K>}) > 0), "check", "statefulset_missing", "", "")
```

Scaled to zero since `<B>`. Nothing is missing then, so the query above is silent:

```promql
label_replace(topk(10, max by (namespace, deployment) (kube_deployment_spec_replicas{<K>}) == 0 and on (namespace, deployment) max by (namespace, deployment) (kube_deployment_spec_replicas{<K>} offset <B>) > 0), "check", "deployment_scaled_to_0", "", "")
or label_replace(topk(10, max by (namespace, statefulset) (kube_statefulset_replicas{<K>}) == 0 and on (namespace, statefulset) max by (namespace, statefulset) (kube_statefulset_replicas{<K>} offset <B>) > 0), "check", "statefulset_scaled_to_0", "", "")
```

**Node resources:**

```promql
label_replace(topk(5, 1 - sum by (instance) (avg by (instance, mode) (rate(node_cpu_seconds_total{mode=~"idle|iowait|steal",<K>}[<W>])))), "check", "cpu_busy", "", "")
or label_replace(topk(5, avg by (instance) (rate(node_cpu_seconds_total{mode="steal",<K>}[<W>]))), "check", "cpu_steal", "", "")
or label_replace(topk(5, max by (instance) (rate(node_pressure_cpu_waiting_seconds_total{<K>}[<W>]))), "check", "cpu_waiting", "", "")
or label_replace(topk(5, max by (instance) (1 - node_memory_MemAvailable_bytes{<K>} / node_memory_MemTotal_bytes{<K>})), "check", "mem_used", "", "")
or label_replace(topk(5, max by (instance) (rate(node_pressure_memory_waiting_seconds_total{<K>}[<W>]))), "check", "mem_waiting", "", "")
or label_replace(topk(5, max by (instance) (rate(node_pressure_io_waiting_seconds_total{<K>}[<W>]))), "check", "io_waiting", "", "")
or label_replace(topk(5, max by (instance, device) (rate(node_disk_io_time_weighted_seconds_total{<K>}[<W>]))), "check", "disk_queue", "", "")
or label_replace(topk(5, max by (instance, device) ((rate(node_disk_read_time_seconds_total{<K>}[<W>]) + rate(node_disk_write_time_seconds_total{<K>}[<W>])) / (rate(node_disk_reads_completed_total{<K>}[<W>]) + rate(node_disk_writes_completed_total{<K>}[<W>]) > 1))), "check", "disk_latency_s", "", "")
or label_replace(topk(5, max by (instance, mountpoint) (1 - node_filesystem_avail_bytes{fstype!~"tmpfs|ramfs|overlay|squashfs|iso9660",mountpoint!~"/etc/(hosts|hostname|resolv.conf)",<K>} / node_filesystem_size_bytes{fstype!~"tmpfs|ramfs|overlay|squashfs|iso9660",mountpoint!~"/etc/(hosts|hostname|resolv.conf)",<K>})), "check", "fs_used", "", "")
or label_replace(topk(5, max by (instance, mountpoint) (1 - node_filesystem_files_free{fstype!~"tmpfs|ramfs|overlay|squashfs|iso9660",mountpoint!~"/etc/(hosts|hostname|resolv.conf)",<K>} / (node_filesystem_files{fstype!~"tmpfs|ramfs|overlay|squashfs|iso9660",mountpoint!~"/etc/(hosts|hostname|resolv.conf)",<K>} > 0))), "check", "fs_inodes_used", "", "")
or label_replace(topk(5, max by (instance) (node_nf_conntrack_entries{<K>} / node_nf_conntrack_entries_limit{<K>})), "check", "conntrack_used", "", "")
```

A lost node is missing here: it sends nothing. **For every node that is NotReady or vanished**, run this query again with `instance="<INST>",<K>` for `<K>` and `time` five minutes before its last answer ([references/node-health.md](references/node-health.md)). That is where the cause shows, a full filesystem for example.

Peaks of the last hour. High here and low above is trouble that ended or comes and goes; set T to the peak and sweep again:

```promql
label_replace(topk(5, max by (instance) (max_over_time(rate(node_pressure_cpu_waiting_seconds_total{<K>}[<W>])[1h:1m]))), "check", "cpu_waiting_peak", "", "")
or label_replace(topk(5, max by (instance) (max_over_time(rate(node_pressure_memory_waiting_seconds_total{<K>}[<W>])[1h:1m]))), "check", "mem_waiting_peak", "", "")
or label_replace(topk(5, max by (instance) (max_over_time(rate(node_pressure_io_waiting_seconds_total{<K>}[<W>])[1h:1m]))), "check", "io_waiting_peak", "", "")
or label_replace(topk(5, max by (node, namespace, pod) (max_over_time(rate(container_pressure_io_waiting_seconds_total{pod!="",<K>}[<W>])[1h:1m]))), "check", "pod_io_waiting_peak", "", "")
or label_replace(topk(5, max by (node, namespace, pod) (max_over_time(rate(container_pressure_cpu_waiting_seconds_total{pod!="",<K>}[<W>])[1h:1m]))), "check", "pod_cpu_waiting_peak", "", "")
```

**Node NICs**, share of line rate. Virtual devices report an invented speed, so they are left out:

```promql
label_replace(topk(5, max by (instance, device) (rate(node_network_receive_bytes_total{device!~"lo|veth.*|cali.*|lxc.*|eni.*|cilium.*|cni.*|docker.*|flannel.*|vxlan.*|geneve.*|tun.*|tap.*|br-.*|virbr.*|kube.*|dummy.*",<K>}[<W>]) / (node_network_speed_bytes{<K>} > 0))), "check", "nic_rx", "", "")
or label_replace(topk(5, max by (instance, device) (rate(node_network_transmit_bytes_total{device!~"lo|veth.*|cali.*|lxc.*|eni.*|cilium.*|cni.*|docker.*|flannel.*|vxlan.*|geneve.*|tun.*|tap.*|br-.*|virbr.*|kube.*|dummy.*",<K>}[<W>]) / (node_network_speed_bytes{<K>} > 0))), "check", "nic_tx", "", "")
or label_replace(topk(5, max by (instance) (rate(node_netstat_Tcp_RetransSegs{<K>}[<W>]) / (rate(node_netstat_Tcp_OutSegs{<K>}[<W>]) > 0))), "check", "tcp_retransmit", "", "")
```

**Pods, biggest users and longest waiters:**

```promql
label_replace(topk(5, sum by (node, namespace, pod) (rate(container_cpu_usage_seconds_total{container!="",image!="",<K>}[<W>]))), "check", "cpu_cores", "", "")
or label_replace(topk(5, sum by (node, namespace, pod) (container_memory_working_set_bytes{container!="",image!="",<K>})), "check", "memory_bytes", "", "")
or label_replace(topk(5, sum by (node, namespace, pod) (rate(container_fs_reads_bytes_total{container!="",<K>}[<W>]) + rate(container_fs_writes_bytes_total{container!="",<K>}[<W>]))), "check", "disk_bytes_s", "", "")
or label_replace(topk(5, sum by (node, namespace, pod) (rate(container_network_receive_bytes_total{pod!="",<K>}[<W>]) + rate(container_network_transmit_bytes_total{pod!="",<K>}[<W>])) unless on (namespace, pod) max by (namespace, pod) (kube_pod_info{host_network="true",<K>})), "check", "network_bytes_s", "", "")
```

```promql
label_replace(topk(5, max by (node, namespace, pod) (rate(container_pressure_cpu_waiting_seconds_total{pod!="",<K>}[<W>]))), "check", "cpu_waiting", "", "")
or label_replace(topk(5, max by (node, namespace, pod) (rate(container_pressure_memory_waiting_seconds_total{pod!="",<K>}[<W>]))), "check", "mem_waiting", "", "")
or label_replace(topk(5, max by (node, namespace, pod) (rate(container_pressure_io_waiting_seconds_total{pod!="",<K>}[<W>]))), "check", "io_waiting", "", "")
or label_replace(topk(5, sum by (node, namespace, pod) (increase(container_cpu_cfs_throttled_periods_total{container!="",<K>}[<W>])) / (sum by (node, namespace, pod) (increase(container_cpu_cfs_periods_total{container!="",<K>}[<W>])) > 0)), "check", "throttled", "", "")
```

When all five rows of a check are past the line of step 4, there are more. Pods that wait, per node:

```promql
label_replace(count by (node) (max by (node, namespace, pod) (rate(container_pressure_cpu_waiting_seconds_total{pod!="",<K>}[<W>])) > 0.1), "check", "cpu_waiting", "", "")
or label_replace(count by (node) (max by (node, namespace, pod) (rate(container_pressure_memory_waiting_seconds_total{pod!="",<K>}[<W>])) > 0.1), "check", "mem_waiting", "", "")
or label_replace(count by (node) (max by (node, namespace, pod) (rate(container_pressure_io_waiting_seconds_total{pod!="",<K>}[<W>])) > 0.1), "check", "io_waiting", "", "")
```

For another check, run its line alone with `> <line>` in place of `topk`. If cAdvisor series have no `node` label, take the node from `kube_pod_info`.

**Claims nearly full:**

```promql
label_replace(topk(5, max by (namespace, persistentvolumeclaim) (1 - kubelet_volume_stats_available_bytes{<K>} / kubelet_volume_stats_capacity_bytes{<K>})), "check", "bytes", "", "")
or label_replace(topk(5, max by (namespace, persistentvolumeclaim) (kubelet_volume_stats_inodes_used{<K>} / (kubelet_volume_stats_inodes{<K>} > 0))), "check", "inodes", "", "")
```

**NetApp**, when step 2 found `volume_*` or `qos_*`: run the sweep in [references/netapp.md](references/netapp.md).

**Calls between services**, when step 2 found `traces_service_graph_request_total`: run the sweep in [references/service-calls.md](references/service-calls.md).

**Alerts**, as leads:

```promql
count by (alertname, severity, namespace, node, instance) (ALERTS{alertstate="firing",<K>})
```

### 4. Judge the rows

| Check | Look closer at | Meaning |
|---|---|---|
| `cpu_busy` with node `cpu_waiting` | > 0.85 with > 0.1 | node CPU saturated. A hog held at its own limit keeps `cpu_busy` a little lower: count the waiting pods per node. `cpu_waiting` alone can come from one throttled pod |
| `mem_used`, `mem_waiting` | > 0.9, > 0.05 | memory short; evictions or OOM kills follow |
| `disk_queue` with `disk_latency_s` | both several times the value `<B>` earlier | disk saturated. A busy disk without latency is fine |
| `io_waiting` on a node | > 0.1 | something waits for storage. Low proves nothing on NFS, where many waits are not counted |
| `nic_rx`, `nic_tx` | > 0.8 | link saturated |
| `tcp_retransmit` | > 0.02 | loss on the path; covers only the node's own sockets |
| `cpu_steal` | > 0.05 | the hypervisor takes CPU; no pod is to blame |
| `fs_used`, `fs_inodes_used`, claims, `conntrack_used` | > 0.85 (`conntrack_used` > 0.75) | about to fail for everyone on it |
| pod `cpu_waiting`, `mem_waiting`, `io_waiting` | > 0.1 | the pod waits: victim, hog or own limit. Step 5 tells which |
| `throttled` | > 0.25 | stopped by its own CPU limit |

These are starting points, not standards. Compare every row you want to use with the past: send the **unchanged** query with `time` = T minus `<B>`. Half of the checks have no range, so an `offset` added by hand misses them.

- Different: that is the trouble. Find its start with a range query over the object, and keep `<B>` before it.
- The same: take the next larger `<B>` before you clear the row, the trouble can be older. Past its line at every date is a *chronic* problem, not a healthy one: name the biggest users as suspects and say that no growth can be shown. Exception: constant pod `io_waiting` on a fast volume is normal for a pod that does much I/O, see "Slow pod, fast volume" in [references/netapp.md](references/netapp.md).
- No row then: it may only be hidden, because `topk` and limits such as `> 0.05` drop small values. Ask for the object itself: the line without `topk` and without that limit, with its `namespace` and `pod` (or `instance`, `volume`) as matchers. A small value is the baseline: it grew. A pod that did not exist is new: compare its workload. Only if the store has no data that far back, say "no baseline", not "normal".

### 5. Prove each problem

Read the file for the resource and run its queries until you have all three findings of [the proof](#the-proof):

| Suspicion | Read |
|---|---|
| node NotReady, under pressure, rebooted, not measured; many unrelated pods bad on one node | [references/node-health.md](references/node-health.md) |
| node short of CPU or memory; a pod is throttled, OOMKilled, evicted or restarts | [references/cpu-memory.md](references/cpu-memory.md) |
| local disk slow, NIC full, packet loss, node traffic that no pod explains | [references/disk-network.md](references/disk-network.md) |
| NetApp volume, aggregate, controller or port; pods that use PVCs are slow | [references/netapp.md](references/netapp.md) |
| a service is slow or returns errors, and its own pods lack nothing; who else is hurt by a slow service or database | [references/service-calls.md](references/service-calls.md) |

Rules for all of them:

- **Work from the resource, not from the ranking.** The biggest user of a resource with room to spare harms nobody.
- **A culprit can be many small ones.** If no pod or volume stands out, add them up by workload before you say "overcommitted".
- **Same minutes.** Fetch the saturation, the culprit's use and the victim's waiting as range queries from before the trouble began, at most 60 points each, for the named objects and without `topk`. A coarse `step` only finds the start; for the order take the hour around it with `step` `1m`. Use the same window in all three. A difference below one window plus one scrape (about 10 minutes with NetApp, 5 without) is no order: call it "at the same time". Only a culprit that rises later than that is cleared. If a row is an event (OOM kill, eviction, restart), look at the minutes before the event, not at T.

**From a named slow pod**: where does it run, and what does it wait for? The resource where it waits is the one to prove. Its volumes: "From pod to volume" in [references/netapp.md](references/netapp.md).

```promql
label_replace(max by (node, created_by_kind, created_by_name) (kube_pod_info{namespace="<NS>",pod="<POD>",<K>}), "value", "placement", "", "")
or label_replace(sum(rate(container_cpu_usage_seconds_total{container!="",image!="",namespace="<NS>",pod="<POD>",<K>}[<W>])), "value", "cpu_cores", "", "")
or label_replace(sum(max by (container) (kube_pod_container_resource_limits{resource="cpu",namespace="<NS>",pod="<POD>",<K>})), "value", "cpu_limit", "", "")
or label_replace(sum(increase(container_cpu_cfs_throttled_periods_total{container!="",namespace="<NS>",pod="<POD>",<K>}[<W>])) / (sum(increase(container_cpu_cfs_periods_total{container!="",namespace="<NS>",pod="<POD>",<K>}[<W>])) > 0), "value", "throttled", "", "")
or label_replace(sum(container_memory_working_set_bytes{container!="",image!="",namespace="<NS>",pod="<POD>",<K>}), "value", "memory_bytes", "", "")
or label_replace(sum(max by (container) (kube_pod_container_resource_limits{resource="memory",namespace="<NS>",pod="<POD>",<K>})), "value", "memory_limit", "", "")
or label_replace(max(rate(container_pressure_cpu_waiting_seconds_total{namespace="<NS>",pod="<POD>",<K>}[<W>])), "value", "cpu_waiting", "", "")
or label_replace(max(rate(container_pressure_memory_waiting_seconds_total{namespace="<NS>",pod="<POD>",<K>}[<W>])), "value", "mem_waiting", "", "")
or label_replace(max(rate(container_pressure_io_waiting_seconds_total{namespace="<NS>",pod="<POD>",<K>}[<W>])), "value", "io_waiting", "", "")
```

**What was changed?** Settings that differ from `<B>` ago, with their new value, and pods younger than an hour (a rollout). A change that falls together with the onset is the cause to report: a limit that was just lowered is to be restored, not "raised". These are plain values without a rate window, so a range query dates them to one scrape. A limit that came with a rollout gives no `limit_now` row, because the pod names are new: compare a young pod's limits with those of its predecessor (same workload) at T minus `<B>`.

```promql
label_replace(topk(10, max by (namespace, pod, container, resource) (kube_pod_container_resource_limits{<K>}) != on (namespace, pod, container, resource) max by (namespace, pod, container, resource) (kube_pod_container_resource_limits{<K>} offset <B>)), "check", "limit_now", "", "")
or label_replace(topk(10, max by (namespace, deployment) (kube_deployment_spec_replicas{<K>}) != on (namespace, deployment) max by (namespace, deployment) (kube_deployment_spec_replicas{<K>} offset <B>)), "check", "replicas_now", "", "")
or label_replace(bottomk(10, time() - max by (namespace, pod) (kube_pod_created{<K>}) < 3600), "check", "new_pod_age_s", "", "")
```

Continue until every row past its line in step 4 is either explained or listed as unexplained. One incident often produces many rows: name the earliest cause once and its effects under it.

### 6. Report

Lead with the verdict, in the user's language:

1. **State**: healthy, degraded or failing, at T (with time zone), for which cluster.
2. **Problems**, worst first. For each: culprit → saturated resource → victims → services that call the victims, the number behind each, since when, and *proven* or *suspect*.
3. **Not a problem**: loud rows that you checked and cleared, in one line each. This stops the reader from chasing them.
4. **Unknown**: sources missing in step 2, failed queries, nodes without data.
5. **Next**: one action per problem. This skill only reads; changes are for a human.

Name the workload, not only the pod (`created_by_name` of `kube_pod_info`, without the ReplicaSet hash). Label values can hold credentials, in connection strings for example: never repeat them.
