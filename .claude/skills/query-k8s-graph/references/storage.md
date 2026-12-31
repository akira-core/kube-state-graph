# NetApp storage

Contents: [claim to volume](#claim-to-volume) · [I/O](#io) · [QoS limit](#qos-limit) · [aggregates](#aggregates) · [controllers](#controllers) · [what a storage failure affects](#what-a-storage-failure-affects) · [busiest volumes](#busiest-volumes) · [limits of this join](#limits-of-this-join)

NetApp Harvest series take none of `<K>`. `<ONTAP>` is the ONTAP cluster, the `cluster` label of these series. Aggregate and SVM names (`aggr1`, `svm0`) repeat on every filer: always give them together with `cluster="<ONTAP>"`.

| Series | Meaning |
|---|---|
| `qos_read_ops`, `qos_write_ops`, `node_total_ops` | operations per second |
| `qos_read_latency`, `qos_write_latency`, `node_total_latency` | average latency in **microseconds** (400 = 0.4 ms) |
| `qos_read_data`, `qos_write_data`, `node_total_data` | bytes per second |
| `qos_policy_fixed_max_throughput_iops` / `_mbps` | limit in IOPS / in MiB per second |
| `aggr_space_used`, `aggr_space_total` | bytes |
| `node_cpu_busy` | percent |
| `aggr_new_status`, `node_new_status` | 1 = online, anything else = degraded |

All are gauges that Harvest has already resolved: read them with `last_over_time`, `max_over_time` or `avg_over_time`, never with `rate`.

## Claim to volume

1. Get `volumename` of the claim (`kubernetes.md`, Claims).
2. Make the token: replace every `-` with `_`. `pvc-9f3a-11d0` → `pvc_9f3a_11d0`.
3. The FlexVol is the volume whose name **ends with** the token. The regex is anchored, so write `.*` in front and nothing behind: `trident_pvc_9f3a_11d0` matches, its clone `trident_pvc_9f3a_11d0_clone` must not.

```promql
group by (<C>, svm, aggr, node, volume) (last_over_time(volume_labels{volume=~".*<TOKEN>"}[<W>]))
```

Here `cluster` is the ONTAP cluster and `node` the owning controller. Several claims: `volume=~".*<TOKEN1>|.*<TOKEN2>"`.

Several rows: keep those whose `az` / `env` equal the claim's or are absent; if none does, keep all and say that the zone differs. If more than one filer is left, report all of them as candidates. Two `aggr` or `node` values for one volume: it moved in the window, or a takeover happened; repeat with `5m`. A row without `aggr` is a FlexGroup, which spans aggregates: report only the SVM.

Empty: the StorageClass is not NetApp, or see [limits](#limits-of-this-join).

## I/O

`<FLEXVOL>` is the exact name from the previous step, or several joined with `|`. `lun=""` keeps the volume's own row: a LUN row repeats part of it, and adding both counts twice.

```promql
max by (__name__, <C>, svm, volume) (last_over_time({__name__=~"qos_(read|write)_(ops|latency|data)",cluster="<ONTAP>",volume=~"<FLEXVOL>",lun=""}[<W>]) keep_metric_names)
```

Use `5m` for the state at END: over a longer window a volume whose policy or SVM changed has an old and a new series, and `max` takes the larger. For the peak use `max_over_time`, for the mean `avg_over_time`. Two rows with different `az` / `env` are one volume read by two pollers: use one, do not add them. Empty means not measured, not idle.

The figures belong to the volume. When several pods mount the claim, say "shared by N pods" and give no per-pod figure.

## QoS limit

Take the policy from **all** rows, LUN rows included: on SAN only the LUN row names the real policy.

```promql
group by (cluster, svm, volume, lun, policy_group) (last_over_time({__name__=~"qos_(read|write)_(ops|latency|data)",cluster="<ONTAP>",volume=~"<FLEXVOL>",policy_group!=""}[<W>]))
```

Then the limit, by ONTAP cluster, SVM and policy name. The second query converts to bytes per second, comparable with `qos_*_data`:

```promql
min by (cluster, svm, name) (last_over_time(qos_policy_fixed_max_throughput_iops{cluster="<ONTAP>",svm="<SVM>",name=~"<POLICY>"}[<W>]))
```

```promql
1048576 * min by (cluster, svm, name) (last_over_time(qos_policy_fixed_max_throughput_mbps{cluster="<ONTAP>",svm="<SVM>",name=~"<POLICY>"}[<W>]))
```

Compare with read + write. `User-Best_effort` is ONTAP's default class and has no limit. Empty: try `policy_group=~"<POLICY>"` in place of `name` (and in `by`), then say that no limit is known. A policy can be shared by several volumes, whose use then adds up. Never quote another policy of the same SVM instead.

## Aggregates

Every row with a value other than 1 is degraded. No rows at all: unknown. Use `5m` for the state at END: after a takeover the former owner's row keeps its last value.

```promql
min by (<C>, aggr, node) (last_over_time(aggr_new_status{cluster="<ONTAP>"}[<W>]))
```

Used space in percent:

```promql
100 * min by (cluster, aggr) (last_over_time(aggr_space_used{cluster="<ONTAP>"}[<W>])) / min by (cluster, aggr) (last_over_time(aggr_space_total{cluster="<ONTAP>"}[<W>]))
```

Alerts on an aggregate: `ALERTS{alertstate="firing",aggr="<AGGR>"}`, with the form in `kubernetes.md`.

## Controllers

```promql
min by (__name__, cluster, node) (last_over_time({__name__=~"node_(new_status|cpu_busy|total_ops|total_latency|total_data)",cluster="<ONTAP>"}[<W>]) keep_metric_names)
```

A high `node_cpu_busy` is evidence, not a verdict. Model and serial number are labels of `node_labels{cluster="<ONTAP>"}`, which is not `kube_node_labels`.

## What a storage failure affects

One row per claim on an aggregate. For an SVM use `svm="<SVM>"`, for a controller `node="<CONTROLLER>"`. `k8s_cluster` is the Kubernetes cluster:

```promql
group by (ontap_cluster, aggr, svm, node, volume, k8s_cluster, az, env, namespace, persistentvolumeclaim) (label_replace(group by (ontap_cluster, aggr, svm, node, volume) (label_copy(last_over_time(volume_labels{cluster="<ONTAP>",aggr="<AGGR>"}[<W>]), "cluster", "ontap_cluster")), "pv_token", "$1", "volume", ".*(pvc_.+)") * on (pv_token) group_left (az, env, k8s_cluster, namespace, persistentvolumeclaim) group by (pv_token, az, env, k8s_cluster, namespace, persistentvolumeclaim) (label_transform(label_copy(last_over_time(kube_persistentvolumeclaim_info{volumename!=""}[<W>]), "cluster", "k8s_cluster", "volumename", "pv_token"), "pv_token", "-", "_")))
```

Add `az` / `env` to the claim side when the estate is large. An error about duplicate series means that one PV name appears on two claims; then do it in two steps: list the volumes, turn each name from `pvc_` on back into `pvc-…`, and match `volumename=~"…|…"`.

Then the pods, at most 100 claims per query. Drop (namespace, claim) pairs that the previous result does not contain:

```promql
group by (<C>, namespace, persistentvolumeclaim, pod) (last_over_time(kube_pod_spec_volumes_persistentvolumeclaims_info{<K>,namespace=~"<NS>",persistentvolumeclaim=~"<PVC>"}[<W>]))
```

FlexGroups are not in it, because their series have no `aggr`: list them with `volume_labels{cluster="<ONTAP>",aggr=""}` and call them possibly affected.

This list is a lower bound: say so, and name the volumes on the aggregate that matched no claim. `vol0` and `*_root` are the filer's own.

## Busiest volumes

QoS series carry no `aggr`; it comes from `volume_labels`. For throughput use `_data`. Never add latencies. A volume whose QoS rows lack `svm` drops out.

```promql
topk(10, sum by (cluster, svm, volume) (max by (__name__, cluster, svm, volume) (last_over_time({__name__=~"qos_(read|write)_ops",cluster="<ONTAP>",lun=""}[<W>]) keep_metric_names)) * on (cluster, svm, volume) group_left (aggr) group by (cluster, svm, volume, aggr) (last_over_time(volume_labels{cluster="<ONTAP>",aggr="<AGGR>"}[<W>])))
```

## Limits of this join

- It works only where the FlexVol name contains the PV name. Statically provisioned volumes and custom name templates never match. Compare `topk(20, count by (volume) (last_over_time(volume_labels{cluster="<ONTAP>"}[<W>])))` with the claim's `volumename`. The estate can configure another rewrite than `-` → `_`; ask.
- Trident economy drivers put many claims into one FlexVol: no figures exist per claim.
- No `volume_labels` at all: Harvest's volume template is off, or NetApp series are in another store.
