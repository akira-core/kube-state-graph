# Spec Delta

## ADDED Requirements

### Requirement: A `pod` binding is rejected as a removed field

The server SHALL refuse to start when `--app-metadata-labels` / `KSG_APP_METADATA_LABELS` names the field `pod`, with an error stating that the field `pod` was removed. The error SHALL be distinct from the error for an unknown field, and the process SHALL exit non-zero before binding the listener.

#### Scenario: A pod binding fails startup

- **WHEN** the metric name is configured and the labels setting is `pod=pod_name`
- **THEN** the process exits non-zero before binding the listener, with an error stating that the field `pod` was removed

#### Scenario: The removed-field error is not the unknown-field error

- **WHEN** one startup uses the labels setting `pod=pod` and another uses `application=argocd_app`
- **THEN** the first error states that the field `pod` was removed, and the second names `application` as an unknown field without calling it removed

### Requirement: The metric carries no per-pod join

The metric SHALL supply namespace and Application group metadata only and SHALL NOT supply any pod's Application. No row SHALL be joined to a pod: a row's `pod` label, unless a field binds it, SHALL carry no meaning, and rows SHALL be read whatever it holds. The label name `pod` SHALL NOT be reserved, so any field may bind it.

#### Scenario: A field may bind the label `pod`

- **WHEN** the metric name is configured, the labels setting is `ns_alias=pod`, and a row of namespace `shop` carries `pod="Shop"`
- **THEN** the server starts and the namespace alias of `shop` is `Shop`

#### Scenario: A static `pod` value is ignored

- **WHEN** every row carries `pod="exporter"`, a row of namespace `shop` carries `argocd_app="checkout"` and `owner="team-a"`, and a pod named `exporter` runs in `shop` with no controller-chain Application
- **THEN** the namespace owner of `shop` is `team-a`, and the pod `exporter` carries no `data.application`

### Requirement: A configured label missing from every row is warned once per process

When a build reads at least one application-metadata row and a field's configured label is absent from every row that build read, the server SHALL log one Warn naming the field and its configured label. It SHALL log that Warn at most once per field for the life of the process. Rows SHALL still be skipped or read exactly as without the Warn, and the response body SHALL NOT change.

#### Scenario: A missing label is warned once

- **WHEN** the deploy time is bound to `deploy_time` and two successive builds each read rows of which none carries a `deploy_time` label
- **THEN** the first build logs one Warn naming the field `deploy_time` and the label `deploy_time`, the second build logs no such Warn, and both bodies are those of rows without a deploy time

#### Scenario: A label present on some row is not warned

- **WHEN** a build reads two rows and only one of them carries the `namespace_alias` label
- **THEN** no missing-label Warn is logged for the field `ns_alias`

#### Scenario: A row excluded upstream is not seen

- **WHEN** a row lacks the `az` and `env` labels and the request's zone matcher excludes it from the query result
- **THEN** that row takes no part in the missing-label check

### Requirement: Rows skipped for a missing join key are tallied at Debug

Each build SHALL count the application-metadata rows it read and skipped for lacking a join key: rows with an empty namespace, skipped from every pick, and rows with an empty `app`, skipped from the deployer and deploy-time picks. A build that skipped at least one such row SHALL log one Debug line per build carrying those counts. Skipped rows SHALL still not contribute, and the response body SHALL NOT change.

#### Scenario: Skipped rows are counted

- **WHEN** a build reads three rows, two of them with no namespace label and one with namespace `shop`, `user="bob"` and no `app` label
- **THEN** the build logs one Debug line counting two rows skipped for lacking a namespace and one row skipped from the deployer pick for lacking an Application, and `bob` is not the deployer of any Application

#### Scenario: A row without an Application still sets namespace fields

- **WHEN** a row carries namespace `shop`, `ns_owner="team-a"` and no `app` label, and no other row of `shop` carries an owner
- **THEN** the namespace owner of `shop` is `team-a`, and the row is counted as skipped only from the deployer pick

### Requirement: Cancellation and deadline on the metric are not degraded

On `/v1/graph`, `/v1/storage-graph` and `/v1/k8s-graph`, a cancelled caller or an expired build deadline observed on the application-metadata query SHALL NOT be degraded: the request SHALL return 499 or 504 respectively, exactly as for any other query.

#### Scenario: Context errors are not degraded

- **WHEN** the caller disconnects, or the build deadline expires, while the application-metadata query is in flight
- **THEN** the response is 499 or 504 respectively, as for any other query

## MODIFIED Requirements

### Requirement: Logical fields map to configurable label names

The metric SHALL be read through eight logical fields, each bound to a label, default in parentheses: `app` (`argocd_app`), `user` (`user`), `ns_owner` (`owner`), `namespace` (`namespace`), `deploy_time` (`deploy_time`), `ns_group` (`namespace_group`), `ns_group_owner` (`namespace_group_owner`) and `ns_alias` (`namespace_alias`). `--app-metadata-labels` / `KSG_APP_METADATA_LABELS`, a comma-separated `field=label` list, SHALL override any subset; omitted fields keep their defaults.

