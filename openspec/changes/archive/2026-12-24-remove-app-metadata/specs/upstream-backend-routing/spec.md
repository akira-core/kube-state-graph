# Spec Delta

## ADDED Requirements

### Requirement: Optional alerts family

The `alerts` family SHALL be **optional**, and it SHALL be the only optional family: a table serving it on no backend SHALL be accepted. With `alerts` unserved the server SHALL issue no `ALERTS` query and log one Info stating that the alert overlay is disabled.

#### Scenario: Alerts left unserved accepted

- **WHEN** the table declares backends covering all five required families and none declaring `alerts`
- **THEN** validation succeeds

#### Scenario: Unserved alerts issue no query

- **WHEN** no backend serves `alerts`
- **THEN** no `ALERTS` query is issued and one Info log states that the alert overlay is disabled

#### Scenario: Alerts served by a dedicated backend

- **WHEN** the table additionally declares backend `vmalert-a` (`families: [alerts]`, `zones: [zone-a]`)
- **THEN** startup succeeds and every `ALERTS` query for `az=zone-a` is issued only to `vmalert-a`

### Requirement: The retired appmeta family is an unknown family

A routing table naming the family `appmeta`, which earlier releases accepted, SHALL be rejected as any other unknown family is. It SHALL NOT be ignored, so a backend declared only for it cannot stay in a table unnoticed.

#### Scenario: Startup with a table naming appmeta

- **WHEN** the server starts with a table in which any backend declares `appmeta`
- **THEN** validation fails with an error naming the backend and the unknown family `appmeta`, and the process exits non-zero before binding the listener

#### Scenario: Reload of a table naming appmeta

- **WHEN** a running server reloads a table in which a backend declares `appmeta`
- **THEN** the reload is rejected and the previous table keeps serving

## MODIFIED Requirements

### Requirement: Declarative upstream backend table

The server SHALL accept a routing table, written in YAML or JSON in a file whose path is configured by `--backends-file` / `KSG_BACKENDS_FILE`, declaring a list of backends that each carry `name`, `url`, `families`, an optional `zones`, and optional `usernameEnv` / `passwordEnv`. The file SHALL NOT carry a credential value in any field.

#### Scenario: Backend entry fields

- **WHEN** the server reads a backend entry
- **THEN** `name` is a non-empty identifier, unique across the table, and is the backend's identity in logs, metrics, and every ordering rule of this capability
- **AND** `url` is a Prometheus-compatible query endpoint, parseable as an absolute HTTP or HTTPS URL
- **AND** `families` is a non-empty set of query families this backend serves, drawn from the fixed set defined by "Query family classification"
- **AND** `zones` is an optional set of `az` values whose series this backend holds; an omitted or empty set means **every zone** (a catch-all backend)
- **AND** `usernameEnv` / `passwordEnv` optionally name environment variables holding this backend's basic-auth credentials, per "Per-backend credentials sourced from the environment"

#### Scenario: Valid table accepted

- **WHEN** the server starts with a table declaring backend `zone-a` (`families: [ksm, kubelet, servicegraph, probe]`, `zones: [zone-a]`) and backend `netapp-a` (`families: [harvest]`, `zones: [zone-a]`)
- **THEN** startup succeeds, an Info log names both backends and their families, and an Info states that no backend serves `alerts`

#### Scenario: JSON and YAML forms are equivalent

- **WHEN** two servers start, one with the table written as YAML and one with the byte-equivalent JSON
- **THEN** both resolve identical backends for every query

#### Scenario: Credential value in the file rejected

- **WHEN** a backend entry carries a literal `password` or `username` field
- **THEN** validation fails with an error stating that credentials are sourced from the environment only, and the error does not echo the value

### Requirement: Query family classification

Every upstream query the server issues SHALL belong to exactly one of six fixed families through a hardcoded mapping with no configuration surface. The classification table SHALL be exhaustive over the query set by construction: a query with no declared family SHALL be a build-time failure of the repository's own test suite, not a runtime default.

