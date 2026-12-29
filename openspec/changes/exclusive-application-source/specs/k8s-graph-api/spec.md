## MODIFIED Requirements

### Requirement: Kubernetes attributes and grouping match the storage graph

Each drawn pod, node and claim SHALL carry the `data` attributes it carries in `GET /v1/storage-graph` for the same root, and the body SHALL include the same compound groups for them. `data.containers`, `data.qos` and the PVC labels `aggr` and `svm` SHALL be absent. A `data.application` SHALL come from the selected source alone, as "The selected source alone decides a controller's Application" and "Service and PVC ArgoCD Application resolution" of the `cluster-topology-source` capability state.

#### Scenario: Pod Application from its controller

- **WHEN** a drawn pod's Deployment carries the instance label `shop`, or under the annotation source the tracking-id `shop:apps/Deployment:shop/orders`
- **THEN** the pod carries `data.owner` `{kind: "Deployment", name: "orders"}` and `data.application` `"shop"`, and its `data.parent` is the `controller` group under the `shop` `application` group under its `namespace` group

#### Scenario: The other source is neither read nor used

- **WHEN** under the label source a drawn pod's Deployment carries a tracking-id and no instance label
- **THEN** the build issues no `kube_*_annotations` query and the pod carries no `data.application`
- **AND** under the annotation source the build issues no `kube_*_labels` query for an Application

#### Scenario: Job pod resolves through its CronJob

- **WHEN** a drawn pod's Job carries no Application in the selected source and the Job's controlling CronJob does
- **THEN** the pod's `data.application` is the CronJob's Application and its `data.owner` names the Job

#### Scenario: Claim inherits from every mounter, drawn or not

- **WHEN** a drawn claim carries no Application of its own in the selected source, its drawn mounter resolves Application `shop`, and an undrawn mounter on another node resolves `billing`
- **THEN** the claim carries `data.application` `"billing"` — the lexically-smallest over all its mounters — exactly as `/v1/graph` and `/v1/storage-graph` resolve it

#### Scenario: Node and claim attributes

- **WHEN** a drawn node reports `Ready` and a drawn claim has kubelet usage and a StorageClass
- **THEN** the node carries `data.ready_status` `"Ready"` and `data.ipaddress`, and the claim carries `data.usage` and `data.storageclass`

#### Scenario: Status and alerts

- **WHEN** a firing alert matches a drawn pod
- **THEN** the pod carries `data.alerts` and a `data.status` folded as on `/v1/storage-graph`, and every drawn pod, node and claim carries `data.status`

### Requirement: Known pods and claims are read across namespaces in one restriction

A read of known pods or claims SHALL be issued one query per chunk, carrying the chunk's namespaces as one alternation and its pod or claim names as another, chunked under the shared byte budget and so that neither alternation holds more than 100 values, instead of one query per namespace. A row whose `(namespace, name)` pair the read did not request SHALL be discarded before any later read's restriction is computed from it.

#### Scenario: Several namespaces in one query

- **WHEN** a client roots at `node=worker-1` and the seed returns `shop/orders-0`, `shop/web-0` and `platform/redis-0`
- **THEN** incarnation completion is issued as one query restricted to `namespace=~"platform|shop"` and `pod=~"orders-0|redis-0|web-0"` beside the request matchers, not one query per namespace

#### Scenario: A cross pair is discarded

- **WHEN** that query also returns `platform/web-0`, which runs on `worker-2`
- **THEN** the `platform/web-0` row is discarded, no claim, node or controller is read for it, and the body is byte-identical to the body an unrestricted read produces

#### Scenario: Claims are grouped the same way

- **WHEN** the build tracks `shop/data` and `platform/queue`
- **THEN** the claim-info, claim Application (`kube_persistentvolumeclaim_labels`, or `kube_persistentvolumeclaim_annotations` under the annotation source), kubelet and mounter-completion reads are each one query restricted to `namespace=~"platform|shop"` and `persistentvolumeclaim=~"data|queue"`, and a returned `shop/queue` or `platform/data` row is discarded

#### Scenario: A large pair set is chunked

- **WHEN** the requested pairs exceed the byte budget
- **THEN** they are split into several queries, each carrying only its own pairs' namespaces and names, the results merge in chunk order, and a single pair larger than the budget is still issued

#### Scenario: A node with more than 100 pods keeps every alternation at 100 values or fewer

- **WHEN** a client roots at `node=worker-1`, the seed returns 150 pods whose names together fit the byte budget, and they span 3 namespaces
- **THEN** incarnation completion, the claim-binding read and the `kube_pod_owner` read are each issued as 2 queries, each carrying at most 100 distinct pod names and its own pairs' namespaces, issued in the same round and merged in chunk order
- **AND** the body is byte-identical to the body the same build produces with the pods in one query

#### Scenario: The bound counts each alternation separately

- **WHEN** the pairs a later read requests — pods a seed or a mounter read returned, or tracked claims — hold 100 or fewer distinct names but more than 100 distinct namespaces
- **THEN** the pairs are still split so that no query's namespace alternation holds more than 100 values

#### Scenario: A pod root's first read follows the seed's split

