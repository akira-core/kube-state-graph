# Spec Delta

## MODIFIED Requirements

### Requirement: Optional reads degrade

A failed upstream read of pressure, capacity or controller data SHALL NOT fail the request. What depends on it SHALL be omitted. Its name SHALL appear in the sorted `failed_inputs`, absent when nothing failed. The names SHALL be `application_labels`, `capacity`, `container_pressure`, `container_under_pressure`, `controllers`, `cpu_under_pressure`, `io_under_pressure`, `memory_under_pressure`, `node_pressure` and `pod_pressure`.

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

### Requirement: Pod controller behind a node detail's Application

The direct controller of a listed pod SHALL come from the `created_by_kind` and `created_by_name` labels of its `kube_pod_info` series on the node. A ReplicaSet SHALL be replaced by the Deployment that owns it; among several controllers, the smallest `(kind, name)` after that replacement SHALL win. Controllers SHALL be read over the span the pod list covers.

#### Scenario: Deployment-managed pod

- **WHEN** pod `shop/web-7d9-x` was created by ReplicaSet `web-7d9`, which Deployment `web` owns
- **THEN** its `application` is that of Deployment `web`

#### Scenario: CronJob-managed pod

- **WHEN** a pod was created by Job `nightly-29`, which has no Application of its own in the selected source and which CronJob `nightly` controls
- **THEN** its `application` is that of CronJob `nightly`

#### Scenario: Pod without a controller

- **WHEN** both `created_by` labels are empty or `<none>`, or the store drops them, or the pod is known only from usage series
- **THEN** the pod is listed without `application`

### Requirement: Controller reads of a node detail degrade

Under the label source a failed label family SHALL be named `application_labels` in `failed_inputs`, and only the pods whose Application depends on it SHALL have none. A failed `kube_job_labels` read SHALL also withhold the CronJob's Application from the pods of Jobs. When any other controller read fails, an annotation family under the annotation source included, no pod SHALL carry `application` and `failed_inputs` SHALL name `controllers`. Neither SHALL change any figure or fail the request.

#### Scenario: Label read fails

- **WHEN** only the `kube_deployment_labels` query fails and Deployment `shop/web` carries tracking-id `storefront:apps/Deployment:shop/web`
- **THEN** its pods carry no `application`, no annotation query is issued, and `failed_inputs` is `["application_labels"]`

#### Scenario: One label family fails

- **WHEN** only the `kube_cronjob_labels` query fails and Deployment `shop/web` carries label value `web-prod`
- **THEN** its pods carry `application` `web-prod` and `failed_inputs` is `["application_labels"]`

#### Scenario: Job label read fails

- **WHEN** only the `kube_job_labels` query fails, and a pod's Job is controlled by CronJob `nightly`, which carries label value `reports`
- **THEN** the pod carries no `application`, never `reports`, and `failed_inputs` is `["application_labels"]`

#### Scenario: Annotation read fails

- **WHEN** under the annotation source only the `kube_cronjob_annotations` query fails and Deployment `shop/web` carries tracking-id `storefront:apps/Deployment:shop/web`
- **THEN** the server returns 200 with every figure, no pod carries `application`, and `failed_inputs` is `["controllers"]`

#### Scenario: Owner read fails

- **WHEN** only the `kube_replicaset_owner` query fails
- **THEN** the server returns 200 with every figure, no pod carries `application`, and `failed_inputs` is `["controllers"]`

## REMOVED Requirements

### Requirement: Pod Application in a node detail

**Reason**: Its scenario "Label before annotation" is no longer true: one source is read, with no fallback.

**Migration**: See "Application of a node detail's pods". A store that carries only the annotation needs the annotation source.

## ADDED Requirements

### Requirement: Application of a node detail's pods

Each listed pod that resolves an ArgoCD Application SHALL carry it as `application`, from the selected source, by the rules of the `cluster-topology-source` capability. A pod that resolves none SHALL carry no `application`. The body SHALL NOT report the controller.

#### Scenario: Only the selected source is read

- **WHEN** the pod's Deployment carries label value `web-prod` and tracking-id `storefront:apps/Deployment:shop/web`
- **THEN** its `application` is `web-prod` under the label source and `storefront` under the annotation source, and the pod carries no `owner`

#### Scenario: Nothing in the selected source

- **WHEN** under the label source the pod's Deployment carries a tracking-id and no instance label
- **THEN** the pod carries no `application`, and `failed_inputs` names neither `application_labels` nor `controllers`

#### Scenario: Same Application as the graph

- **WHEN** a pod ran only on this node, its `kube_pod_info` names its controller, the owners, labels and tracking-ids of its controllers did not change during the window or the one lookback before it, and `/v1/k8s-graph` is asked for it over the same window
- **THEN** both report the same `application`
