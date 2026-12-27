# Spec Delta

## MODIFIED Requirements

### Requirement: Resolution matches the graph build through the controller chain

The lookup SHALL return the same Application the graph build attaches to the pod node for the same upstream data and the same Application source. The lookup SHALL resolve only through the pod's controller chain.

#### Scenario: Controller chain decides

- **WHEN** pod `web-abc` is owned by a ReplicaSet whose Deployment carries tracking-id `shop-app:apps/Deployment:shop/web`
- **THEN** the lookup returns `shop-app`

#### Scenario: Ownerless pod resolves no Application

- **WHEN** pod `static-1` has no controller owner, so the pod-owner query returns no rows
- **THEN** the lookup returns an empty Application and no error
- **AND** it issues no query after the pod-owner query

#### Scenario: Nothing resolves

- **WHEN** a pod has either no controller owner, an owner kind with no annotation family, or a controller with no usable label or tracking-id
- **THEN** the lookup returns an empty Application and no error

### Requirement: Controller-annotation chain resolution

The lookup SHALL read the pod's controller owner, follow it to the controller that carries the Application, and return that controller's label value. When the controller's kind has no label family, the label gives nothing, or the source is `annotation`, it SHALL return the segment of the controller's tracking-id before the first `:`.

#### Scenario: Controller owner pick

- **WHEN** the lookup reads the pod's controller owner
- **THEN** it reads `kube_pod_owner` rows with `owner_is_controller="true"`, keeping the lexically-smallest `(owner_kind, owner_name)`

#### Scenario: ReplicaSet owner replaced by its Deployment

- **WHEN** the controller owner is a `ReplicaSet` and `kube_replicaset_owner` names a Deployment for it
- **THEN** the Deployment replaces the `ReplicaSet` as the controller

#### Scenario: Tracking-id read

- **WHEN** the lookup needs the controller's tracking-id
- **THEN** it reads `annotation_argocd_argoproj_io_tracking_id` from the annotation family for the controller's kind, skipping values whose Application would be empty and keeping the lexically-smallest remaining raw value

#### Scenario: Job falls back to its CronJob

- **WHEN** the controller owner is a `Job` with no usable tracking-id
- **THEN** the lookup reads the owning CronJob from `kube_job_owner` rows with `owner_kind="CronJob"` and `owner_is_controller="true"` and resolves the CronJob, label first

#### Scenario: Deployment-managed pod

- **WHEN** pod `web-abc` is owned by ReplicaSet `web-7d9`, which is owned by Deployment `web` carrying tracking-id `shop-app:apps/Deployment:shop/web`
- **THEN** the lookup returns `shop-app`

#### Scenario: CronJob-managed pod

- **WHEN** a pod is owned by Job `cron-job`, which carries no tracking-id and is controlled by CronJob `nightly` carrying tracking-id `batch-app:batch/CronJob:shop/nightly`
- **THEN** the lookup returns `batch-app`

#### Scenario: Job annotation wins over its CronJob

- **WHEN** a pod's Job carries its own tracking-id `job-app` and its CronJob carries a different one
- **THEN** the lookup returns `job-app` and issues no `kube_job_owner` query

#### Scenario: Malformed tracking-id does not win

- **WHEN** a StatefulSet carries tracking-ids `:apps/StatefulSet:shop/db` and `db-app:apps/StatefulSet:shop/db`
- **THEN** the lookup returns `db-app`

#### Scenario: Owner kind without an annotation family

- **WHEN** a pod's controller owner is a `ReplicationController`
- **THEN** the lookup returns an empty Application, no error, and issues no annotation query

#### Scenario: Label read

- **WHEN** Deployment `shop/web` carries label value `web-prod`
- **THEN** the lookup returns `web-prod` and issues no annotation query

#### Scenario: Failed label read

- **WHEN** the label query fails upstream
- **THEN** the lookup fails, and does not return the annotation's Application
