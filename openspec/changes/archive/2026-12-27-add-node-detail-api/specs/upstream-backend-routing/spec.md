# Spec Delta

## ADDED Requirements

### Requirement: Routed node detail query

The query layer SHALL offer Go consumers an instant query that accepts only the summary queries of the `node-detail` capability, names exactly one non-empty node, and covers one window. It SHALL select backends by the query's own family and the request's `az`, and SHALL fail when any selected backend fails. A query outside that set, an empty node, or a window shorter than its evaluation step SHALL fail before any upstream call.

#### Scenario: Other query refused

- **WHEN** the node detail query is issued for `ALERTS`
- **THEN** it fails without any upstream request

#### Scenario: Empty node refused

- **WHEN** the node detail query names no node
- **THEN** it fails without any upstream request

#### Scenario: Served from the cache

- **WHEN** the same node detail query is issued twice for one instant within the cache lifetime
- **THEN** each store receives it once

#### Scenario: Existing interfaces unchanged

- **WHEN** a consumer that never issues a node detail query uses the engine
- **THEN** it observes byte-identical behaviour and unchanged method signatures

### Requirement: One store answers a node detail query whole

As an exception to the fan-out merge and de-duplication requirements, when several selected backends return rows for a `kubelet` query of the `node-detail` capability, the result SHALL be the whole answer of the first of them by name, never a merge of rows, because its sums are only meaningful beside the divisor the same store returned. The node-capacity query SHALL merge as any instant query does.

#### Scenario: Two stores with unequal history

- **WHEN** store `a` holds the last 6 hours and store `b` all 24 hours of a node's series, and the window is 24 hours
- **THEN** every figure of the summary is the one store `a` alone gives

#### Scenario: First store lacks pod pressure

- **WHEN** store `a` holds a node's usage and node pressure for 6 hours but no pod pressure, and store `b` holds everything for 24 hours
- **THEN** each pod's `waiting` is the one store `b` alone gives
- **AND** no pod carries `waiting_under_pressure` or `other_waiting_pods`

#### Scenario: First store was just added

- **WHEN** store `a` holds less than one lookback of the node's series and store `b` the whole window
- **THEN** every usage figure, every pod and container pressure figure and every under-pressure figure is the one store `b` alone gives
- **AND** the node's own `waiting`, `waiting_peak` and `stalled` may be those of store `a`

### Requirement: Stores that do not answer a node detail query

A store that observed no step SHALL return no row, except for the node's own pressure, which any store holding the node's pressure series answers. A store that holds none of the series a query sums SHALL return no row for pod usage and for pod or container pressure. For node usage and for figures under pressure it MAY still answer, and the figures it lacks are then unknown.

#### Scenario: Store without pod usage

- **WHEN** store `a` holds only the node's root-cgroup series and store `b` holds the node's and its pods' series
- **THEN** every pod's `usage` is the one store `b` gives

## MODIFIED Requirements

### Requirement: Query family classification

Every upstream query the server issues SHALL belong to exactly one of six fixed families through a hardcoded mapping with no configuration surface. The classification table SHALL be exhaustive over the query set by construction: a query with no declared family SHALL be a build-time failure of the repository's own test suite, not a runtime default.

#### Scenario: Family membership

- **WHEN** a server-issued query is classified
- **THEN** `ksm` holds every `kube_*` kube-state-metrics series (pod, node, PVC, Service, EndpointSlice, owner, and controller-annotation families)
- **AND** `kubelet` holds `kubelet_volume_stats_used_bytes` and `kubelet_volume_stats_capacity_bytes`, and the eight cAdvisor queries of the `node-pod-usage` capability. These are the pod-level reads of `container_cpu_usage_seconds_total`, `container_memory_working_set_bytes`, `container_network_receive_bytes_total` and `container_network_transmit_bytes_total`, plus the node root-cgroup reads of the same four series. The node reads are classified under their own logical query names, since one metric backs two queries
- **AND** `kubelet` also holds the pressure queries of the `node-pod-usage` capability and the usage and pressure queries of the `node-detail` capability. They read cAdvisor's usage, `container_pressure_*` and `container_cpu_cfs_*` series and node_exporter's `node_pressure_*` series, all looked up in the stores serving `kubelet`
- **AND** `ksm` also holds the node-capacity query of the `node-detail` capability
- **AND** `harvest` holds every NetApp Harvest series: `volume_labels`, the six `qos_*` workload families, the two `qos_policy_fixed_max_throughput_*` families, `aggr_new_status`, `aggr_space_used`, `aggr_space_total`, `node_new_status`, `node_labels`, `node_cpu_busy`, `node_total_ops`, `node_total_latency`, `node_total_data`
- **AND** `servicegraph` holds the three `traces_service_graph_*` series, and `probe` the `up{}` probe
- **AND** `alerts` holds the `ALERTS` series (the `alert-overlay` capability); it is zone-routable (`az` selects its backends, and `az` / `env` / `namespace` are rendered as matchers on it) and a valid table may leave it unserved

