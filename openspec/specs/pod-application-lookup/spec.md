# pod-application-lookup Specification

## Purpose

Resolves the ArgoCD Application of one named pod on demand through the routed
label query, applying the same rules, to the same selected Application source,
as the graph build applies to every pod, so a consumer that already knows the pod does not have to
run a whole graph build or re-implement those rules.

## Requirements

### Requirement: On-demand pod Application resolution through ksm queries only

The engine SHALL expose a Go function that resolves the ArgoCD Application of exactly one pod through the routed label query, without running a graph build. Every upstream query SHALL declare the `ksm` family and carry the request's cluster and namespace.

#### Scenario: Every query is a routed ksm query

- **WHEN** a caller resolves pod `web-abc` in zone `zone-a`, cluster `c1`, namespace `shop`
- **THEN** every label query issued declares family `ksm`, zone `zone-a`, and the equalities `cluster="c1"` and `namespace="shop"`

#### Scenario: Zone is optional

- **WHEN** a caller resolves a pod with an empty zone
- **THEN** the request is accepted and the pod-owner query is issued to every backend serving `ksm`

### Requirement: Pod lookup request fields

A lookup request SHALL carry a cluster, a namespace, a pod name, an evaluation instant and a positive lookback window, and MAY carry an availability zone, an environment and label keys. A request missing a required field SHALL fail before any upstream query is issued.

#### Scenario: Request shape

- **WHEN** a caller builds a lookup request
- **THEN** it carries a required **cluster** (the raw `cluster` label value), a required **namespace** and **pod name**, and a required **evaluation instant** and positive **lookback window**
- **AND** it may carry an optional **availability zone**, an optional **environment**, and optional **label keys** naming the zone and environment labels

#### Scenario: Missing cluster is rejected

- **WHEN** a caller resolves a pod with an empty cluster
- **THEN** the call fails with a request error and no upstream query is issued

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

### Requirement: Zone and environment are pinned, never guessed

When the request carries a zone, every query SHALL be routed to that zone's `ksm` backends and carry the zone matcher. When the request carries an environment, every query SHALL carry it as an equality on the configured environment label. A zone or environment the request omits SHALL be pinned from the rows the lookup reads, never guessed.

#### Scenario: Environment pins the controller read

- **WHEN** the request carries environment `staging`
- **THEN** every issued query carries `env="staging"` and the staging Deployment's Application is returned

### Requirement: Omitted zone and environment are pinned from the pod-owner rows only

For each of zone and environment the request omits, the pod-owner query SHALL carry no matcher for it and the lookup SHALL read that label off the pod-owner rows, an absent label reading as empty. A single combination in the rows SHALL be carried by every later query; more than one SHALL fail the call with an ambiguity error and issue no further query. No other rows SHALL pin a zone or environment.

#### Scenario: How a pinned combination is carried

- **WHEN** the rows carry a single combination
- **THEN** every later query carries a non-empty zone routed and matched as for a requested zone, an empty zone as an equality with the empty value and no routing, and an environment as an equality

#### Scenario: Cluster alone resolves

- **WHEN** a caller resolves pod `api-1` in cluster `c1` with no zone, and the pod-owner rows all carry `az="zone-a"`
- **THEN** the pod-owner query is issued with no zone, every later query is routed to `zone-a`, and a same-named Deployment in `zone-b` is never read

#### Scenario: Pod present in two zones

- **WHEN** cluster `c1` exists in both `zone-a` and `zone-b`, each holding pod `api-1`, and the request carries no zone
- **THEN** the call fails with the ambiguity error after the pod-owner query

#### Scenario: Pod present in two environments

- **WHEN** pod `api-1` exists in cluster `c1` under both `env="prod"` and `env="staging"` and the request carries no environment
- **THEN** the call fails with the ambiguity error after the pod-owner query and issues no further query

#### Scenario: Ownerless pod pins nothing

- **WHEN** a caller resolves an ownerless pod with no zone, so the pod-owner query returns no rows
- **THEN** the call returns an empty Application and no error, not the ambiguity error
- **AND** it issues no query after the pod-owner query

### Requirement: Upstream errors fail the lookup

An error of any query the lookup issues SHALL fail the call with an error naming the query's metric. The lookup SHALL NOT degrade a failed leg to an absent value.

#### Scenario: Job label read fails

- **WHEN** the `kube_job_labels` query errors while resolving a Job-owned pod
- **THEN** the call returns an error naming `kube_job_labels` and no Application

#### Scenario: Job annotation read fails

- **WHEN** under the annotation source the `kube_job_annotations` query errors while resolving a Job-owned pod
- **THEN** the call returns an error naming `kube_job_annotations` and no Application
