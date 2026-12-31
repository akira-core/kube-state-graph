# Kubernetes objects

Contents: [pod](#pod) · [owner](#owner) · [workload to pods](#workload-to-pods) · [node](#node) · [claims](#claims) · [images](#images) · [ArgoCD Application](#argocd-application) · [alerts and status](#alerts-and-status) · [not covered](#not-covered)

Info series have value 1: read the labels.

## Pod

Node, UID and IP. The value is when the pod was last seen (Unix seconds); clearly before END means it is gone.

```promql
max by (<C>, namespace, pod, uid, node, pod_ip) (tlast_over_time(kube_pod_info{<K>,namespace="<NS>",pod="<POD>"}[<W>]))
```

Several `uid`s: the pod was recreated, the greatest value is the newest. One `uid` with two rows: `node` and `pod_ip` were filled in later. For the reverse, match `pod_ip="<IP>"`; host-network pods share the node's IP, so several can match.

## Owner

```promql
group by (<C>, namespace, pod, owner_kind, owner_name) (last_over_time(kube_pod_owner{<K>,namespace="<NS>",pod="<POD>",owner_is_controller="true"}[<W>]))
```

`ReplicaSet` → ask for its Deployment. Empty: no Deployment owns it. Ask again without `owner_kind`, because another kind, such as `Rollout`, may; otherwise the ReplicaSet is the owner:

```promql
group by (<C>, namespace, replicaset, owner_name) (last_over_time(kube_replicaset_owner{<K>,namespace="<NS>",replicaset="<REPLICASET>",owner_kind="Deployment"}[<W>]))
```

`Job` → ask for its CronJob. The label is `job_name`; `job` is the scrape job:

```promql
group by (<C>, namespace, job_name, owner_name) (last_over_time(kube_job_owner{<K>,namespace="<NS>",job_name="<JOB>",owner_kind="CronJob"}[<W>]))
```

## Workload to pods

StatefulSet, DaemonSet, Job: match `owner_kind` and `owner_name` on `kube_pod_owner`. Deployment, one row per pod; drop `owner_name="<DEPLOYMENT>"` for the whole namespace:

```promql
group by (<C>, namespace, pod, deployment) (label_replace(group by (<C>, namespace, pod, owner_name) (last_over_time(kube_pod_owner{<K>,namespace="<NS>",owner_kind="ReplicaSet",owner_is_controller="true"}[<W>])), "replicaset", "$1", "owner_name", "(.+)") * on (<C>, namespace, replicaset) group_left (deployment) label_replace(group by (<C>, namespace, replicaset, owner_name) (last_over_time(kube_replicaset_owner{<K>,namespace="<NS>",owner_kind="Deployment",owner_name="<DEPLOYMENT>"}[<W>])), "deployment", "$1", "owner_name", "(.+)"))
```

A long window includes pods that a rollout replaced. For the pods at END use `5m`.

## Node

Pods on a node, with the last time each was seen there:

```promql
max by (<C>, namespace, pod, uid) (tlast_over_time(kube_pod_info{<K>,node="<NODE>"}[<W>]))
```

Ready state. The answer is the `status` **label** of the row with value 1: `true` Ready, `false` NotReady, `unknown` kubelet lost contact. Two rows for one node: repeat with `5m`. No row: no data.

```promql
max by (<C>, node, status) (last_over_time(kube_node_status_condition{<K>,condition="Ready"}[<W>])) == 1
```

Nodes that were not Ready at any time in the window, recovered or not:

```promql
min by (<C>, node) (min_over_time(kube_node_status_condition{<K>,condition="Ready",status=~"(?i)true"}[<W>])) == 0
```

Node IPs (match `address="<IP>"` for the reverse):

```promql
group by (<C>, node, type, address) (last_over_time(kube_node_status_addresses{<K>,node="<NODE>",type=~"ExternalIP|InternalIP"}[<W>]))
```

## Claims

Claims of a pod. For the pods of a claim, match `persistentvolumeclaim="<PVC>"` instead of `pod`:

```promql
group by (<C>, namespace, pod, persistentvolumeclaim) (last_over_time(kube_pod_spec_volumes_persistentvolumeclaims_info{<K>,namespace="<NS>",pod="<POD>"}[<W>]))
```

StorageClass and bound PersistentVolume. `volumename` is the PV and the start of the NetApp join; it is empty while the claim is unbound. (`volume` on the previous series is the volume's name in the pod spec, something else.)

```promql
group by (<C>, namespace, persistentvolumeclaim, storageclass, volumename) (last_over_time(kube_persistentvolumeclaim_info{<K>,namespace="<NS>",persistentvolumeclaim=~"<PVC>"}[<W>]))
```

Fullest claims, ratio 0 to 1. Each side alone gives bytes. A claim mounted on several nodes has one series per node, hence `min`. Use `5m` for the state at END: over a longer window a claim that moved to another node still has its old, often smaller, value. No row means the kubelet reports nothing for it (not mounted, or a driver without statistics), not 0:

```promql
topk(20, min by (<C>, namespace, persistentvolumeclaim) (last_over_time(kubelet_volume_stats_used_bytes{<K>}[<W>])) / min by (<C>, namespace, persistentvolumeclaim) (last_over_time(kubelet_volume_stats_capacity_bytes{<K>}[<W>])))
```

## Images

Always narrow by namespace: this is one of the largest families. The value is when the image was last seen; the greatest per container is the latest.

```promql
max by (<C>, namespace, pod, container, image) (tlast_over_time(kube_pod_container_info{<K>,namespace="<NS>",pod="<POD>",image!=""}[<W>]))
```

## ArgoCD Application

An Application is recorded on the **controller**, not on the pod. An estate uses one of two sources. Find out which, once:

```promql
count by (__name__) (last_over_time({__name__=~"kube_(deployment|statefulset|daemonset|replicaset|job|cronjob|service|persistentvolumeclaim)_labels",<K>,label_app_kubernetes_io_instance!=""}[<W>]))
```

```promql
count by (__name__) (last_over_time({__name__=~"kube_(deployment|statefulset|daemonset|replicaset|job|cronjob|service|persistentvolumeclaim)_annotations",<K>,annotation_argocd_argoproj_io_tracking_id!=""}[<W>]))
```

| Source | Series | Label | Application is |
|---|---|---|---|
| label (kube-state-graph's default) | `kube_<kind>_labels` | `label_app_kubernetes_io_instance` | the whole value |
| annotation | `kube_<kind>_annotations` | `annotation_argocd_argoproj_io_tracking_id` | the part before the first `:` (`checkout:apps/Deployment:shop/web` → `checkout`) |

Use one source for the whole answer and say which. Helm charts set the instance label to the release name, so mixing them gives wrong Applications. If both have data, ask, or use the label and say so.

Pod → Application: resolve the [owner](#owner), Deployment instead of ReplicaSet, then read that kind's series only:

```promql
group by (<C>, namespace, deployment, label_app_kubernetes_io_instance) (last_over_time(kube_deployment_labels{<K>,namespace="<NS>",deployment="<DEPLOYMENT>",label_app_kubernetes_io_instance!=""}[<W>]))
```

The name label per kind: `deployment`, `statefulset`, `daemonset`, `replicaset`, `job_name`, `cronjob`, `service`, `persistentvolumeclaim`. A Job without a value takes its CronJob's. No other fallback: a value on a ReplicaSet that a Deployment owns is a copy of the pod template and does not count. Empty means no Application, or that this kind is missing from the source check above; then it is unknown.

A claim: its own value first. Without one, the Applications of the pods that mount it; if they differ, report all of them.

Application → its objects. Then get the pods from the controllers:

```promql
group by (__name__, <C>, namespace, deployment, statefulset, daemonset, replicaset, job_name, cronjob, service, persistentvolumeclaim) (last_over_time({__name__=~"kube_(deployment|statefulset|daemonset|replicaset|job|cronjob|service|persistentvolumeclaim)_labels",<K>,label_app_kubernetes_io_instance="<APP>"}[<W>]))
```

With the annotation source, use the `_annotations` series and `annotation_argocd_argoproj_io_tracking_id=~"<APP>(:.*)?"`. An Application can span namespaces.

## Alerts and status

The value is when the alert was last seen firing. It can have been resolved since: compare with END. Leave `cluster` out and read it on the rows.

```promql
max by (alertname, severity, <C>, namespace, pod, persistentvolumeclaim, node, aggr) (tlast_over_time(ALERTS{alertstate="firing",namespace=~"<NS>|"}[<W>]))
```

One alert belongs to one object, the first label present of: `pod`, `persistentvolumeclaim`, `aggr`, `node`. An alert that names a pod and a node is about the pod, unless that pod is an exporter (node-exporter, kube-state-metrics): then it is about the node. For a question about a node, also match `node="<NODE>"` without `namespace`. Without a `cluster` label, attribute it only if a single object has that name.

kube-state-graph's status, worst first: **critical** = an alert with severity `critical`, a NotReady node, or a NetApp aggregate or controller whose `*_new_status` is not 1; **warning** = any other severity except `info` and `none`, or a node in `unknown`; **normal** = neither, which means no negative signal, not health.

## Not covered

kube-state-graph does not read pod phase, restarts, waiting reasons, requests, limits or node conditions other than Ready. kube-state-metrics normally exports them (`kube_pod_status_phase`, `kube_pod_container_status_restarts_total`, `kube_pod_container_status_waiting_reason`, `kube_pod_container_resource_requests`). When the question needs them, check that they exist and query them with the rules in `SKILL.md`. Events and logs are not metrics.