#### Scenario: Every query is classified

- **WHEN** the repository's test suite runs
- **THEN** a test enumerates every declared query and fails if any one of them has no family entry

#### Scenario: Harvest separable from kube-state-metrics

- **WHEN** the table declares one backend serving `ksm`, `kubelet`, `servicegraph` and `probe` at one URL and another serving `harvest` at a different URL
- **THEN** every `kube_*` and `kubelet_*` query is sent only to the first URL and every Harvest query only to the second
- **AND** every cAdvisor `container_*` query is sent only to the first URL

#### Scenario: Alerts separable from kube-state-metrics

- **WHEN** the table declares one backend serving `ksm` at one URL and another serving `alerts` at a different URL
- **THEN** the `ALERTS` query is sent only to the second URL and never to the first

#### Scenario: cAdvisor follows the kubelet family

- **WHEN** the table declares one backend serving `ksm` at one URL and another serving `kubelet` at a different URL
- **THEN** every cAdvisor `container_*` query is sent only to the second URL and never to the first

#### Scenario: Node pressure follows the kubelet family

- **WHEN** the table declares one backend serving `ksm` at one URL and another serving `kubelet` at a different URL
- **THEN** every query reading `node_pressure_*` is sent only to the second URL
- **AND** a table that was valid before these queries existed stays valid without an edit

### Requirement: Unmatched zone yields an empty result

When zone restriction leaves no candidate backend — a requested zone that no backend declares — the query SHALL return an empty result rather than an error, and the build SHALL log a Warn naming the family and the unmatched zone values. An empty result under an active selector SHALL be treated as a legitimate empty graph, not a retention miss.

#### Scenario: Unmatched zone yields an empty result, not an error

- **WHEN** a graph request carries `az=zone-z` and no backend declares `zone-z` or is a catch-all
- **THEN** the `ksm` queries return no rows, the response is 200 with an empty element list, and a Warn log names the family and `zone-z`
- **AND** the empty graph is not classified as an outside-retention miss

#### Scenario: Unmatched zone on the node detail route

- **WHEN** a node detail request carries `az=zone-z` and no backend declares `zone-z` or is a catch-all
- **THEN** its queries return no rows without an error, and the route answers as the `node-detail` capability states for an unobserved node

### Requirement: Range queries accept only the node usage queries

A range query SHALL be accepted only for the eight cAdvisor usage queries and the four pressure queries of the `node-pod-usage` capability, SHALL name exactly one non-empty node, and SHALL carry a lookback that is a whole number of seconds and at least one second. A range query for any other query, with an empty node, or with another lookback SHALL fail before any upstream call, so the lookback rendered upstream is never truncated.

#### Scenario: Other query refused

- **WHEN** a range query is issued for the `ALERTS` query
- **THEN** it fails without any upstream request

#### Scenario: Node detail query refused

- **WHEN** a range query is issued for one of the summary queries of the `node-detail` capability
- **THEN** it fails without any upstream request

#### Scenario: Empty node refused

- **WHEN** a range query for a cAdvisor usage query names no node
- **THEN** it fails without any upstream request

#### Scenario: Fractional lookback refused

- **WHEN** a range query for a cAdvisor usage query carries a lookback of 2 minutes and 500 ms
- **THEN** it fails without any upstream request