- **WHEN** a client roots at `pod=` values
- **THEN** the roots' own reads follow the seed's split: the roots' pairs are split by `(namespace, name)`, no chunk's pod-name or namespace alternation holds more than 100 values, and the `kube_pod_info` / `kube_pod_owner` reads use the same pair chunks
- **AND** the root set is bounded before any query: by the seed's chunk count against the `/v1/storage-graph` root cap, and by 1600 distinct `(namespace, name)` pairs; a set past either is 400 `invalid_scope` and issues no upstream query

#### Scenario: Many namespaces under one pod name

- **WHEN** a client sends `pod=` roots that share one pod name across more namespaces than the cap's chunk count times 100
- **THEN** the server returns 400 with `reason: "invalid_scope"` and issues no upstream query

### Requirement: Co-mounters are read only when no earlier read loaded them

`kube_pod_info` and `kube_pod_owner` SHALL be read for a pod mounting a tracked claim only when no earlier read loaded it, and the node and controller families SHALL be read only for names no earlier read of the same family covered. When every mounter of every tracked claim is already loaded, the build SHALL issue no further pod, node or controller read for co-mounters.

#### Scenario: A shared claim adds the co-mounter's reads

- **WHEN** a client roots at `node=worker-1`, `orders-0` there mounts RWX claim `shop/shared`, and `report-0` on `worker-2` mounts it too
- **THEN** `report-0`'s `kube_pod_info` and `kube_pod_owner` are read after mounter completion, its controllers and `worker-2`'s node families after that, `shop/shared` inherits its Application over both mounters, and `report-0` and `worker-2` are not drawn

#### Scenario: A name is read once per family

- **WHEN** a co-mounter is owned by the same StatefulSet as a root-node pod
- **THEN** no second `kube_statefulset_labels` query (`kube_statefulset_annotations` under the annotation source) names that StatefulSet

### Requirement: The controller second stage is read ahead of the first

The Deployment and CronJob Application families of the selected source SHALL be issued with the first stage, restricted to the direct Deployment / CronJob owner names plus each first-stage ReplicaSet / Job name without its final `-` segment. Once the first stage returns, every name it resolves that the early read did not cover SHALL be read. A row of the early read on no loaded pod's owner chain SHALL leave the body unchanged.

#### Scenario: A Deployment is read with its ReplicaSet

- **WHEN** a loaded pod is owned by ReplicaSet `orders-7c9f8d`, which Deployment `orders` owns
- **THEN** `kube_replicaset_owner` restricted to `replicaset="orders-7c9f8d"` , and `kube_deployment_labels` (`kube_deployment_annotations` under the annotation source) restricted to `deployment="orders"`, are issued in the same round, and no further query of the Deployment family is issued

#### Scenario: A CronJob is read with its Job

- **WHEN** a loaded pod is owned by Job `nightly-29318400`, which CronJob `nightly` controls
- **THEN** `kube_job_owner` restricted to `job_name="nightly-29318400"` , and `kube_cronjob_labels` (`kube_cronjob_annotations` under the annotation source) restricted to `cronjob="nightly"`, are issued in the same round

#### Scenario: A name outside the convention is read afterwards

- **WHEN** a loaded pod is owned by Job `manual-run`, created by hand from CronJob `nightly` and carrying no Application of its own in the selected source
- **THEN** the early read names `cronjob="manual"`, `kube_cronjob_labels` (`kube_cronjob_annotations` under the annotation source) is read for `nightly` once `kube_job_owner` returns, and the pod's `data.application` is `nightly`'s Application

#### Scenario: A wrong early name leaves the body unchanged

- **WHEN** a loaded pod is owned by ReplicaSet `api-5d4f` that no Deployment owns, and a Deployment `api` carrying an Application in the selected source exists in the same namespace
- **THEN** the early read may return `api`'s row, the pod's `data.owner` stays `{kind: "ReplicaSet", name: "api-5d4f"}`, and the body is byte-identical to the body an unrestricted read produces

### Requirement: Fails closed on any upstream error except ALERTS

A `/v1/k8s-graph` build SHALL fail when any upstream query it issues returns an error — any chunk, wave or backend, kubelet, controller and claim Application families included — with 502 and the message `upstream query failed: <family>`. An `ALERTS` error SHALL degrade to an alert-less body. A cancelled caller or an expired build deadline SHALL NOT be degraded, whichever query is in flight: the request returns 499 or 504. An empty vector SHALL NOT fail the build.

#### Scenario: Kubelet store error

- **WHEN** the `kubelet_volume_stats_used_bytes` query returns an upstream error
- **THEN** the request returns 502 with message `upstream query failed: kubelet_volume_stats_used_bytes`

#### Scenario: Label family error

- **WHEN** under the label source a `kube_replicaset_labels` chunk returns an upstream error
- **THEN** the request returns 502 naming that family

#### Scenario: Annotation family error

- **WHEN** under the annotation source a `kube_replicaset_annotations` chunk returns an upstream error
- **THEN** the request returns 502 naming that family

#### Scenario: ALERTS error

- **WHEN** only the `ALERTS` query returns an upstream error
- **THEN** the request returns 200 and no node carries `data.alerts`

#### Scenario: Cancellation and deadline on the ALERTS read are not degraded

- **WHEN** the caller disconnects, or the build deadline expires, while the `ALERTS` query is in flight
- **THEN** the request returns 499 or 504 (`reason: "timeout"`) respectively, as for any other query, not a degraded 200
