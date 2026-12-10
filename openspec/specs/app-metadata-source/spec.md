# app-metadata-source Specification

## Purpose

Lets an operator feed one purpose-built, per-pod metric that names each pod's
ArgoCD Application, the last user who deployed it and the owner of its
namespace, and defines how the engine configures, reads and resolves that
metric.

## Requirements

### Requirement: The metric is opt-in by name

The server SHALL read the application-metadata metric only when its name is configured (`--app-metadata-metric` / `KSG_APP_METADATA_METRIC`). With no name configured the server SHALL issue no application-metadata query, and every rendered query and response body SHALL be byte-identical to a deployment without this capability.

#### Scenario: Unset metric issues nothing

- **WHEN** the server runs with no application-metadata metric configured and serves `/v1/graph`, `/v1/storage-graph` and a pod Application lookup
- **THEN** no query naming an application-metadata metric is issued and every body matches the pre-change golden files

#### Scenario: Configured metric is read

- **WHEN** the server runs with `KSG_APP_METADATA_METRIC=argocd_app_pod_info` and serves `/v1/graph`
- **THEN** one query reading `argocd_app_pod_info` is issued for the build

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

### Requirement: Configuration is validated at startup

The server SHALL refuse to start, naming the offending value, when: the metric name is not a legal Prometheus metric name; a label is not a legal label name; the labels setting names an unknown field or repeats one; two fields share a label; a field's label equals `cluster` or the configured `az` / `env` label; or the labels setting is set while the metric name is not.

#### Scenario: Unknown field rejected

- **WHEN** the labels setting is `application=argocd_app`
- **THEN** the process exits non-zero before binding the listener, with an error naming the field `application`

#### Scenario: Label colliding with the zone key rejected

- **WHEN** the `az` label is `zone` and the labels setting is `ns_owner=zone`
- **THEN** startup fails with an error naming `ns_owner` and `zone`

#### Scenario: Mapping without a metric rejected

- **WHEN** the labels setting is set and the metric name is empty
- **THEN** startup fails with an error stating that the labels setting requires the metric setting

#### Scenario: Existing override colliding with a new default rejected

- **WHEN** the labels setting is `user=namespace_alias` and does not rebind `ns_alias`
- **THEN** startup fails with an error naming the label `namespace_alias` and the fields `user` and `ns_alias`

#### Scenario: Rebinding the new field resolves the collision

- **WHEN** the labels setting is `user=namespace_alias,ns_alias=ns_display`
- **THEN** the server starts, reading the deployer from `namespace_alias` and the namespace alias from `ns_display`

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

### Requirement: Application deploy time from the metric

For each `(cluster, namespace, app)`, the deploy time SHALL come from a row that the deployer pick selected (same latest last-seen time, same `user`) and never from any other row. Among those rows the latest parsable deploy time SHALL win; the deploy time is unresolved when none parses. A row with an empty `app` or empty `user` SHALL NOT contribute. The deployer pick itself is unchanged.

#### Scenario: Deploy time is paired with the deployer

- **WHEN** rows in namespace `shop` carry `app="checkout"` with `user="alice"`, `deploy_time="2025/10/01 08:00:00"` last seen at t1 and `user="bob"`, `deploy_time="2025/10/08 13:14:15"` last seen at t2 > t1
- **THEN** the deployer of `checkout` is `bob` and its deploy time is `2025-10-08T13:14:15Z`

#### Scenario: Deploy time is never borrowed from another row

- **WHEN** rows in namespace `shop` carry `app="checkout"` with `user="bob"` and no `deploy_time` last seen at t2, and `user="alice"`, `deploy_time="2025/10/01 08:00:00"` last seen at t1 < t2
- **THEN** the deployer of `checkout` is `bob` and it has no deploy time

#### Scenario: A row without a user contributes no deploy time

- **WHEN** the only row of `checkout` carrying a `deploy_time` has an empty `user`
- **THEN** `checkout` has no deploy time

#### Scenario: Tied rows pick the deploy time deterministically

- **WHEN** two rows of `checkout` were last seen at the same instant, both with `user="bob"`, and with `deploy_time` values `2025/10/01 08:00:00` and `2025/10/08 13:14:15`
- **THEN** the deploy time of `checkout` is `2025-10-08T13:14:15Z` regardless of the order the rows arrive in

#### Scenario: An unparsable tied row does not mask a parsable one

- **WHEN** two rows of `checkout` were last seen at the same instant, both with `user="bob"`, and with `deploy_time` values `yesterday` and `2025/10/08 13:14:15`
- **THEN** the deploy time of `checkout` is `2025-10-08T13:14:15Z`

### Requirement: Deploy time format

A deploy-time value SHALL be accepted only as `YYYY/MM/DD hh:mm:ss` with every component zero-padded to fixed width, read as UTC, or as RFC 3339 with its own offset. It SHALL be emitted as RFC 3339 in UTC with whole seconds and a `Z` suffix, fractional seconds truncated. Any other value leaves the deploy time unresolved and SHALL NOT fail the build.

#### Scenario: Slash form is read as UTC

- **WHEN** the selected row carries `deploy_time="2025/10/08 13:14:15"`
- **THEN** the deploy time is `2025-10-08T13:14:15Z`

#### Scenario: RFC 3339 is converted to UTC

- **WHEN** the selected row carries `deploy_time="2025-10-08T13:14:15.987+08:00"`
- **THEN** the deploy time is `2025-10-08T05:14:15Z`

#### Scenario: Values outside the two forms are unresolved

- **WHEN** the row that selected deployer `bob` for `checkout` carries a `deploy_time` of `2025/10/08 9:14:15`, `2025/10/08 13:14:15.5`, ` 2025/10/08 13:14:15`, `1759929255` or `2025/02/30 00:00:00`
- **THEN** `checkout` has no deploy time, its deployer is still `bob`, and the build succeeds

#### Scenario: Lenient RFC 3339 variants are unresolved

- **WHEN** the row that selected deployer `bob` for `checkout` carries a `deploy_time` of `2025-10-08T1:14:15Z`, `2025-10-08T13:14:15,5Z` or `2025-10-08T13:14:15+24:00`
- **THEN** `checkout` has no deploy time, its deployer is still `bob`, and the build succeeds

### Requirement: The metric belongs to the optional `appmeta` family

The application-metadata query SHALL be dispatched to the backends serving the `appmeta` family. When no backend serves it, the build SHALL issue no application-metadata query and behave as if the metric were unset. When the metric is configured and, at startup, no backend serves `appmeta`, the server SHALL log one Warn naming the family and SHALL start.

#### Scenario: Unserved family behaves as unset

- **WHEN** the metric is configured and the routing table serves `appmeta` on no backend
- **THEN** startup logs a Warn naming `appmeta`, the server starts, and `/v1/graph` bodies equal those of a deployment with the metric unset

#### Scenario: Dedicated store

- **WHEN** backend `meta-a` declares `families: [appmeta]`, `zones: [zone-a]` and a `/v1/graph` request carries `az=zone-a`
- **THEN** the application-metadata query is issued only to `meta-a`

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
