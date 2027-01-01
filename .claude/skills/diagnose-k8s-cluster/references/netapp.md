# NetApp storage

Contents: [reading the figures](#reading-the-figures) · [sweep](#sweep) · [judge](#judge) · [culprit](#culprit) · [QoS limit](#qos-limit) · [victims](#victims) · [from volume to pod](#from-volume-to-pod) · [from pod to volume](#from-pod-to-volume) · [rule out](#rule-out)

Shared resource: a controller (`node`), an aggregate (`aggr`), a port, or a QoS policy. Culprit: a volume, and through its claim a workload. Victims: other volumes on the same resource, and their pods. They can be in other namespaces and other Kubernetes clusters.

## Reading the figures

- Series come from NetApp Harvest. All are gauges that are already rates or averages: use `avg_over_time` or `max_over_time`, **never `rate`**. Harvest polls every 1 to 3 minutes, so use windows of `10m`.
- `cluster` is the ONTAP cluster, `<ONTAP>`; `node` is a controller, `<CTRL>`. Never put `<K>` on these series. Aggregate, SVM and volume names repeat between ONTAP clusters: always keep `cluster`.
- Latency is in **microseconds**. Latency 0 means too few operations to measure, not fast.
- `nic_util_percent` and `fcp_util_percent` are **fractions**, 0 to 1. Other `_percent` and `_busy` figures are 0 to 100.
- `…_mbps` is megabytes, not megabits, per second. Whether ONTAP counts 10^6 or 2^20 bytes is not certain: allow 5 %.
- `volume_*` carries `aggr` and `node`. `qos_*` carries neither, is missing before Harvest 25.02 unless it was enabled, and is the better source where it exists. If `volume_avg_latency` is missing, use `qos_latency` and `qos_ops`, and take `aggr` and `node` from `volume_labels`.
- A FlexGroup spans aggregates: its `aggr` is a list (`aggr1,aggr2`) or empty. The queries below leave it out; report it apart.

## Sweep

Performance, worst five per check:

```promql
label_replace(topk(5, max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_avg_latency[10m])) / 1000 and max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_total_ops[10m])) > 20), "check", "volume_latency_ms", "", "")
or label_replace(topk(5, (max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_avg_latency[10m])) and max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_total_ops[10m])) > 20) / on (cluster, svm, volume) group_left () (max by (cluster, svm, volume) (avg_over_time(volume_avg_latency[1h] offset <B>)) > 0)), "check", "volume_latency_times_before", "", "")
or label_replace(topk(5, max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_total_ops[10m]))), "check", "volume_ops", "", "")
or label_replace(topk(5, max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_total_data[10m]))), "check", "volume_bytes_s", "", "")
```

Shared resources:

```promql
label_replace(topk(5, 100 * max by (cluster, node) (avg_over_time(headroom_cpu_current_utilization[10m])) / (max by (cluster, node) (avg_over_time(headroom_cpu_optimal_point_utilization[10m])) > 0) and on (cluster, node) max by (cluster, node) (headroom_cpu_optimal_point_confidence_factor) >= 2), "check", "controller_capacity_used", "", "")
or label_replace(topk(5, 100 * max by (cluster, node, aggr) (avg_over_time(headroom_aggr_current_utilization[10m])) / (max by (cluster, node, aggr) (avg_over_time(headroom_aggr_optimal_point_utilization[10m])) > 0) and on (cluster, node, aggr) max by (cluster, node, aggr) (headroom_aggr_optimal_point_confidence_factor) >= 2), "check", "aggregate_capacity_used", "", "")
or label_replace(topk(5, max by (cluster, node) (avg_over_time(node_cpu_busy[10m]))), "check", "controller_cpu_busy", "", "")
or label_replace(topk(5, max by (cluster, node, aggr) (avg_over_time(aggr_disk_max_busy[10m]))), "check", "aggregate_disk_busy", "", "")
or label_replace(topk(5, 100 * max by (cluster, node, nic) (avg_over_time(nic_util_percent[10m]))), "check", "port_used", "", "")
or label_replace(topk(5, 100 * max by (cluster, node, port) (avg_over_time(fcp_util_percent[10m]))), "check", "fc_port_used", "", "")
```

Peaks of the last hour. High here and low above: set T to the peak and sweep again:

```promql
label_replace(topk(5, max_over_time((max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_avg_latency[10m])) / 1000 and max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_total_ops[10m])) > 20)[1h:5m])), "check", "volume_latency_ms_peak", "", "")
or label_replace(topk(5, max_over_time((100 * max by (cluster, node, aggr) (avg_over_time(headroom_aggr_current_utilization[10m])) / (max by (cluster, node, aggr) (avg_over_time(headroom_aggr_optimal_point_utilization[10m])) > 0) and on (cluster, node, aggr) max by (cluster, node, aggr) (headroom_aggr_optimal_point_confidence_factor) >= 2)[1h:5m])), "check", "aggregate_capacity_used_peak", "", "")
or label_replace(topk(5, max_over_time((100 * max by (cluster, node) (avg_over_time(headroom_cpu_current_utilization[10m])) / (max by (cluster, node) (avg_over_time(headroom_cpu_optimal_point_utilization[10m])) > 0) and on (cluster, node) max by (cluster, node) (headroom_cpu_optimal_point_confidence_factor) >= 2)[1h:5m])), "check", "controller_capacity_used_peak", "", "")
or label_replace(topk(5, max_over_time((100 * max by (cluster, node, nic) (avg_over_time(nic_util_percent[10m])))[1h:5m])), "check", "port_used_peak", "", "")
```

Broken or full:

```promql
label_replace(topk(10, max by (cluster, node) (node_new_status) == 0), "check", "controller_down", "", "")
or label_replace(topk(10, max by (cluster, node, aggr) (aggr_new_status) == 0), "check", "aggregate_not_online", "", "")
or label_replace(topk(10, max by (cluster, svm, volume) (volume_new_status) == 0), "check", "volume_not_online", "", "")
or label_replace(topk(10, max by (cluster, node, aggr) (aggr_space_used_percent) > 85), "check", "aggregate_space", "", "")
or label_replace(topk(10, max by (cluster, svm, volume) (volume_size_used_percent) > 90), "check", "volume_space", "", "")
or label_replace(topk(10, max by (cluster, svm, volume) (volume_inode_used_percent) > 90), "check", "volume_inodes", "", "")
```

```promql
topk(20, {__name__=~"health_.+_alerts",__name__!~"health_(ems|license|support)_alerts"} == 1)
```

## Judge

| Check | Look closer at | Meaning |
|---|---|---|
| `volume_latency_ms`, `volume_latency_times_before` | > 5 ms **and** > 2 times before | this volume is slow now |
| `controller_capacity_used`, `aggregate_capacity_used` | > 100 | past the optimal point: more load costs latency for everyone on it. 80 to 100: little room |
| `controller_cpu_busy`, `aggregate_disk_busy` | > 80, > 90 | only a hint. ONTAP fills idle CPU with background work; believe it together with slow volumes |
| `port_used`, `fc_port_used` | > 80 | port saturated. 50 to 80 and more than twice the value before: not saturated, but find out what changed |

No row for `…_capacity_used` is not good news: the metric is missing, or its confidence is too low. Then use the busy figures and say that they are weaker.

Which resource do the slow volumes share? Count them:

```promql
count by (cluster, node, aggr) ((max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_avg_latency[10m])) > 5000 and max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_total_ops[10m])) > 20) > on (cluster, svm, volume) group_left () 2 * max by (cluster, svm, volume) (avg_over_time(volume_avg_latency[1h] offset <B>)))
```

- several volumes on **one aggregate**, others on that controller fine → the aggregate
- volumes on **all aggregates of one controller** → the controller or its ports
- **one volume**, or only volumes of one policy → a [QoS limit](#qos-limit), or its own client
- volumes of **all controllers** → the network between, or the clients

## Culprit

Share of the operations and of the bytes on the saturated resource. For an aggregate add `aggr="<AGGR>"` to both selectors of each query:

```promql
topk(5, max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_total_ops{cluster="<ONTAP>",node="<CTRL>"}[10m])) / on (cluster, node) group_left () sum by (cluster, node) (max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_total_ops{cluster="<ONTAP>",node="<CTRL>"}[10m]))))
```

```promql
topk(5, max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_total_data{cluster="<ONTAP>",node="<CTRL>"}[10m])) / on (cluster, node) group_left () sum by (cluster, node) (max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_total_data{cluster="<ONTAP>",node="<CTRL>"}[10m]))))
```

Growth against `<B>` ago, in operations per second. Use `volume_total_data` for a saturated port:

```promql
topk(5, max by (cluster, svm, volume) (avg_over_time(volume_total_ops{cluster="<ONTAP>",node="<CTRL>"}[10m])) - (max by (cluster, svm, volume) (avg_over_time(volume_total_ops{cluster="<ONTAP>"}[10m] offset <B>)) or 0 * max by (cluster, svm, volume) (avg_over_time(volume_total_ops{cluster="<ONTAP>",node="<CTRL>"}[10m]))))
```

No volume above about 0.3? A StatefulSet has one volume per replica. Add them up by claim family (claim name without the trailing number):

```promql
topk(5, sum by (k8s, namespace, claims) (max by (k8s, namespace, claims, persistentvolumeclaim, pv_key) (label_replace(label_replace(label_replace(kube_persistentvolumeclaim_info{volumename=~"pvc-[0-9a-f]+(-[0-9a-f]+){4}"}, "k8s", "${1}", "cluster", "(.+)"), "claims", "${1}", "persistentvolumeclaim", "(.+?)(-[0-9]+)?"), "pv_key", "${1}_${2}_${3}_${4}_${5}", "volumename", "pvc-([0-9a-f]+)-([0-9a-f]+)-([0-9a-f]+)-([0-9a-f]+)-([0-9a-f]+)"))
* on (pv_key) group_left () sum by (pv_key) (max by (pv_key, svm, volume) (label_replace(avg_over_time(volume_total_ops{cluster="<ONTAP>",node="<CTRL>",volume=~".*pvc_[0-9a-f]+(_[0-9a-f]+){4}.*"}[10m]), "pv_key", "${1}", "volume", ".*pvc_([0-9a-f]+_[0-9a-f]+_[0-9a-f]+_[0-9a-f]+_[0-9a-f]+).*"))))
/ on () group_left () sum(max by (svm, volume) (avg_over_time(volume_total_ops{cluster="<ONTAP>",node="<CTRL>"}[10m]))))
```

The culprit has a large share, alone or as a family, **and** grew. A volume that was always large is the normal load of this array: then ask what else changed, a takeover for example. If no volume grew, the load may come from ONTAP itself (snapshot, SnapMirror, scrub, volume move).

**A port**: find the SVM and the interface that fill it. `port` can be a link aggregate (`a0a`) or a VLAN on it (`a0a-100`), while `nic` is the physical port; `ports` of `net_port_status` connects them:

```promql
topk(5, max by (cluster, node, port, svm, lif) (avg_over_time(lif_recv_data{cluster="<ONTAP>",node="<CTRL>"}[10m]) + avg_over_time(lif_sent_data{cluster="<ONTAP>",node="<CTRL>"}[10m])))
```

Then the volumes of that SVM whose bytes **grew** (the growth query with `volume_total_data`), not the largest. Check that volumes explain the traffic: bytes per second on all interfaces that no volume accounts for, at T and at T minus `<B>`:

```promql
sum by (cluster) (max by (cluster, node, svm, lif) (avg_over_time(lif_recv_data{cluster="<ONTAP>"}[10m]) + avg_over_time(lif_sent_data{cluster="<ONTAP>"}[10m]))) - sum by (cluster) (max by (cluster, svm, volume) (avg_over_time(volume_total_data{cluster="<ONTAP>"}[10m])))
```

If this rest grew with the port and no volume did, the traffic is not volume I/O (replication or backup, for example). Name the port and the interface, say that the source is unknown, and blame no workload.

## QoS limit

A volume at its limit is slow while controller and aggregate have room. The limit is the cause. In a shared policy, a culprit and victims exist inside the policy.

Policies and the volumes in them:

```promql
topk(20, max by (cluster, svm, volume, lun, policy_group) (avg_over_time(qos_ops{cluster="<ONTAP>",volume=~"<VOLUME>",policy_group!=""}[10m])))
```

Is the limit shared by all volumes of the policy (`capacity_shared="true"`), or has each volume its own?

```promql
qos_policy_fixed_labels{cluster="<ONTAP>"} and on (cluster, name) label_replace(max by (cluster, policy_group) (qos_ops{cluster="<ONTAP>",volume=~"<VOLUME>",policy_group!=""}), "name", "${1}", "policy_group", "(.+)")
```

Use of the limit in percent: operations, then bytes. `shared`: all volumes of a shared policy together. `each`: the busiest volume of a policy with one limit per volume:

```promql
label_replace(topk(10, 100 * sum by (cluster, policy_group) (max by (cluster, policy_group, svm, volume, workload) (avg_over_time(qos_ops{cluster="<ONTAP>",policy_group!="",lun="",workload!~".*__[0-9]{4}-.*"}[10m]))) / on (cluster, policy_group) max by (cluster, policy_group) (label_replace(qos_policy_fixed_max_throughput_iops{cluster="<ONTAP>"} > 0, "policy_group", "${1}", "name", "(.+)")) and on (cluster, policy_group) label_replace(qos_policy_fixed_labels{cluster="<ONTAP>",capacity_shared="true"}, "policy_group", "${1}", "name", "(.+)")), "if", "shared", "", "")
or label_replace(topk(10, 100 * max by (cluster, policy_group) (avg_over_time(qos_ops{cluster="<ONTAP>",policy_group!="",lun="",workload!~".*__[0-9]{4}-.*"}[10m])) / on (cluster, policy_group) max by (cluster, policy_group) (label_replace(qos_policy_fixed_max_throughput_iops{cluster="<ONTAP>"} > 0, "policy_group", "${1}", "name", "(.+)")) and on (cluster, policy_group) label_replace(qos_policy_fixed_labels{cluster="<ONTAP>",capacity_shared!="true"}, "policy_group", "${1}", "name", "(.+)")), "if", "each", "", "")
```

```promql
label_replace(topk(10, 100 * sum by (cluster, policy_group) (max by (cluster, policy_group, svm, volume, workload) (avg_over_time(qos_total_data{cluster="<ONTAP>",policy_group!="",lun="",workload!~".*__[0-9]{4}-.*"}[10m]))) / 1e6 / on (cluster, policy_group) max by (cluster, policy_group) (label_replace(qos_policy_fixed_max_throughput_mbps{cluster="<ONTAP>"} > 0, "policy_group", "${1}", "name", "(.+)")) and on (cluster, policy_group) label_replace(qos_policy_fixed_labels{cluster="<ONTAP>",capacity_shared="true"}, "policy_group", "${1}", "name", "(.+)")), "if", "shared", "", "")
or label_replace(topk(10, 100 * max by (cluster, policy_group) (avg_over_time(qos_total_data{cluster="<ONTAP>",policy_group!="",lun="",workload!~".*__[0-9]{4}-.*"}[10m])) / 1e6 / on (cluster, policy_group) max by (cluster, policy_group) (label_replace(qos_policy_fixed_max_throughput_mbps{cluster="<ONTAP>"} > 0, "policy_group", "${1}", "name", "(.+)")) and on (cluster, policy_group) label_replace(qos_policy_fixed_labels{cluster="<ONTAP>",capacity_shared!="true"}, "policy_group", "${1}", "name", "(.+)")), "if", "each", "", "")
```

Adaptive policies have a limit per volume:

```promql
topk(10, 100 * max by (cluster, svm, volume, policy_group, workload) (avg_over_time(qos_ops{cluster="<ONTAP>"}[10m])) / on (cluster, svm, workload) group_left () (max by (cluster, svm, workload) (qos_workload_max_throughput_iops{cluster="<ONTAP>",is_adaptive="Yes"}) > 0))
```

```promql
topk(10, 100 * max by (cluster, svm, volume, policy_group, workload) (avg_over_time(qos_total_data{cluster="<ONTAP>"}[10m])) / 1e6 / on (cluster, svm, workload) group_left () (max by (cluster, svm, workload) (qos_workload_max_throughput_mbps{cluster="<ONTAP>",is_adaptive="Yes"}) > 0))
```

`qos_queue_delay_qos_limit_wait_time`, where it exists (rare), is direct proof: microseconds that operations waited for the limit. Missing means not measured.

Above about 85 with high latency: throttled. SAN volumes can have the policy on the LUN row only; then drop `lun=""`.

## Victims

Volumes on the saturated resource that became slow, with latency in milliseconds. For an aggregate add `aggr="<AGGR>"`:

```promql
topk(20, (max by (cluster, node, aggr, svm, volume) (avg_over_time(volume_avg_latency{cluster="<ONTAP>",node="<CTRL>"}[10m])) > on (cluster, svm, volume) group_left () 2 * max by (cluster, svm, volume) (avg_over_time(volume_avg_latency{cluster="<ONTAP>"}[1h] offset <B>))) / 1000)
```

The culprit is usually in this list as well. The victims are the others: low share, latency up. A volume without history has no row; look at its latency alone.

Volumes of other aggregates or controllers that stayed fast confirm where the problem is. Name one or two.

## From volume to pod

Trident names a FlexVol `<prefix>_` + the PV name with `-` written as `_`. Claims of all volumes on the resource, for PVs named `pvc-<uuid>`. Leave `<K>` empty here to find victims in every Kubernetes cluster:

```promql
max by (pv_key, cluster, namespace, persistentvolumeclaim) (label_replace(kube_persistentvolumeclaim_info{volumename=~"pvc-[0-9a-f]+(-[0-9a-f]+){4}",<K>}, "pv_key", "${1}_${2}_${3}_${4}_${5}", "volumename", "pvc-([0-9a-f]+)-([0-9a-f]+)-([0-9a-f]+)-([0-9a-f]+)-([0-9a-f]+)"))
* on (pv_key) group_right (cluster, namespace, persistentvolumeclaim)
max by (pv_key, ontap, aggr, svm, volume) (label_replace(label_replace(volume_labels{cluster="<ONTAP>",node="<CTRL>",volume=~".*pvc_[0-9a-f]+(_[0-9a-f]+){4}.*"}, "pv_key", "${1}", "volume", ".*pvc_([0-9a-f]+_[0-9a-f]+_[0-9a-f]+_[0-9a-f]+_[0-9a-f]+).*"), "ontap", "${1}", "cluster", "(.+)"))
```

Add `volume=~"<VOLUME>"` to `volume_labels` for a few volumes only. Then the pods, with node. Leave `<K>` empty here too: pods of the same name can exist in two clusters. If the cluster label has another name (step 2 of the skill), use it for `cluster` on the `kube_*` side of both queries:

```promql
max by (cluster, namespace, persistentvolumeclaim, pod) (kube_pod_spec_volumes_persistentvolumeclaims_info{persistentvolumeclaim=~"<PVC>",namespace=~"<NS>",<K>}) * on (cluster, namespace, pod) group_left (node, created_by_kind, created_by_name) topk by (cluster, namespace, pod) (1, max by (cluster, namespace, pod, node, created_by_kind, created_by_name) (kube_pod_info{<K>}))
```

- Drop (cluster, namespace, claim) combinations that you did not ask for. The `cluster` of a row is the `<K>` for every further query about that pod.
- Several pods share one claim: the figures belong to the volume. Say "one of these N pods", or separate them by the NIC traffic of their nodes, see [disk-network.md](disk-network.md).
- No match: a Kubernetes cluster that this store does not hold, a client outside Kubernetes, an imported volume, a custom name template, or an *economy* driver, which puts many claims into one FlexVol (`trident_qtree_pool_…`, `trident_lun_pool_…`). Then name the volume and say that the claim is unknown. For `ontap-san-economy` the PV name is in the `lun` label of `lun_*`.

## From pod to volume

```promql
max by (namespace, persistentvolumeclaim, volumename, storageclass) (kube_persistentvolumeclaim_info{namespace="<NS>",<K>}) * on (namespace, persistentvolumeclaim) group_right (volumename, storageclass) max by (namespace, pod, persistentvolumeclaim) (kube_pod_spec_volumes_persistentvolumeclaims_info{namespace="<NS>",pod="<POD>",<K>})
```

Write `-` as `_` in `volumename`, and search for the volume that **ends** with it. A clone has a further suffix:

```promql
max by (cluster, node, aggr, svm, volume) (volume_labels{volume=~".*<PV_WITH_UNDERSCORES>"})
```

Then check the volume, its aggregate, its controller, its policy and its ports in the sweep.

## Rule out

- **Slow pod, fast volume.** The volume's latency is low while the pod waits for I/O: the cause is between them (node NIC, network) or in the pod (memory thrash, CPU). See [disk-network.md](disk-network.md) and [cpu-memory.md](cpu-memory.md). If the wait is the same as `<B>` ago, the volume always has more than about 1 operation in flight (below), and NIC and `tcp_retransmit` of the node are under their lines, the pod simply does much I/O: list it under *Not a problem*.

```promql
max by (cluster, svm, volume) (avg_over_time(volume_total_ops{volume=~"<VOLUME>"}[10m]) * avg_over_time(volume_avg_latency{volume=~"<VOLUME>"}[10m])) / 1e6
```

- **Missing volumes.** During a controller failure Harvest leaves out partial data, so the victims vanish just then. Compare the number of volumes with `<B>` ago, and check that Harvest itself works:

```promql
(count by (cluster, node) (group by (cluster, node, svm, volume) (volume_labels)) or 0 * count by (cluster, node) (volume_labels offset <B>)) - on (cluster, node) count by (cluster, node) (group by (cluster, node, svm, volume) (volume_labels offset <B>))
```

```promql
max by (datacenter, poller, name, target, reason) (metadata_component_status{type="collector"} == 2 or metadata_component_status{type="collector",reason!~"running|no instances|object not available on cluster|API not found|MetroCluster.*"} == 1) or max by (datacenter, poller, target) (metadata_target_status) == 1
```

  Any row, `connection error` or `auth failed` for example, means that Harvest is blind there. A poller that stopped has no row at all:

```promql
group by (poller) (last_over_time(metadata_target_status[1h])) unless group by (poller) (metadata_target_status)
```

- A controller that gained volumes took over from its partner, and carries the load of both: the failed partner is the cause.
