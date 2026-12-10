# Spec Delta

## MODIFIED Requirements

### Requirement: Fails closed on any upstream error except ALERTS

A `/v1/k8s-graph` build SHALL fail when any upstream query it issues returns an error — any chunk, wave or backend, kubelet and controller-annotation families included — with 502 and the message `upstream query failed: <family>`. An `ALERTS` error SHALL degrade to an alert-less body, and an application-metadata error SHALL degrade as "Application-metadata error degrades as a whole" states. An empty vector SHALL NOT fail the build.

#### Scenario: Kubelet store error

- **WHEN** the `kubelet_volume_stats_used_bytes` query returns an upstream error
- **THEN** the request returns 502 with message `upstream query failed: kubelet_volume_stats_used_bytes`

#### Scenario: Annotation family error

- **WHEN** a `kube_replicaset_annotations` chunk returns an upstream error
- **THEN** the request returns 502 naming that family

#### Scenario: ALERTS error

- **WHEN** only the `ALERTS` query returns an upstream error
- **THEN** the request returns 200 and no node carries `data.alerts`

#### Scenario: Application-metadata error degrades

- **WHEN** the application-metadata metric is configured, only its query returns an upstream error, and a drawn pod's Deployment carries an ArgoCD tracking-id for Application `shop`
- **THEN** the request returns 200, not 502, the pod still carries `data.application` `"shop"`, and no `namespace` or `application` group carries `namespace_owner`, `namespace_group`, `namespace_group_owner`, `namespace_alias`, `deployed_by` or `deployed_at`
- **AND** the body is byte-identical to the body of the same request with the metric unset

## ADDED Requirements

### Requirement: Application-metadata error degrades as a whole

An application-metadata query error on any chunk, cluster scope or backend SHALL discard the whole application-metadata vector, never keeping chunks that succeeded, SHALL log one Warn naming `query=app_metadata` and neither the configured metric nor a backend URL, and SHALL return the body of the same build with the metric unset, as the `app-metadata-source` capability defines. A cancelled caller or an expired build deadline SHALL NOT be degraded: the request returns 499 or 504.

#### Scenario: One failed application-metadata chunk discards the whole read

- **WHEN** the application-metadata read is split into two chunks, the first returns a row for drawn namespace `shop` with an owner and the second returns an upstream error
- **THEN** the request returns 200, the `shop` `namespace` group carries no `namespace_owner`, and one Warn naming `query=app_metadata` is logged, naming neither the configured metric nor a backend URL

#### Scenario: Cancellation or deadline during the application-metadata read is not degraded

- **WHEN** the caller disconnects, or the build deadline expires, while the application-metadata query is in flight
- **THEN** the request returns 499 or 504 (`reason: "timeout"`) respectively, as for any other query, not a degraded 200