#### Scenario: Partial override keeps the other defaults

- **WHEN** the labels setting is `app=application,user=deployer`
- **THEN** the Application is read from `application`, the deployer from `deployer`, and the namespace owner, namespace, deploy time, namespace group, namespace group owner and namespace alias from `owner`, `namespace`, `deploy_time`, `namespace_group`, `namespace_group_owner` and `namespace_alias`

#### Scenario: Configured namespace label carries the request filter

- **WHEN** the namespace field is bound to `k8s_namespace` and a `/v1/graph` request carries `namespace=shop`
- **THEN** the application-metadata query carries the matcher `k8s_namespace="shop"` and no `namespace` matcher

#### Scenario: New fields are overridable

- **WHEN** the labels setting is `deploy_time=last_deployed,ns_alias=ns_display`
- **THEN** the deploy time is read from `last_deployed` and the namespace alias from `ns_display`, and every other field keeps its default label

### Requirement: Cluster and zone labels are not configurable

The metric's cluster SHALL be read from the label `cluster`, and its availability zone and environment from the labels bound by `--az-label` / `--env-label`, exactly as for kube-state-metrics series, so a metric row composes the same cluster identity as the topology it decorates.

#### Scenario: Rows join under the composed identity

- **WHEN** the deployment binds `az` to `zone`, and a metric row carries `zone="us"`, `env="dev"`, `cluster="c1"`, namespace `shop` and `owner="team-a"`
- **THEN** the row's namespace owner is attached to the `namespace` group of `shop` in cluster `us-dev-c1`

#### Scenario: A row without zone labels is ignored under a zone matcher

- **WHEN** a metric row for namespace `shop` carries `cluster="c1"` and `owner="team-a"` but no `az` or `env` label, the kube-state-metrics series of `shop` carry `az="zone-a"`, and a request carries `az=zone-a` (a `/v1/graph` filter, any `/v1/storage-graph` request, or any `/v1/k8s-graph` request)
- **THEN** the zone matcher excludes the row, and the `namespace` group of `shop` carries no `namespace_owner` from it

### Requirement: Namespace owner from the metric

For each `(cluster, namespace)`, the namespace owner SHALL be the non-empty `ns_owner` value of the row seen latest in the window, the lexically-smallest value breaking an exact tie. Rows with an empty `ns_owner` SHALL NOT contribute.

#### Scenario: Latest owner wins

- **WHEN** namespace `shop` has a row with `ns_owner="team-a"` last seen at t1 and a row with `ns_owner="team-b"` last seen at t2 > t1
- **THEN** the namespace owner of `shop` is `team-b`

#### Scenario: Tie broken lexically

- **WHEN** two rows of namespace `shop` were last seen at the same instant with owners `team-b` and `team-a`
- **THEN** the namespace owner of `shop` is `team-a`

### Requirement: Application deployer from the metric

For each `(cluster, namespace, app)` named by a row's own `app` label, the deployer SHALL be the non-empty `user` value of the row seen latest in the window, the lexically-smallest value breaking an exact tie. Rows with an empty `app` or empty `user` SHALL NOT contribute.

#### Scenario: Deployer keyed by the row's own Application

- **WHEN** rows in namespace `shop` carry `app="checkout"` with `user="alice"` last seen at t1 and `user="bob"` last seen at t2 > t1
- **THEN** the deployer of `checkout` in `shop` is `bob`, regardless of which pods resolved Application `checkout` through their controller chain

### Requirement: Namespace group and group owner from the metric

For each `(cluster, namespace)`, the namespace group SHALL be the non-empty `ns_group` value of the row seen latest in the window, the lexically-smallest value breaking an exact tie. The group owner SHALL be the `ns_group_owner` of a row that selected that group and never come from any other row. A row with an empty `ns_group` SHALL contribute to neither.

#### Scenario: Latest group wins with its own owner

- **WHEN** namespace `shop` has a row with `ns_group="retail"`, `ns_group_owner="alice"` last seen at t1 and a row with `ns_group="commerce"`, `ns_group_owner="bob"` last seen at t2 > t1
- **THEN** the namespace group of `shop` is `commerce` and its group owner is `bob`

#### Scenario: Owner is never borrowed from another row

- **WHEN** namespace `shop` has a row with `ns_group="commerce"` and no `ns_group_owner` last seen at t2, and a row with `ns_group="retail"`, `ns_group_owner="alice"` last seen at t1 < t2
- **THEN** the namespace group of `shop` is `commerce` and it has no group owner

#### Scenario: Owner without a group is ignored

- **WHEN** the only row of namespace `shop` carrying `ns_group_owner="alice"` has an empty `ns_group`
- **THEN** namespace `shop` has neither a namespace group nor a group owner from that row

#### Scenario: Tied rows pick the owner deterministically

- **WHEN** three rows of namespace `shop` were last seen at the same instant, all with `ns_group="commerce"`, and with `ns_group_owner` values `""`, `carol` and `bob`
- **THEN** the group owner of `shop` is `bob` regardless of the order the rows arrive in, since a non-empty owner wins over an empty one and the lexically-smallest non-empty owner breaks the rest