#### Scenario: Family membership

- **WHEN** a server-issued query is classified
- **THEN** `ksm` holds every `kube_*` kube-state-metrics series (pod, node, PVC, Service, EndpointSlice, owner, and controller-annotation families)
- **AND** `kubelet` holds `kubelet_volume_stats_used_bytes` and `kubelet_volume_stats_capacity_bytes`, and the eight cAdvisor queries of the `node-pod-usage` capability. These are the pod-level reads of `container_cpu_usage_seconds_total`, `container_memory_working_set_bytes`, `container_network_receive_bytes_total` and `container_network_transmit_bytes_total`, plus the node root-cgroup reads of the same four series. The node reads are classified under their own logical query names, since one metric backs two queries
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

#### Scenario: Application metadata separable from kube-state-metrics

- **WHEN** the six families are enumerated
- **THEN** they are `ksm`, `kubelet`, `harvest`, `servicegraph`, `probe` and `alerts`, and no operator setting names a metric the server queries

#### Scenario: cAdvisor follows the kubelet family

- **WHEN** the table declares one backend serving `ksm` at one URL and another serving `kubelet` at a different URL
- **THEN** every cAdvisor `container_*` query is sent only to the second URL and never to the first

### Requirement: Caller-declared family for the label query

A **caller-declared** family SHALL be the only exception to deriving the family from the query name, confined to the embedder-facing label query of the `metrics-label-query` capability. It SHALL be validated against the same six names and dispatched through the **unchanged** rules of this capability; it SHALL NOT introduce a second dispatch policy, widen the family set, or make the family of a server-issued query configurable.

#### Scenario: Caller-declared family dispatches through the same rules

- **WHEN** a consumer issues a label query naming an arbitrary metric and declaring family `harvest` with zone `zone-b`, against a table whose Harvest backends are split by zone
- **THEN** the query reaches exactly the Harvest backends the zone rule selects for a server-issued Harvest query under `az=zone-b`, and a backend error fails the call naming that backend
- **AND** the same backend selection by zone, the same identical query string per backend, the same de-duplicating merge, and the same fail-closed behaviour on a backend error apply
- **AND** the caller declares the family because the label query names an arbitrary metric, so no classification table can decide which store holds it

#### Scenario: Server-issued queries keep their derived family

- **WHEN** the graph build issues its own queries
- **THEN** each one's family is still read from the hardcoded classification table, and no caller value can override it

### Requirement: Backend selection by requested availability zone

For a query of family `F` under a request whose `az` dimension carries the value set `A`, the query SHALL be issued to the backends whose `families` contains `F`, restricted, when `F` is a **zone-routed** family (`ksm`, `kubelet`, `harvest`, `alerts`) and `A` is non-empty, to those whose `zones` set is empty (catch-all) **or** intersects `A`. For a family that is not zone-routed (`servicegraph`, `probe`), the `zones` field SHALL be ignored entirely.

#### Scenario: Zone selects a single backend

- **WHEN** backends `zone-a` (`zones: [zone-a]`) and `zone-b` (`zones: [zone-b]`) both serve `ksm`, and a request carries `az=zone-a`
- **THEN** every `ksm` query is issued only to `zone-a`, and the issued query string additionally carries the `az="zone-a"` matcher

#### Scenario: Absent zone fans out to every backend

- **WHEN** the same table serves a request carrying no `az` parameter
- **THEN** every `ksm` query is issued to both `zone-a` and `zone-b`, as an empty `A` applies no restriction

#### Scenario: Multiple zones select the covering subset

- **WHEN** backends `zone-a`, `zone-b` and `zone-c` each declare their own zone, and a request carries `az=zone-a&az=zone-c`
- **THEN** every `ksm` query is issued to `zone-a` and `zone-c` only, carrying the matcher `az=~"zone-a|zone-c"`

#### Scenario: Catch-all backend always selected

