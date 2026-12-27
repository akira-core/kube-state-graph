# Spec Delta

## MODIFIED Requirements

### Requirement: Query family classification

Every upstream query the server issues SHALL belong to exactly one of six fixed families through a hardcoded mapping with no configuration surface. The classification table SHALL be exhaustive over the query set by construction: a query with no declared family SHALL be a build-time failure of the repository's own test suite, not a runtime default.

#### Scenario: Family membership

- **WHEN** a server-issued query is classified
- **THEN** `ksm` holds every `kube_*` kube-state-metrics series (pod, node, PVC, Service, EndpointSlice, owner, controller-label and controller-annotation families)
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
