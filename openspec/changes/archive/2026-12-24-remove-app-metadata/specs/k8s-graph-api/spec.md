# Spec Delta

## MODIFIED Requirements

### Requirement: Kubernetes attributes and grouping match the storage graph

Each drawn pod, node and claim SHALL carry the `data` attributes it carries in `GET /v1/storage-graph` for the same root, and the body SHALL include the same compound groups for them. `data.containers`, `data.qos` and the PVC labels `aggr` and `svm` SHALL be absent.

#### Scenario: Pod Application from its controller

- **WHEN** a drawn pod's Deployment carries an ArgoCD tracking-id `shop:apps/Deployment:shop/orders`
- **THEN** the pod carries `data.owner` `{kind: "Deployment", name: "orders"}` and `data.application` `"shop"`, and its `data.parent` is the `controller` group under the `shop` `application` group under its `namespace` group

#### Scenario: Job pod resolves through its CronJob

- **WHEN** a drawn pod's Job carries no tracking-id and the Job's controlling CronJob does
- **THEN** the pod's `data.application` is the CronJob's Application and its `data.owner` names the Job

#### Scenario: Claim inherits from every mounter, drawn or not

- **WHEN** a drawn claim carries no tracking-id, its drawn mounter resolves Application `shop`, and an undrawn mounter on another node resolves `billing`
- **THEN** the claim carries `data.application` `"billing"` — the lexically-smallest over all its mounters — exactly as `/v1/graph` and `/v1/storage-graph` resolve it

#### Scenario: Application-metadata metric configured

- **WHEN** a drawn pod in namespace `shop` resolves Application `shop`
- **THEN** the `shop` `namespace` group and the `shop` `application` group carry `data.labels` `{}` and no ownership or deployment field

#### Scenario: Node and claim attributes

- **WHEN** a drawn node reports `Ready` and a drawn claim has kubelet usage and a StorageClass
- **THEN** the node carries `data.ready_status` `"Ready"` and `data.ipaddress`, and the claim carries `data.usage` and `data.storageclass`

#### Scenario: Status and alerts

- **WHEN** a firing alert matches a drawn pod
- **THEN** the pod carries `data.alerts` and a `data.status` folded as on `/v1/storage-graph`, and every drawn pod, node and claim carries `data.status`

### Requirement: Reads follow their real dependencies

Each read SHALL be issued once the reads its restriction depends on have returned. On a `node` root, incarnation completion, the claim-binding read and the `kube_pod_owner` read SHALL be issued together on the seed's `(namespace, pod)` pairs. On a `pod` root, `kube_pod_info` and `kube_pod_owner` of the roots SHALL be issued with the seed. Mounter completion adds no claim, so only the co-mounters' own reads SHALL wait for it.

#### Scenario: Node root with no co-mounter completes in three rounds

- **WHEN** a client roots at `node=worker-1`, every claim its pods mount is mounted by no pod elsewhere, and its pods are owned through ReplicaSets by Deployments
- **THEN** the build issues three sequential rounds of upstream reads: the seed; incarnation completion, the claim-binding read and `kube_pod_owner`; then the claim families, mounter completion, the node families and both controller stages together

#### Scenario: Pod root with no co-mounter completes in two rounds

- **WHEN** a client roots at `pod=shop/orders-0`, which mounts `shop/data` and no other pod mounts `shop/data`
- **THEN** the build issues two sequential rounds: the claim-binding seed with the root's `kube_pod_info` and `kube_pod_owner`; then the claim families, mounter completion, the node families and both controller stages together

#### Scenario: A rescheduled pod still follows its newest incarnation

- **WHEN** a client roots at `node=worker-1` and `shop/db-0` ran on `worker-1` early in the window and was recreated on `worker-2` before its end
- **THEN** the binding and owner rows of `shop/db-0` read beside incarnation completion are discarded, its claims are not tracked, and the body is byte-identical to the body an unrestricted read produces

#### Scenario: A root set the cap accepts is never rejected later

- **WHEN** a `pod` root set fits the root-set cap
- **THEN** the roots' `kube_pod_info` and `kube_pod_owner` reads are chunked exactly as the seed is, and the request is never rejected after a query was issued

### Requirement: Fails closed on any upstream error except ALERTS

A `/v1/k8s-graph` build SHALL fail when any upstream query it issues returns an error — any chunk, wave or backend, kubelet and controller-annotation families included — with 502 and the message `upstream query failed: <family>`. An `ALERTS` error SHALL degrade to an alert-less body. A cancelled caller or an expired build deadline SHALL NOT be degraded, whichever query is in flight: the request returns 499 or 504. An empty vector SHALL NOT fail the build.

#### Scenario: Kubelet store error

- **WHEN** the `kubelet_volume_stats_used_bytes` query returns an upstream error
- **THEN** the request returns 502 with message `upstream query failed: kubelet_volume_stats_used_bytes`

#### Scenario: Annotation family error

- **WHEN** a `kube_replicaset_annotations` chunk returns an upstream error
- **THEN** the request returns 502 naming that family

#### Scenario: ALERTS error

- **WHEN** only the `ALERTS` query returns an upstream error
- **THEN** the request returns 200 and no node carries `data.alerts`

#### Scenario: Cancellation and deadline on the ALERTS read are not degraded

- **WHEN** the caller disconnects, or the build deadline expires, while the `ALERTS` query is in flight
- **THEN** the request returns 499 or 504 (`reason: "timeout"`) respectively, as for any other query, not a degraded 200

#### Scenario: Application-metadata error degrades

- **WHEN** every query except `ALERTS` succeeds
- **THEN** the request returns 200, and `ALERTS` is the only query whose upstream error leaves the status at 200

## REMOVED Requirements

### Requirement: Application-metadata error degrades as a whole

**Reason**: The application-metadata read no longer exists, so there is no error to degrade.

**Migration**: None. `ALERTS` is the only query of this endpoint that degrades; a cancelled caller and an expired deadline still return 499 and 504.
