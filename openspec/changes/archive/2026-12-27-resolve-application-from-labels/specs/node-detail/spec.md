# Spec Delta

## ADDED Requirements

### Requirement: Pod Application in a node detail

Each listed pod that resolves an ArgoCD Application SHALL carry it as `application`, by the rules and the configured source of the `cluster-topology-source` capability. A pod that resolves none SHALL carry no `application`. The body SHALL NOT report the controller.

#### Scenario: Label before annotation

- **WHEN** the pod's Deployment carries label value `web-prod` and tracking-id `storefront:apps/Deployment:shop/web`
- **THEN** its `application` is `web-prod` and the pod carries no `owner`

#### Scenario: Same Application as the graph

- **WHEN** a pod ran only on this node, its `kube_pod_info` names its controller, the owners, labels and tracking-ids of its controllers did not change during the window or the one lookback before it, and `/v1/k8s-graph` is asked for it over the same window
- **THEN** both report the same `application`

### Requirement: Pod controller behind a node detail's Application

The direct controller of a listed pod SHALL come from the `created_by_kind` and `created_by_name` labels of its `kube_pod_info` series on the node. A ReplicaSet SHALL be replaced by the Deployment that owns it; among several controllers, the smallest `(kind, name)` after that replacement SHALL win. Controllers SHALL be read over the span the pod list covers.

#### Scenario: Deployment-managed pod

- **WHEN** pod `shop/web-7d9-x` was created by ReplicaSet `web-7d9`, which Deployment `web` owns
- **THEN** its `application` is that of Deployment `web`

#### Scenario: CronJob-managed pod

- **WHEN** a pod was created by Job `nightly-29`, which has no tracking-id and which CronJob `nightly` controls
- **THEN** its `application` is that of CronJob `nightly`

#### Scenario: Pod without a controller

- **WHEN** both `created_by` labels are empty or `<none>`, or the store drops them, or the pod is known only from usage series
- **THEN** the pod is listed without `application`

### Requirement: Controller reads of a node detail degrade

A failed controller-label read SHALL leave the annotation to answer for that controller kind only and SHALL be named `application_labels` in `failed_inputs`. When any other controller read fails, no pod SHALL carry `application` and `failed_inputs` SHALL name `controllers`. Neither SHALL change any figure or fail the request.

#### Scenario: Label read fails

- **WHEN** only the `kube_deployment_labels` query fails and the Deployment carries tracking-id `storefront:apps/Deployment:shop/web`
- **THEN** its pods carry `application` `storefront` and `failed_inputs` is `["application_labels"]`

#### Scenario: One label family fails

- **WHEN** only the `kube_cronjob_labels` query fails and Deployment `shop/web` carries label value `web-prod`
- **THEN** its pods carry `application` `web-prod` and `failed_inputs` is `["application_labels"]`

#### Scenario: Owner read fails

- **WHEN** only the `kube_replicaset_owner` query fails
- **THEN** the server returns 200 with every figure, no pod carries `application`, and `failed_inputs` is `["controllers"]`

## MODIFIED Requirements

### Requirement: Optional reads degrade

A failed upstream read of pressure, capacity or controller data SHALL NOT fail the request. What depends on it SHALL be omitted, unless an annotation answers for a failed label read. Its name SHALL appear in the sorted `failed_inputs`, absent when nothing failed. The names SHALL be `application_labels`, `capacity`, `container_pressure`, `container_under_pressure`, `controllers`, `cpu_under_pressure`, `io_under_pressure`, `memory_under_pressure`, `node_pressure` and `pod_pressure`.

#### Scenario: Capacity read fails

- **WHEN** only the capacity query fails upstream
- **THEN** the server returns 200 with `failed_inputs: ["capacity"]`, no `capacity` or `utilization_under_pressure`, and every other figure

#### Scenario: Container pressure read fails

- **WHEN** only the container pressure query fails upstream
- **THEN** `container_psi_status` is `failed`, no pod carries `containers`, every pod and node figure is present, and `failed_inputs` is `["container_pressure"]`

#### Scenario: Missing is not failed

- **WHEN** the capacity query succeeds and matches nothing
- **THEN** `failed_inputs` does not name it

#### Scenario: Node pressure read fails

- **WHEN** the node pressure query fails upstream
- **THEN** the node status is `failed` and `failed_inputs` names `node_pressure`

### Requirement: Node detail body

The body SHALL carry `apiVersion`, `node`, `pod_psi_status`, `container_psi_status`, `waiting_threshold` and `pods`, plus `failed_inputs` when a read failed. `node` SHALL carry the composed cluster identity, the node name, its `psi_status` and one object each for `cpu`, `memory` and `io`; each pod SHALL carry its namespace, name, UIDs, host-network flag, `application` when known, the same three objects and its `containers`.

#### Scenario: Cluster identity

- **WHEN** a request names cluster `c1`, `az` `zone-a` and `env` `prod`
- **THEN** `node.cluster` is `zone-a-prod-c1`, the identity the graph routes use

#### Scenario: Not the graph shape

- **WHEN** a node detail is returned
- **THEN** the body carries no `clusters` and no `elements`

### Requirement: Node detail load is bounded and shared

One node detail SHALL issue at most 12 logical upstream queries for its figures and pod list, whatever the number of pods or containers or the window length. For Applications it SHALL add at most two rounds of controller reads by name, at most 100 names per query, and none when kube-state-metrics places more than 1000 pods on the node. Every query SHALL be eligible for the query-result cache and for coalescing.

#### Scenario: Many viewers of one node

- **WHEN** 20 clients ask for the same node and equal windows within one end-alignment step and one cache lifetime
- **THEN** each query reaches a store once

#### Scenario: Large node

- **WHEN** the node ran 300 pods owned by 300 ReplicaSets
- **THEN** the figures and the pod list take no more queries than for a node with one pod, and the controller reads stay within two rounds, no query naming more than 100 controllers
