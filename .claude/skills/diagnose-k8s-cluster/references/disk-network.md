# Local disk and network

`<INST>` is the node_exporter instance of the node, `<DEV>` a disk such as `sda`, `<NIC>` a physical interface or bond.

## Which traffic appears where

| Volume type | Pod's disk counters | Node's disk | Pod's network counters | Node's NIC |
|---|---|---|---|---|
| local disk, emptyDir, hostPath | yes | yes | no | no |
| iSCSI, FC, NVMe LUN | yes | yes, as its own device | no | iSCSI and NVMe/TCP: yes |
| NFS | **no** | **no** | **no** | **yes** |

NFS and iSCSI mounts are made by the host. A pod that fills the NIC through an NFS volume therefore shows zeros in all its own counters. Zero is not innocence: look for NIC traffic that the pods do not explain, and continue in [netapp.md](netapp.md).

## Disk

**Saturated?** Queue and latency together, compared with `<B>` ago:

```promql
label_replace(max by (device) (rate(node_disk_io_time_weighted_seconds_total{instance="<INST>",<K>}[<W>])), "value", "queue", "", "")
or label_replace(max by (device) ((rate(node_disk_read_time_seconds_total{instance="<INST>",<K>}[<W>]) + rate(node_disk_write_time_seconds_total{instance="<INST>",<K>}[<W>])) / (rate(node_disk_reads_completed_total{instance="<INST>",<K>}[<W>]) + rate(node_disk_writes_completed_total{instance="<INST>",<K>}[<W>]) > 0)), "value", "latency_s", "", "")
or label_replace(max by (device) (rate(node_disk_read_bytes_total{instance="<INST>",<K>}[<W>]) + rate(node_disk_written_bytes_total{instance="<INST>",<K>}[<W>])), "value", "bytes_s", "", "")
```

Ignore `%util` (`node_disk_io_time_seconds_total`): near 1 means "never idle", which an SSD or a LUN handles easily. `dm-*` devices repeat the traffic of the disks under them; never add them up.

**Culprit.** Bytes and operations per pod. Small operations can saturate a disk at few bytes, so check both:

```promql
topk(5, sum by (namespace, pod, device) (rate(container_fs_reads_bytes_total{node="<NODE>",container!="",device=~"(/dev/)?<DEV>",<K>}[<W>]) + rate(container_fs_writes_bytes_total{node="<NODE>",container!="",device=~"(/dev/)?<DEV>",<K>}[<W>])))
```

```promql
topk(5, sum by (namespace, pod, device) (rate(container_fs_reads_total{node="<NODE>",container!="",device=~"(/dev/)?<DEV>",<K>}[<W>]) + rate(container_fs_writes_total{node="<NODE>",container!="",device=~"(/dev/)?<DEV>",<K>}[<W>])))
```

Compare the sum with `bytes_s` of the device. What is missing is the host, or buffered writes that the filesystem does not charge to a pod. A volume attached minutes ago can show an empty `device`.

Latency up, but operations and bytes of the device unchanged: the culprit is **not on this node**. The disk is a share of something larger (a hypervisor datastore, a SAN LUN, a cloud volume). Several nodes slow in the same minutes: run the culprit query without `node="<NODE>"` and add `node` to the `by` list, or see [netapp.md](netapp.md) for a LUN. Only this node, with operations or bytes flat at a round number: the limit of its own volume. Otherwise report a disk that is slow from outside, and name no pod.

**Victims.** Share of time waiting for I/O:

```promql
topk(10, max by (namespace, pod) (rate(container_pressure_io_waiting_seconds_total{node="<NODE>",pod!="",<K>}[<W>])))
```

The culprit is in this list too, usually first. A victim has a small share of the bytes and operations **and** waits clearly longer than `<B>` ago. A rise from almost nothing to about 1 % is a measurable effect, not harm; say it like that. High `mem_waiting` on the same pod: it thrashes on its own memory, see [cpu-memory.md](cpu-memory.md).

**Filling up.** Hours until a filesystem is full at the present pace; negative or very large means not soon:

```promql
min by (mountpoint) (node_filesystem_avail_bytes{instance="<INST>",fstype!~"tmpfs|ramfs|overlay|squashfs",<K>}) / (-1 * min by (mountpoint) (deriv(node_filesystem_avail_bytes{instance="<INST>",fstype!~"tmpfs|ramfs|overlay|squashfs",<K>}[1h])) > 0) / 3600
```

## Network

**Saturated?** `nic_rx`, `nic_tx` of the sweep are shares of line rate. If `node_network_speed_bytes` is missing or belongs to a virtual machine, its number can be invented: compare with other nodes and with `<B>` ago, and look for loss:

```promql
label_replace(sum by (device) (rate(node_network_receive_drop_total{instance="<INST>",device="<NIC>",<K>}[<W>]) + rate(node_network_transmit_drop_total{instance="<INST>",device="<NIC>",<K>}[<W>])), "value", "drops_s", "", "")
or label_replace(sum by (device) (rate(node_network_receive_errs_total{instance="<INST>",device="<NIC>",<K>}[<W>]) + rate(node_network_transmit_errs_total{instance="<INST>",device="<NIC>",<K>}[<W>])), "value", "errors_s", "", "")
or label_replace(sum(rate(node_softnet_dropped_total{instance="<INST>",<K>}[<W>])), "value", "softnet_dropped_s", "", "")
```

Errors point to cable, port or driver. Drops alone are weak evidence: some are unwanted packets.

**Culprit.** Pods on the host network report the whole node's traffic. Without the last line, CNI agents, `kube-proxy` and `node-exporter` lead every ranking:

```promql
topk(5, sum by (namespace, pod) (rate(container_network_receive_bytes_total{node="<NODE>",pod!="",<K>}[<W>]) + rate(container_network_transmit_bytes_total{node="<NODE>",pod!="",<K>}[<W>]))
unless on (namespace, pod) max by (namespace, pod) (kube_pod_info{host_network="true",<K>}))
```

Do not add `container!=""`: these series belong to the pod's sandbox.

Traffic on the NIC that no pod explains, in bytes per second, received and sent. Large: host-mounted storage (NFS, iSCSI), image pulls or host-network pods:

```promql
label_replace(sum(rate(node_network_receive_bytes_total{instance="<INST>",device="<NIC>",<K>}[<W>])) - (sum(sum by (namespace, pod) (rate(container_network_receive_bytes_total{node="<NODE>",pod!="",<K>}[<W>])) unless on (namespace, pod) max by (namespace, pod) (kube_pod_info{host_network="true",<K>})) or vector(0)), "direction", "received", "", "")
or label_replace(sum(rate(node_network_transmit_bytes_total{instance="<INST>",device="<NIC>",<K>}[<W>])) - (sum(sum by (namespace, pod) (rate(container_network_transmit_bytes_total{node="<NODE>",pod!="",<K>}[<W>])) unless on (namespace, pod) max by (namespace, pod) (kube_pod_info{host_network="true",<K>})) or vector(0)), "direction", "sent", "", "")
```

It can be negative: traffic between two pods of one node never reaches the NIC.

1. **Storage?** Only if the amount matches. The query gives reads and writes together: compare it with received **plus** sent. For one direction put `volume_read_data` (received) or `volume_write_data` (sent) in place of `volume_total_data`. Bytes per second of the NetApp volumes whose claims are used on this node, for PVs named `pvc-<uuid>`. A shared claim's figure covers all nodes that mount it:

```promql
topk(10, max by (pv_key, namespace, persistentvolumeclaim, pod) (label_replace(
max by (namespace, persistentvolumeclaim, volumename) (kube_persistentvolumeclaim_info{volumename=~"pvc-[0-9a-f]+(-[0-9a-f]+){4}",<K>})
* on (namespace, persistentvolumeclaim) group_right (volumename)
(max by (namespace, pod, persistentvolumeclaim) (kube_pod_spec_volumes_persistentvolumeclaims_info{<K>}) and on (namespace, pod) max by (namespace, pod) (kube_pod_info{node="<NODE>",<K>})),
"pv_key", "${1}_${2}_${3}_${4}_${5}", "volumename", "pvc-([0-9a-f]+)-([0-9a-f]+)-([0-9a-f]+)-([0-9a-f]+)-([0-9a-f]+)"))
* on (pv_key) group_left (cluster, svm, volume)
topk by (pv_key) (1, max by (pv_key, cluster, svm, volume) (label_replace(avg_over_time(volume_total_data{volume=~".*pvc_[0-9a-f]+(_[0-9a-f]+){4}.*"}[10m]), "pv_key", "${1}", "volume", ".*pvc_([0-9a-f]+_[0-9a-f]+_[0-9a-f]+_[0-9a-f]+_[0-9a-f]+).*"))))
```

   node_exporter with the `mountstats` collector names the export directly:

```promql
topk(5, sum by (export) (rate(node_mountstats_nfs_total_read_bytes_total{instance="<INST>",<K>}[<W>]) + rate(node_mountstats_nfs_total_write_bytes_total{instance="<INST>",<K>}[<W>])))
```

2. **No match: a pod on the host network?** Its own traffic cannot be separated. CPU that rose with the traffic makes one a *suspect*, never proven:

```promql
topk(5, sum by (namespace, pod) (rate(container_cpu_usage_seconds_total{node="<NODE>",container!="",image!="",<K>}[<W>])) and on (namespace, pod) max by (namespace, pod) (kube_pod_info{host_network="true",node="<NODE>",<K>}))
```

3. **Neither**: image pulls or a process on the host. Say that the source is unknown.

**Victims.** No metric says how long a pod waited for the network. Use, in this order: the application's own latency or error metrics, drops on the pod's interface, retransmits of the node. With a full NIC and a clear culprit but none of these, report the other pods of the node as *exposed*, not as hurt.

A pod's traffic has another end. The pod on another node with about the same rate in the opposite direction is its peer, and that node's NIC carries it too.
