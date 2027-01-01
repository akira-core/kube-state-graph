# Broken node

Shared resource: the node itself. Culprit: the node, or what exhausted it. Victims: the pods on it.

## 1. What is lost

Which agents of the node still answer. Use `<IP>` from step 2 of the skill, or the node name when `instance` holds names:

```promql
max by (job, instance, metrics_path) (up{instance=~"<IP>:.*|<NODE>",<K>})
```

| Ready | kubelet `up` | node_exporter `up` | Points to |
|---|---|---|---|
| `unknown` | 0 | 0 or no series | the host or its network is gone |
| `unknown` | 0 | 1 | the kubelet stopped; the host lives and containers may still run |
| `unknown` | 1 | 1 | the kubelet cannot reach the API server |
| `false` | 1 | 1 | the kubelet runs and reports a fault: container runtime, CNI, disk |
| true | 0 on one `metrics_path` only | 1 | a scrape problem, not a node problem |
| true | 1 | 0 | node_exporter stopped, or its scrape hangs: an NFS mount that no longer answers, or a starved CPU. Look at the pods with claims on this node, and for other nodes with the same fault |

`unknown` appears 40 to 50 seconds after the last heartbeat. Pods on the node then turn not ready, and eviction starts about five minutes later. Until then they keep phase `Running`, so never use the phase to find victims.

Marks that a person or a controller set. A cordoned or draining node is usually planned work:

```promql
max by (node, key, effect) (kube_node_spec_taint{node="<NODE>",<K>})
```

## 2. Since when, and what came before

Last time the agents answered, as Unix time, and the last boot:

```promql
max by (job, instance) (max_over_time(timestamp(up{instance=~"<IP>:.*|<NODE>",<K>} == 1)[6h:1m]))
```

```promql
max by (instance) (last_over_time(node_boot_time_seconds{instance="<INST>",<K>}[6h]))
```

A boot time inside the window is a reboot. Then run the node queries of the sweep with `instance="<INST>",<K>` for `<K>` and `time` five minutes **before** the last answer, and again an hour earlier. Without that matcher they show the five worst nodes, and a missing row says nothing about this one. They tell whether CPU, memory, disk or a full filesystem led to the loss. Pressure conditions of that time count too: `kube_node_status_condition{node="<NODE>",status="true",<K>} == 1`. If all was calm, say that the metrics do not show the reason.

Was it flapping? More than 2 changes is:

```promql
max by (node) (changes(kube_node_status_condition{condition="Ready",status="true",node="<NODE>",<K>}[1h]))
```

Does the container runtime hang? Seconds since the kubelet last listed its containers: normally below about 30, and at 180 the node turns NotReady. The quantile below it shows a slow runtime only; while a list hangs it is empty or NaN, and it never exceeds 10:

```promql
max by (node) (time() - kubelet_pleg_last_seen_seconds{node="<NODE>",<K>})
```

```promql
histogram_quantile(0.99, sum by (le) (rate(kubelet_pleg_relist_duration_seconds_bucket{node="<NODE>",<K>}[<W>])))
```

Evictions, by reason. The second part catches a first eviction that `increase` misses. Signals that end in `.limit` are a pod over its own storage limit, not a node problem:

```promql
sum by (instance, node, eviction_signal) (increase(kubelet_evictions{<K>}[1h])) > 0 or sum by (instance, node, eviction_signal) (kubelet_evictions{<K>} unless kubelet_evictions{<K>} offset 1h)
```

`MemoryPressure` and `DiskPressure` stay true for five minutes after recovery. Check the underlying value before you call them current.

## 3. Who is hurt

Pods that ran there, with their workload, that are not ready now:

```promql
max by (namespace, pod, created_by_kind, created_by_name) (kube_pod_info{node="<NODE>",<K>}) and on (namespace, pod) max by (namespace, pod) (kube_pod_status_ready{condition="true",<K>}) == 0 and on (namespace, pod) max by (namespace, pod) (kube_pod_status_phase{phase=~"Running|Pending",<K>}) == 1
```

How bad it is for each workload: desired replicas that are not available. All of them gone is an outage, some is reduced capacity:

```promql
max by (namespace, deployment) (kube_deployment_spec_replicas{<K>}) - on (namespace, deployment) max by (namespace, deployment) (kube_deployment_status_replicas_available{<K>}) > 0
```

```promql
max by (namespace, statefulset) (kube_statefulset_replicas{<K>}) - on (namespace, statefulset) max by (namespace, statefulset) (kube_statefulset_status_replicas_ready{<K>}) > 0
```

A StatefulSet pod on a lost node is not replaced until the node returns or its pod object is deleted, and its claim stays attached.

The dead node sends no cAdvisor data, so its pods are missing from every usage ranking. Their use is **unknown**, not zero.

## 4. Is it the node at all

Share of running pods that are not ready, per node:

```promql
count by (node) ((max by (namespace, pod) (kube_pod_status_ready{condition="true",<K>}) == 0 and on (namespace, pod) max by (namespace, pod) (kube_pod_status_phase{phase="Running",<K>}) == 1) * on (namespace, pod) group_left (node) topk by (namespace, pod) (1, max by (namespace, pod, node) (kube_pod_info{<K>}))) / on (node) count by (node) ((max by (namespace, pod) (kube_pod_status_phase{phase="Running",<K>}) == 1) * on (namespace, pod) group_left (node) topk by (namespace, pod) (1, max by (namespace, pod, node) (kube_pod_info{<K>})))
```

- One node far above the others, with unrelated workloads: the node.
- One workload bad on every node: the workload, its configuration or what it depends on.
- Pods with claims bad on every node: storage, see [netapp.md](netapp.md).