#### Scenario: A namespace-level row contributes

- **WHEN** a row carries `namespace="shop"`, `ns_group="commerce"` and a `pod` label holding any value, or none
- **THEN** it takes part in the namespace group pick of `shop`

### Requirement: Namespace alias from the metric

For each `(cluster, namespace)`, the namespace alias SHALL be the non-empty `ns_alias` value of the row seen latest in the window, the lexically-smallest value breaking an exact tie, independently of the namespace group and owner picks. Rows with an empty `ns_alias` SHALL NOT contribute.

#### Scenario: Latest alias wins

- **WHEN** namespace `shop` has a row with `ns_alias="Shop (old)"` last seen at t1 and a row with `ns_alias="Shop"` last seen at t2 > t1
- **THEN** the namespace alias of `shop` is `Shop`

#### Scenario: Alias does not follow the group's row

- **WHEN** the latest row of namespace `shop` carries `ns_group="commerce"` and no `ns_alias`, and an older row carries `ns_alias="Shop"`
- **THEN** the namespace group of `shop` is `commerce` and its alias is `Shop`

### Requirement: Self-metrics name the query logically

On the graph builds, the query name that upstream self-metric `query` labels, span query-name attributes, tally keys and log lines carry SHALL be `app_metadata`, never the configured metric name. The rendered PromQL text is not a query name. No self-metric label value SHALL depend on the configured metric name.

#### Scenario: Configured name does not leak into self-metric labels

- **WHEN** the metric is configured as `argocd_app_pod_info` and a build issues its query
- **THEN** `kube_state_graph_upstream_query_duration_seconds` records it under `query="app_metadata"` and no series carries `query="argocd_app_pod_info"`

#### Scenario: The lookup keeps the label-query name

- **WHEN** the metric is configured as `argocd_app_pod_info` and a pod Application lookup runs
- **THEN** the lookup's label queries are recorded under the label-query path's fixed `query` value, no upstream query reading `argocd_app_pod_info` is issued, and no series carries `query="argocd_app_pod_info"`

### Requirement: Graph-build degrade on the metric

On `/v1/graph`, `/v1/storage-graph` and `/v1/k8s-graph`, an application-metadata query error on any chunk, cluster scope or backend SHALL NOT fail the build: the whole application-metadata vector SHALL be discarded, every pod SHALL resolve its Application through the controller chain, no group SHALL carry any group metadata field, and the degrade SHALL be logged in one Warn naming the query as `app_metadata`. The resulting body SHALL equal the body of the same build with the metric unset.

#### Scenario: Query error falls back to the controller chain

- **WHEN** the application-metadata query errors and pod `web-1`'s controller resolves Application `shop`
- **THEN** the build returns 200, `web-1` carries `data.application: "shop"`, and no group node carries `namespace_owner`, `namespace_group`, `namespace_group_owner`, `namespace_alias`, `deployed_by` or `deployed_at`

#### Scenario: Storage graph degrades instead of failing

- **WHEN** a `/v1/storage-graph` request's application-metadata query errors and every other query succeeds
- **THEN** the response is 200, not 502 `upstream query failed: app_metadata`, and its body equals that of the same request with the metric unset

#### Scenario: K8s graph degrades instead of failing

- **WHEN** a `/v1/k8s-graph` request's application-metadata query errors and every other query succeeds
- **THEN** the response is 200, not 502, and its body equals that of the same request with the metric unset

#### Scenario: One failed chunk discards the whole vector

- **WHEN** a build splits its application-metadata read into two chunks, the first returns a row of namespace `shop` with `owner="team-a"` and the second errors
- **THEN** the `namespace` group of `shop` carries no `namespace_owner`, and the body equals that of the same build with the metric unset

#### Scenario: One failed backend discards the whole vector

- **WHEN** two backends serve `appmeta` for the request, one returns rows and the other errors
- **THEN** no group node carries any group metadata field, and one Warn naming `query=app_metadata` is logged

#### Scenario: The Warn carries no configured name or URL

- **WHEN** the metric is configured as `argocd_app_pod_info` and its query to backend `http://meta-a:8428` errors
- **THEN** the Warn names `query=app_metadata` and contains neither `argocd_app_pod_info` nor `http://meta-a:8428`

## REMOVED Requirements

### Requirement: Pod Application from the metric

**Reason**: The metric's `pod` label carries a static value in real deployments, not the pod's name, so a per-pod join either misses every pod or attaches an Application to the wrong pod. The `pod` field is removed and the metric no longer supplies any pod's Application.

**Migration**: A pod's `data.application` now comes only from the controller-annotation chain, on every endpoint. Remove `pod` from `--app-metadata-labels` / `KSG_APP_METADATA_LABELS` (naming it fails startup). A pod that took its Application only from the metric now carries its controller-chain Application or none; annotate its controller with the ArgoCD tracking id to restore it.
