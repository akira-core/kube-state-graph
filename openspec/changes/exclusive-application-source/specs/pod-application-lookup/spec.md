# Spec Delta

## RENAMED Requirements

- FROM: `### Requirement: Controller-annotation chain resolution`
- TO: `### Requirement: Controller chain resolution`

## MODIFIED Requirements

### Requirement: Resolution matches the graph build through the controller chain

The lookup SHALL return the same Application the graph build attaches to the pod node for the same upstream data and the same selected source. The lookup SHALL resolve only through the pod's controller chain.

#### Scenario: Controller chain decides

- **WHEN** pod `web-abc` is owned by a ReplicaSet whose Deployment carries instance label `shop-app`
- **THEN** the lookup returns `shop-app`

#### Scenario: Ownerless pod resolves no Application

- **WHEN** pod `static-1` has no controller owner, so the pod-owner query returns no rows
- **THEN** the lookup returns an empty Application and no error
- **AND** it issues no query after the pod-owner query

#### Scenario: Nothing resolves

- **WHEN** a pod has either no controller owner, an owner kind with no family, or a controller chain that gives nothing in the selected source
- **THEN** the lookup returns an empty Application and no error

### Requirement: Controller chain resolution

The lookup SHALL read the pod's controller owner, follow it to the controller that carries the Application, and return what the selected source gives for that controller: its instance label value under the label source, the segment of its tracking-id before the first `:` under the annotation source. It SHALL NOT read the other source.

#### Scenario: Controller owner pick

- **WHEN** the lookup reads the pod's controller owner
- **THEN** it reads `kube_pod_owner` rows with `owner_is_controller="true"`, keeping the lexically-smallest `(owner_kind, owner_name)`

#### Scenario: ReplicaSet owner replaced by its Deployment

- **WHEN** the controller owner is a `ReplicaSet` and `kube_replicaset_owner` names a Deployment for it
- **THEN** the Deployment replaces the `ReplicaSet` as the controller

#### Scenario: Instance label read

- **WHEN** the lookup needs the controller's Application under the label source
- **THEN** it reads `label_app_kubernetes_io_instance` from the label family for the controller's kind, skipping empty values and keeping the lexically-smallest remaining value

#### Scenario: Tracking-id read

- **WHEN** the lookup needs the controller's Application under the annotation source
- **THEN** it reads `annotation_argocd_argoproj_io_tracking_id` from the annotation family for the controller's kind, skipping values whose Application would be empty and keeping the lexically-smallest remaining raw value

#### Scenario: Job falls back to its CronJob

- **WHEN** the controller owner is a `Job` with no Application of its own in the selected source
- **THEN** the lookup reads the owning CronJob from `kube_job_owner` rows with `owner_kind="CronJob"` and `owner_is_controller="true"` and resolves the CronJob from the same source

#### Scenario: Deployment-managed pod

- **WHEN** pod `web-abc` is owned by ReplicaSet `web-7d9`, which is owned by Deployment `web` carrying instance label `shop-app`
- **THEN** the lookup returns `shop-app`

#### Scenario: CronJob-managed pod

- **WHEN** a pod is owned by Job `cron-job`, which carries no instance label and is controlled by CronJob `nightly` carrying instance label `batch-app`
- **THEN** the lookup returns `batch-app`

#### Scenario: Job label wins over its CronJob

- **WHEN** a pod's Job carries its own instance label `job-app` and its CronJob carries a different one
- **THEN** the lookup returns `job-app` and issues no `kube_job_owner` query

#### Scenario: Job annotation wins over its CronJob

- **WHEN** under the annotation source a pod's Job carries its own tracking-id `job-app` and its CronJob carries a different one
- **THEN** the lookup returns `job-app` and issues no `kube_job_owner` query

#### Scenario: Malformed tracking-id does not win

- **WHEN** under the annotation source a StatefulSet carries tracking-ids `:apps/StatefulSet:shop/db` and `db-app:apps/StatefulSet:shop/db`
- **THEN** the lookup returns `db-app`

#### Scenario: Owner kind without an annotation family

- **WHEN** a pod's controller owner is a `ReplicationController`
- **THEN** the lookup returns an empty Application, no error, and issues no label or annotation query

#### Scenario: Label read

- **WHEN** Deployment `shop/web` carries label value `web-prod`
- **THEN** the lookup returns `web-prod` and issues no annotation query

#### Scenario: Annotation read

- **WHEN** under the annotation source Deployment `shop/web` carries tracking-id `storefront:apps/Deployment:shop/web` and label value `web-prod`
- **THEN** the lookup returns `storefront` and issues no label query

#### Scenario: Nothing falls back to the annotation

- **WHEN** under the label source Deployment `shop/web` carries tracking-id `storefront:apps/Deployment:shop/web` and no instance label
- **THEN** the lookup returns an empty Application and no error, and issues no annotation query

#### Scenario: Failed label read

- **WHEN** the label query fails upstream
- **THEN** the lookup fails and issues no annotation query

### Requirement: Upstream errors fail the lookup

An error of any query the lookup issues SHALL fail the call with an error naming the query's metric. The lookup SHALL NOT degrade a failed leg to an absent value.

#### Scenario: Job label read fails

- **WHEN** the `kube_job_labels` query errors while resolving a Job-owned pod
- **THEN** the call returns an error naming `kube_job_labels` and no Application

#### Scenario: Job annotation read fails

- **WHEN** under the annotation source the `kube_job_annotations` query errors while resolving a Job-owned pod
- **THEN** the call returns an error naming `kube_job_annotations` and no Application
