# Spec Delta

## MODIFIED Requirements

### Requirement: Routed label query for an arbitrary metric

The engine SHALL expose a label query that a Go consumer issues against the live routing table, naming any Prometheus metric, not only the metrics of the query set the graph build issues.

#### Scenario: Request fields

- **WHEN** a caller builds a label query
- **THEN** the request carries a **metric name** (any Prometheus metric name), a **query family** (exactly one of the six declared families, supplied by the caller), an optional **availability zone** (at most one value), an optional set of **label filters** (label key to label value, matched for equality), a required **evaluation instant**, an optional **lookback window**, and an optional **result limit**

#### Scenario: Metric outside the graph engine's own query set

- **WHEN** a caller requests metric `node_memory_MemAvailable_bytes`, family `ksm`, with no zone and no label filters
- **THEN** the query is issued to every backend serving `ksm` and the matching series' label sets are returned, even though no declared graph query names that metric

#### Scenario: Application-metadata family accepted

- **WHEN** a caller requests metric `argocd_app_pod_info`, family `appmeta`
- **THEN** the call fails with a request error naming the unknown family, and no upstream query is issued

### Requirement: Declared family is validated

The declared family SHALL be validated against the six declared family names; an unrecognised family SHALL be a request error, never a fan-out to every backend.

#### Scenario: Unrecognised family is rejected

- **WHEN** a caller declares family `metrics`
- **THEN** the call fails with a request error naming the unknown family, and no upstream query is issued

### Requirement: Zone applies the declared family's own zone contract

A supplied zone SHALL be applied exactly as the routing capability applies the `az` dimension to the declared family. A zone supplied for a family that is not zone-routed SHALL be a request error naming the family and SHALL NEVER be silently discarded. An absent zone SHALL apply no restriction and render no `az` matcher.

#### Scenario: Zone contract per family

- **WHEN** a caller supplies a zone
- **THEN** `ksm`, `kubelet` and `alerts` are routed by zone AND carry an `az` matcher, rendered with the deployment's configured `az` label key
- **AND** `harvest` is routed by zone and carries **no** `az` matcher — the per-zone store boundary is the zone filter
- **AND** `servicegraph` and `probe` are not zone-routed and carry no `az` matcher, so a zone supplied for either is a request error naming the family, because a caller who asked to narrow and received unnarrowed data has no way to tell

#### Scenario: Absent zone

- **WHEN** a caller supplies no zone
- **THEN** no zone restriction applies to backend selection and no `az` matcher is rendered

#### Scenario: Zone routes Harvest without a matcher

- **WHEN** a caller issues a label query naming family `harvest`, zone `zone-b`, and metric `volume_labels`
- **THEN** the query is issued only to the backends covering `zone-b`, and the query string carries no `az` matcher

#### Scenario: Zone rendered as a matcher on kube-state-metrics

- **WHEN** a caller issues a label query naming family `ksm` and zone `zone-a`
- **THEN** the query is issued only to the backends covering `zone-a`, and the query string carries the `az` matcher for `zone-a`

#### Scenario: Zone rejected on the service-graph family

- **WHEN** a caller issues a label query naming family `servicegraph` and zone `zone-a`
- **THEN** the call fails with a request error naming the family, and no upstream query is issued

#### Scenario: Configured label key is honoured

- **WHEN** the deployment binds the `az` dimension to the upstream label `zone` and a caller issues a label query naming family `ksm` and zone `zone-a`
- **THEN** the issued query carries the matcher `zone="zone-a"`, not `az="zone-a"`

#### Scenario: Zone rendered as a matcher on application metadata

- **WHEN** a caller issues a label query naming family `appmeta` and zone `zone-a`
- **THEN** the call fails with a request error naming the unknown family, and no upstream query is issued
