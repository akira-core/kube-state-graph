# Spec Delta

## ADDED Requirements

### Requirement: On-demand pod Application resolution through ksm queries only

The engine SHALL expose a Go function that resolves the ArgoCD Application of exactly one pod through the routed label query, without running a graph build. Every upstream query SHALL declare the `ksm` family and carry the request's cluster and namespace. The lookup SHALL NOT read the application-metadata metric and SHALL NOT issue an `appmeta` query.

#### Scenario: Every query is a routed ksm query

- **WHEN** a caller resolves pod `web-abc` in zone `zone-a`, cluster `c1`, namespace `shop`
- **THEN** every label query issued declares family `ksm`, zone `zone-a`, and the equalities `cluster="c1"` and `namespace="shop"`

#### Scenario: Zone is optional

- **WHEN** a caller resolves a pod with an empty zone
- **THEN** the request is accepted and the pod-owner query is issued to every backend serving `ksm`

#### Scenario: No application-metadata query is issued

- **WHEN** a caller resolves pod `web-abc` in zone `zone-a`, cluster `c1`, namespace `shop`, the routing table serves `appmeta`, and the application-metadata metric holds a row whose `pod` label equals `web-abc`
- **THEN** no label query declares family `appmeta` and the application-metadata metric is never read

### Requirement: Resolution matches the graph build through the controller chain

The lookup SHALL return the same Application the graph build attaches to the pod node for the same upstream data. The lookup SHALL resolve only through the controller-annotation chain; an application-metadata row naming the pod SHALL NOT supply or change its Application.

#### Scenario: Metric row does not decide the Application

- **WHEN** the routing table serves `appmeta`, the application-metadata metric holds rows whose `pod` label equals `web-abc` with `app` values `shop-b` and `shop-a`, and pod `web-abc`'s Deployment carries tracking-id `web-app:apps/Deployment:shop/web`
- **THEN** the lookup returns `web-app` and issues no `appmeta` query

#### Scenario: Controller chain decides

- **WHEN** pod `web-abc` is owned by a ReplicaSet whose Deployment carries tracking-id `shop-app:apps/Deployment:shop/web`
- **THEN** the lookup returns `shop-app`

#### Scenario: Ownerless pod resolves no Application

- **WHEN** pod `static-1` has no controller owner, so the pod-owner query returns no rows, and the application-metadata metric holds a row whose `pod` label equals `static-1` with `app="infra"`
- **THEN** the lookup returns an empty Application and no error
- **AND** it issues no query after the pod-owner query

#### Scenario: Nothing resolves

- **WHEN** a pod has either no controller owner, an owner kind with no annotation family, or a controller with no usable tracking-id
- **THEN** the lookup returns an empty Application and no error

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

- **WHEN** a caller resolves an ownerless pod with no zone, so the pod-owner query returns no rows, and application-metadata rows naming the pod carry both `az="zone-a"` and `az="zone-b"`
- **THEN** the call returns an empty Application and no error, not the ambiguity error
- **AND** it issues no query after the pod-owner query

## MODIFIED Requirements

### Requirement: Pod lookup request fields

A lookup request SHALL carry a cluster, a namespace, a pod name, an evaluation instant and a positive lookback window, and MAY carry an availability zone, an environment and label keys. A request SHALL NOT carry an application-metadata source. A request missing a required field SHALL fail before any upstream query is issued.

#### Scenario: Request shape

- **WHEN** a caller builds a lookup request
- **THEN** it carries a required **cluster** (the raw `cluster` label value), a required **namespace** and **pod name**, and a required **evaluation instant** and positive **lookback window**
- **AND** it may carry an optional **availability zone**, an optional **environment**, and optional **label keys** naming the zone and environment labels
- **AND** it carries no application-metadata source

#### Scenario: Missing cluster is rejected

- **WHEN** a caller resolves a pod with an empty cluster
- **THEN** the call fails with a request error and no upstream query is issued

### Requirement: Controller-annotation chain resolution

The lookup SHALL read the pod's controller owner, follow it to the controller whose ArgoCD tracking-id it reads, and return the segment of the tracking-id before the first `:`.

#### Scenario: Controller owner pick

- **WHEN** the lookup reads the pod's controller owner
- **THEN** it reads `kube_pod_owner` rows with `owner_is_controller="true"`, keeping the lexically-smallest `(owner_kind, owner_name)`

#### Scenario: ReplicaSet owner replaced by its Deployment

- **WHEN** the controller owner is a `ReplicaSet` and `kube_replicaset_owner` names a Deployment for it
- **THEN** the Deployment replaces the `ReplicaSet` as the controller

#### Scenario: Tracking-id read

- **WHEN** the lookup reads the controller's tracking-id
- **THEN** it reads `annotation_argocd_argoproj_io_tracking_id` from the annotation family for the controller's kind, skipping values whose Application would be empty and keeping the lexically-smallest remaining raw value

#### Scenario: Job falls back to its CronJob

- **WHEN** the controller owner is a `Job` with no usable tracking-id
- **THEN** the lookup reads the owning CronJob from `kube_job_owner` rows with `owner_kind="CronJob"` and `owner_is_controller="true"` and reads the CronJob's tracking-id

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

## REMOVED Requirements

### Requirement: On-demand pod Application resolution

**Reason**: The lookup no longer reads the application-metadata metric, so the `appmeta` query and its routing exception are gone; every query is a `ksm` query.

**Migration**: Replaced by "On-demand pod Application resolution through ksm queries only". A caller that relied on the lookup issuing an `appmeta` query gets none; the routing table needs no `appmeta` backend for the lookup.

### Requirement: Resolution matches the graph build

**Reason**: The application-metadata metric's `pod` label is a static value, not a pod name, so the metric-first resolution attached no Application or a wrong one; it is removed.

**Migration**: Replaced by "Resolution matches the graph build through the controller chain". A pod's Application now comes only from its controller's ArgoCD tracking-id; an ownerless pod resolves an empty Application. Stamp the tracking-id annotation on the controller to get an Application.

### Requirement: Omitted zone and environment are pinned from the rows

**Reason**: With no application-metadata query, its rows can no longer pin a zone or environment.

**Migration**: Replaced by "Omitted zone and environment are pinned from the pod-owner rows only". An ownerless pod with an omitted zone or environment now returns an empty Application instead of pinning from, or failing as ambiguous on, application-metadata rows.