- **WHEN** a backend declares no `zones` and a request carries `az=zone-a`
- **THEN** that backend is selected alongside any backend declaring `zone-a`

#### Scenario: Service-graph and probe ignore zones

- **WHEN** a request carries `az=zone-a` and two backends declaring `zones: [zone-a]` and `zones: [zone-b]` both serve `servicegraph`
- **THEN** the three `traces_service_graph_*` queries are issued to BOTH backends, exactly as they would be for a request carrying no `az`
- **AND** every candidate serving `servicegraph` or `probe` is selected regardless of `A`, because narrowing these families by zone would drop edges the loaded topology still needs

### Requirement: Single-backend compatibility mode

When no routing-table file is configured, the server SHALL behave as a table declaring exactly one backend: named `default`, addressed at `--prom-url`, serving **all six** families (the five required plus `alerts`), with no `zones` (a catch-all). When both a routing-table file and `--prom-url` are configured, the file SHALL take precedence and a Warn SHALL be logged stating that `--prom-url` is ignored.

#### Scenario: Implicit table output matches the pre-routing deployment

- **WHEN** no routing-table file is configured
- **THEN** every query is issued to exactly one destination, and every rendered query string, merge result, and serialised response body is byte-identical to the same deployment before backend routing existed, apart from the `data.status` keys the graph-api "Node `status` attribute" requirement adds on every build
- **AND** the added `ALERTS` leg contributes nothing to the body when the store holds no `ALERTS` series

#### Scenario: No table configured behaves as today

- **WHEN** the server starts with `--prom-url=http://vm.example:8428` and no `--backends-file`
- **THEN** every upstream query — including `ALERTS` — is sent to `http://vm.example:8428` and the served response bodies match the pre-change golden files byte for byte when that store holds no `ALERTS` series

#### Scenario: Table overrides prom-url

- **WHEN** the server starts with both `--prom-url` and `--backends-file` set
- **THEN** the file's backends serve every query, and a Warn log states that `--prom-url` is ignored

### Requirement: Embeddable routing configuration surface

The routing file's schema, its parse, its credential resolution, and its hot-reload loop SHALL live in an importable package outside `internal/`, so a Go module embedding the graph engine configures routing with the same code the server runs. `internal/` MAY keep wrappers over that package, but SHALL NOT be the only place a routing table can be produced from a file or the reload behaviour is implemented.

#### Scenario: An embedder parses the operator's routing file

- **WHEN** an external module calls the exported reader with the path of a routing file
- **THEN** it receives the identical validated table the server would build from that file, subject to every validation and credential rule of this capability
- **AND** a file the server would reject is rejected with the same error

#### Scenario: An embedder builds the implicit table without a file

- **WHEN** an external module has a single upstream endpoint and no routing file
- **THEN** an exported helper produces the single-backend compatibility table — one catch-all backend named `default` serving all six families — without touching the filesystem

#### Scenario: An embedder hot-reloads without re-implementing the loop

- **WHEN** an external module arms the exported reload loop against a path and a positive interval
- **THEN** the file is re-read on that interval, an unchanged file is not re-parsed, a file that fails to read/parse/validate leaves the previous table serving, and an accepted file is swapped atomically — the behaviour this capability already requires of the server

#### Scenario: The embedder inherits no telemetry it did not ask for

- **WHEN** an external module arms the reload loop supplying neither a logger nor a metrics recorder
- **THEN** the loop reloads as specified while emitting no log lines and recording no self-metrics

#### Scenario: An embedder wires routing into the graph engine

- **WHEN** an external module constructs the engine facade from a router over a two-backend table
- **THEN** the build dispatches through the routing table, and the request's `az` values select backends exactly as they do in the server

## REMOVED Requirements

### Requirement: Optional alerts and application-metadata families

**Reason**: The `appmeta` family is removed with the metric it carried. "Optional alerts family" states the rule for the family that remains.

**Migration**: Remove `appmeta` from every `families` list before upgrading, and drop any backend that served only it.
