# Spec Delta

## MODIFIED Requirements

### Requirement: On-demand pod Application resolution through ksm queries only

The engine SHALL expose a Go function that resolves the ArgoCD Application of exactly one pod through the routed label query, without running a graph build. Every upstream query SHALL declare the `ksm` family and carry the request's cluster and namespace.

#### Scenario: Every query is a routed ksm query

- **WHEN** a caller resolves pod `web-abc` in zone `zone-a`, cluster `c1`, namespace `shop`
- **THEN** every label query issued declares family `ksm`, zone `zone-a`, and the equalities `cluster="c1"` and `namespace="shop"`

#### Scenario: Zone is optional

- **WHEN** a caller resolves a pod with an empty zone
- **THEN** the request is accepted and the pod-owner query is issued to every backend serving `ksm`

#### Scenario: No application-metadata query is issued

- **WHEN** a caller resolves pod `web-abc` in zone `zone-a`, cluster `c1`, namespace `shop`
- **THEN** no label query declares a family other than `ksm`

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

The lookup SHALL return the same Application the graph build attaches to the pod node for the same upstream data. The lookup SHALL resolve only through the controller-annotation chain.

#### Scenario: Metric row does not decide the Application

- **WHEN** pod `web-abc`'s Deployment carries tracking-id `web-app:apps/Deployment:shop/web`
- **THEN** the lookup returns `web-app`

#### Scenario: Controller chain decides

- **WHEN** pod `web-abc` is owned by a ReplicaSet whose Deployment carries tracking-id `shop-app:apps/Deployment:shop/web`
- **THEN** the lookup returns `shop-app`

#### Scenario: Ownerless pod resolves no Application

- **WHEN** pod `static-1` has no controller owner, so the pod-owner query returns no rows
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

- **WHEN** a caller resolves an ownerless pod with no zone, so the pod-owner query returns no rows
- **THEN** the call returns an empty Application and no error, not the ambiguity error
- **AND** it issues no query after the pod-owner query
