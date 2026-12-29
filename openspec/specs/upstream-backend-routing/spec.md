# upstream-backend-routing Specification

## Purpose

Dispatches every upstream PromQL call to one or more VictoriaMetrics installations
selected from a reloadable routing table, so an estate whose metrics are split by
availability zone and by metric family (NetApp Harvest in its own installation)
can be served as one graph by one process.

## Requirements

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

### Requirement: Routing table validation

Validation SHALL reject a table that is empty, declares a duplicate `name`, declares an unparseable or non-HTTP(S) `url`, declares an unknown family, declares an empty `families` set, or leaves any one of the **required** query families (`ksm`, `kubelet`, `harvest`, `servicegraph`, `probe`) served by **no** backend. A rejected table SHALL NOT be applied.

#### Scenario: Malformed table rejected

- **WHEN** the table is empty, or a backend declares an unparseable or non-HTTP(S) `url`, an unknown family, or an empty `families` set
- **THEN** validation fails and the table is not applied

#### Scenario: Duplicate backend name rejected

- **WHEN** the table declares two backends both named `zone-a`
- **THEN** validation fails with an error naming `zone-a`, and the process exits non-zero before binding the listener

#### Scenario: Family left unserved rejected

- **WHEN** the table declares backends covering `ksm`, `kubelet`, `servicegraph` and `probe` but no backend declaring `harvest`
- **THEN** validation fails with an error naming the `harvest` family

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

### Requirement: Zone routing composes with request matchers

Backend selection SHALL be composed **with**, never instead of, the request-scoped PromQL matchers: an `az` value that selects a backend SHALL still be rendered as a label matcher on every query that accepts it. The `harvest` family is zone-routed but SHALL accept NO `az` matcher, so for it backend selection is the only effect of the `az` dimension.

#### Scenario: Harvest routed by zone like kube-state-metrics

- **WHEN** backends `netapp-a` (`families: [harvest]`, `zones: [zone-a]`) and `netapp-b` (`families: [harvest]`, `zones: [zone-b]`) are declared and a request carries `az=zone-b`
- **THEN** every Harvest query is issued only to `netapp-b`, as the bare unfiltered query string — no `az` matcher is rendered (see the `netapp-storage-graph` capability)

#### Scenario: Zone-routability is declared per family

- **WHEN** the server decides whether a family is zone-routed
- **THEN** it reads a property of the family declared alongside the matcher table and pinned by the same exhaustiveness test
- **AND** it never infers zone-routability from whether the family renders an `az` matcher

### Requirement: Unmatched zone yields an empty result

When zone restriction leaves no candidate backend — a requested zone that no backend declares — the query SHALL return an empty result rather than an error, and the build SHALL log a Warn naming the family and the unmatched zone values. An empty result under an active selector SHALL be treated as a legitimate empty graph, not a retention miss.

#### Scenario: Unmatched zone yields an empty result, not an error

- **WHEN** a graph request carries `az=zone-z` and no backend declares `zone-z` or is a catch-all
- **THEN** the `ksm` queries return no rows, the response is 200 with an empty element list, and a Warn log names the family and `zone-z`
- **AND** the empty graph is not classified as an outside-retention miss

#### Scenario: Unmatched zone on the node detail route

- **WHEN** a node detail request carries `az=zone-z` and no backend declares `zone-z` or is a catch-all
- **THEN** its queries return no rows without an error, and the route answers as the `node-detail` capability states for an unobserved node

### Requirement: Deterministic fan-out merge

When a query is issued to more than one backend, the results SHALL be merged into a single result set by concatenating each backend's returned series in ascending backend-`name` order. The merged result SHALL be a pure function of the value sets returned by the selected backends, so two requests differing only in parameter order or in backend response arrival order produce byte-identical response bodies.

#### Scenario: Disjoint backends concatenate

- **WHEN** backend `zone-a` returns two series and backend `zone-b` returns three, with no label set in common
- **THEN** the merged result carries all five series, `zone-a`'s first

#### Scenario: Response order independent of backend latency

- **WHEN** the same request is served twice and the two backends respond in opposite orders
- **THEN** both responses are byte-identical

### Requirement: Fan-out merge de-duplicates identical series

A series whose label set is byte-identical to one already contributed by an earlier backend in merge order SHALL be **dropped**, so a series present in two backends contributes exactly once and the surviving copy is the one from the lexically-smallest backend name. "Duplicate last-seen rows keep the latest" states the one exception. A dropped copy carrying a different sample value SHALL be logged at Debug and counted, and SHALL NOT fail the build.

#### Scenario: Duplicate series contributes once

- **WHEN** backends `zone-a` and `zone-b` both return a series with an identical label set
- **THEN** the merged result carries exactly one copy of it, the one returned by `zone-a`

#### Scenario: Duplicate service-graph series does not double a rate

- **WHEN** the same `traces_service_graph_request_total` series is returned by two backends serving the `servicegraph` family
- **THEN** the resulting edge's `data.metrics.rate` is the single-backend value, not twice it
- **AND** de-duplication is required for correctness, since values summed across contributing series — notably service-graph request rates and error numerators — would otherwise be multiplied by the number of backends holding the series

#### Scenario: Colliding sample values

- **WHEN** the dropped copy of a duplicate series carries a different sample value from the kept one
- **THEN** the collision is logged at Debug and counted, and the build does not fail

### Requirement: Backend failure fails the query it was issued for

When a query is issued to several backends and any one of them returns an error, the query SHALL fail with an error naming the failing backend; a partial result SHALL NOT be silently returned in its place. Legs the builder already treats as optional (those that log-and-continue on query error) SHALL keep that behaviour: a backend failure on such a leg degrades that leg only, exactly as any upstream error does.

#### Scenario: Required leg fails when one backend errors

- **WHEN** a request fans a `kube_pod_info` query out to two backends and one refuses the connection
- **THEN** the build fails and the returned error names the failing backend

#### Scenario: Optional leg degrades when one backend errors

- **WHEN** a request fans a `kubelet_volume_stats_used_bytes` query out to two backends and one returns an error
- **THEN** the build completes without kubelet usage for that leg and logs the failure naming the backend

#### Scenario: Failing backend never appears as a partial graph

- **WHEN** the backend holding `zone-b` is unreachable and a request carries no `az`
- **THEN** the request fails rather than returning a graph containing only `zone-a`
- **AND** this matters because a missing zone removes pods and the connectivity prune then removes the nodes, claims, and edges that hung off them, so a degraded fan-out would render as a smaller but plausible graph with no signal

### Requirement: Hot reload of the routing table

When a routing-table file is configured and `--backends-reload-interval` is positive, the server SHALL re-read the file on that interval and, when its parsed content differs from the live table, validate it and **atomically** replace the live table. A file that fails to read, parse, or validate SHALL be rejected **wholesale**, and a partially applied table SHALL never be observable. The content the reload compares against SHALL be the exact bytes the live table was parsed from — never a second read of the file — so a change written between the startup read and the first reload is applied rather than mistaken for the live content. An embedder that cannot supply those bytes SHALL get one re-parse and swap on the first reload instead.

#### Scenario: New backend picked up without restart

- **WHEN** the mounted file is updated to add a backend for `zone-c` and the reload interval elapses
- **THEN** the next request carrying `az=zone-c` is dispatched to it, with no process restart

#### Scenario: Invalid file leaves the live table serving

- **WHEN** the mounted file is replaced with unparseable content and the reload interval elapses
- **THEN** requests continue to be dispatched by the previous table, an Error log names the parse failure, and the reload-failure counter increments

#### Scenario: Any rejected reload keeps the live table

- **WHEN** a reloaded file fails to read, parse, or validate
- **THEN** the previous table keeps serving unchanged, an Error log names the reason, and the reload-failure counter increments

#### Scenario: Reload disabled

- **WHEN** the server starts with a reload interval of zero and the file is subsequently changed
- **THEN** the live table is unchanged and no reload is attempted
- **AND** the table read at startup serves for the process lifetime

#### Scenario: Reload covers every backend field

- **WHEN** an accepted reload changes backend membership, URLs, families, zones, or credential-variable names
- **THEN** each change takes effect in the new live table

#### Scenario: Retired backend's connections released

- **WHEN** a reload removes a backend from the table
- **THEN** the idle connections held for that backend's URL are closed

#### Scenario: A change made right after startup is applied

- **WHEN** the routing file is rewritten after the server parsed it at startup but before the reload loop first runs
- **THEN** the first reload applies the new content, because the digest it compares against is that of the bytes the startup table was parsed from

### Requirement: In-flight builds observe one routing table

A build in flight SHALL observe one consistent routing table for its whole duration; a reload SHALL NOT change which backends a single build's queries are dispatched to part-way through.

#### Scenario: Reload does not disturb an in-flight build

- **WHEN** a reload swaps the table while a `/v1/graph` build is running
- **THEN** every query of that build is dispatched by the table that was live when the build started

### Requirement: Per-backend credentials sourced from the environment

A backend MAY name the environment variables holding its HTTP Basic Auth pair via `usernameEnv` and `passwordEnv`. The **values** SHALL be read from the process environment and SHALL NOT appear in the routing file, in any CLI flag, log line, trace span attribute, metric label, error message, or HTTP response body. Credentials SHALL be attached only to requests addressed to that backend's own scheme AND host.

#### Scenario: Per-backend credentials applied

- **WHEN** backend `zone-a` declares `usernameEnv: KSG_PROM_USERNAME_A` / `passwordEnv: KSG_PROM_PASSWORD_A` and both variables are set
- **THEN** every request to `zone-a`'s URL carries `Authorization: Basic` for that pair, and requests to other backends do not

#### Scenario: Cross-host redirect carries no credentials

- **WHEN** a request to a backend with credentials is redirected to a different host
- **THEN** the redirected request carries no `Authorization` header

#### Scenario: Same-host scheme downgrade carries no credentials

- **WHEN** a request to an `https` backend with credentials is redirected to `http` on the same host
- **THEN** the redirected request carries no `Authorization` header

#### Scenario: Credential rotation

- **WHEN** an operator rotates a credential **value** in the environment
- **THEN** the new value takes effect only after a process restart, while the variable **names** are reloadable

#### Scenario: Credentials never logged

- **WHEN** the server runs at `debug` level with per-backend credentials configured and a backend query fails
- **THEN** no log line, span attribute, or error string contains either credential value, while the backend name and variable names may appear

### Requirement: Credential variable declarations are validated

Validation SHALL reject a backend that names exactly one of `usernameEnv` / `passwordEnv`, and SHALL reject a backend naming a variable that is unset or empty in the process environment, because a silently unauthenticated upstream call is a worse outcome than a failed load.

#### Scenario: Half-declared pair rejected

- **WHEN** a backend declares `usernameEnv` but no `passwordEnv`
- **THEN** validation fails with an error naming the backend and both fields, without echoing any value

#### Scenario: Named variable unset rejected

- **WHEN** a backend declares `usernameEnv: KSG_PROM_USERNAME_A` and that variable is unset in the process environment
- **THEN** validation fails with an error naming the backend and the variable
- **AND** a variable that is set but empty is rejected the same way

### Requirement: Global credential fallback

A backend naming neither credential variable SHALL fall back to the global `KSG_PROM_USERNAME` / `KSG_PROM_PASSWORD` pair when that pair is configured, and SHALL otherwise issue unauthenticated requests.

#### Scenario: Global pair used as fallback

- **WHEN** a backend names neither variable and `KSG_PROM_USERNAME` / `KSG_PROM_PASSWORD` are set
- **THEN** requests to that backend carry the global credentials

#### Scenario: No credentials anywhere

- **WHEN** a backend names neither variable and the global pair is not configured
- **THEN** requests to that backend are unauthenticated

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

### Requirement: Multi-backend readiness and retention probes

The readiness probe SHALL probe **every** backend declared in the live table and SHALL report ready only when all of them answer successfully. Its failure body SHALL name the backends that did not answer. The probe query SHALL be `count(up)`, which answers one series per backend whatever the number of scrape targets, and which is empty exactly when `up` is. Concurrent readiness probes SHALL share one probe of each backend, and a completed outcome MAY be reused for at most 1 second (see the query cache's "Probes bypass the cache").

#### Scenario: One unreachable backend makes the server not ready

- **WHEN** two backends are declared and one refuses connections
- **THEN** the readiness probe returns not-ready and its body names the refusing backend

#### Scenario: Probe cost independent of scrape targets

- **WHEN** a backend scrapes 10,000 targets
- **THEN** its readiness probe answer carries one series, not 10,000

### Requirement: Retention probe requires every probe backend

The outside-retention classification's `up{}` probe SHALL regard the upstream as healthy only when every backend serving the `probe` family answers. When any of them fails to answer, the classification SHALL be skipped, so an empty graph is reported as an empty graph, never as a retention miss.

#### Scenario: Retention classification skipped when a backend is down

- **WHEN** a build loads no topology and one backend serving the `probe` family is unreachable
- **THEN** the response is an empty graph rather than an outside-retention error

### Requirement: Routing observability

The server SHALL expose self-metrics describing the live routing table and per-backend query outcomes — at minimum a gauge of the number of backends in the live table, a counter of routing-table reload attempts labelled by result, and a counter of upstream query failures labelled by backend. Every per-backend series SHALL follow the live table: a reload that removes a backend SHALL remove that backend's in-flight gauge and slot-wait histogram series, and a query still in flight on the removed backend SHALL NOT recreate them. The client span for every upstream query SHALL carry the backend name as an attribute.

#### Scenario: Backend gauge reflects the live table

- **WHEN** a reload changes the table from two backends to three
- **THEN** the backend-count gauge reads 3 after the reload

#### Scenario: Reload result counted

- **WHEN** one reload succeeds and a later one is rejected as invalid
- **THEN** the reload counter carries one increment for the success result and one for the failure result

#### Scenario: Span names the backend

- **WHEN** a query is issued to backend `zone-b` with tracing enabled
- **THEN** the emitted client span carries an attribute identifying `zone-b`

#### Scenario: Removed backend's limiter series disappear

- **WHEN** a reload removes backend `zone-c` while one of its queries is still in flight
- **THEN** after the reload no `kube_state_graph_upstream_inflight` or `kube_state_graph_upstream_slot_wait_seconds` series is labelled `zone-c`, including after that query completes

### Requirement: Existing upstream query metrics keep their labels

The existing `kube_state_graph_upstream_query_duration_seconds` and `kube_state_graph_upstream_query_failures_total` metrics SHALL keep their current label sets, because a new label on an existing self-metric is a contract change; per-backend detail SHALL be carried by the new routing metrics instead.

#### Scenario: Existing query metrics keep their labels

- **WHEN** a client scrapes `/metrics` with several backends configured
- **THEN** `kube_state_graph_upstream_query_duration_seconds` and `kube_state_graph_upstream_query_failures_total` carry exactly the labels they carried before backend routing existed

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

### Requirement: Query layer stays free of file I/O

The package holding the routing table and the router SHALL remain free of file I/O and of any configuration-file parser, so a module that builds its table in code inherits neither.

#### Scenario: Importing the query layer alone pulls in no parser

- **WHEN** a module imports the package holding the routing table and router but not the configuration package
- **THEN** its build graph gains no configuration-file parser and no file I/O from this capability

### Requirement: Per-backend-store concurrency limit

The server SHALL bound the number of upstream queries in flight to each backend store to `--upstream-max-concurrency` / `KSG_UPSTREAM_MAX_CONCURRENCY` (default 32), a store being identified by URL and credential identity. The bound SHALL be process-wide and SHALL survive a routing-table reload for every store whose identity the reload kept. A value of `0` SHALL disable the bound.

#### Scenario: Excess queries wait rather than overflow upstream

- **WHEN** the limit is 32 and three concurrent builds together issue 120 queries to one store
- **THEN** at no instant are more than 32 of those queries in flight to that store, and every query completes once slots free up

#### Scenario: Bound shared by every consumer

- **WHEN** concurrent builds, storage builds, and label queries reach the same store
- **THEN** they all draw from that store's one process-wide bound

#### Scenario: Bound survives a reload

- **WHEN** a routing-table reload keeps a store's URL and credential identity
- **THEN** that store's bound survives the reload

#### Scenario: Two backends naming one store share its bound

- **WHEN** backends `ksm` and `harvest` in the routing table name the same URL and credentials and the limit is 32
- **THEN** the queries to both together never exceed 32 in flight

#### Scenario: Limit disabled

- **WHEN** the server starts with `--upstream-max-concurrency=0`
- **THEN** queries are issued with no in-process bound, as before this requirement

### Requirement: Waiting for a concurrency slot

A query that finds its store saturated SHALL wait for a slot until its own context ends, and slots SHALL be granted to the waiters of one store in arrival order. Waiting SHALL introduce no new error reason: a wait ended by the build deadline or by client cancellation SHALL surface through the existing timeout mapping or cancellation handling.

#### Scenario: Deadline expires while waiting

- **WHEN** a build's deadline expires while one of its queries is still waiting for a slot
- **THEN** the build fails with `504` and `reason: "timeout"`, through the existing timeout mapping

#### Scenario: Client cancels while waiting

- **WHEN** the client cancels a request while one of its queries is waiting for a slot
- **THEN** the wait ends and the request surfaces through the existing cancellation handling, with no new error reason

#### Scenario: Slots granted in arrival order

- **WHEN** several queries wait for a slot on the same store
- **THEN** slots are granted to them in the order they began waiting

### Requirement: Concurrency slots are per store and only for upstream calls

The limit SHALL apply per backend: a fan-out instant query SHALL acquire one slot on each store it reaches, independently, and a range query SHALL acquire one slot per selected backend, as "Range queries take a concurrency slot" states. A saturated store SHALL NOT delay queries to a different store. A cache hit or a coalesced wait SHALL NOT hold a slot, and the readiness probe and the outside-retention `up{}` probe SHALL bypass the limit.

#### Scenario: One saturated store does not stall another

- **WHEN** store `zone-a` is saturated and a build issues a query routed only to `zone-b`
- **THEN** the `zone-b` query is issued without waiting on `zone-a`

#### Scenario: Fan-out acquires one slot per store

- **WHEN** an instant query fans out to two stores
- **THEN** it acquires one slot on each store, independently of the other

#### Scenario: Range fan-out acquires one slot per backend

- **WHEN** a range query is routed to two backends that name the same store
- **THEN** it acquires two slots on that store, one per backend

#### Scenario: Cache hits hold no slot

- **WHEN** a query is answered from the query-result cache or by waiting on a coalesced identical miss
- **THEN** it holds no concurrency slot

#### Scenario: Readiness is not queued behind builds

- **WHEN** a store is saturated by builds
- **THEN** the readiness probe to that store is issued immediately
- **AND** the outside-retention `up{}` probe likewise bypasses the limit

### Requirement: Concurrency limit observability

The server SHALL expose, per backend store, a gauge of queries currently in flight and a histogram of the time a query waited for a slot, labelled by the backend name the query was routed through. These SHALL be new metric names; the existing `kube_state_graph_upstream_query_*` metrics SHALL keep their label sets. The emitted client span for a query SHALL carry the slot wait duration as an attribute when the query waited.

#### Scenario: Waiting is visible

- **WHEN** queries wait for slots on backend `zone-a`
- **THEN** the slot-wait histogram labelled `zone-a` records non-zero observations

### Requirement: Embedded engine enables limit, cache and alignment by default

A Go module embedding the engine through its public constructors SHALL get the per-backend-store concurrency limit, the query-result cache (`upstream-query-cache` capability) and end-time alignment ("Time-window passthrough" in the `graph-api` capability) with the server's default values, without supplying any option. Each feature SHALL be disableable independently through an explicit option, and the low-level build constructor SHALL remain unguarded and unaligned.

#### Scenario: Defaults per public constructor

- **WHEN** an embedder uses the public constructors without options
- **THEN** constructing a router over a routing table with no options applies the default concurrency limit and cache
- **AND** constructing the convenience engine applies the default end-time alignment, and when it is handed a plain querier rather than a router it wraps that querier in the same limit and cache
- **AND** the default values are exported, and the server's own defaults are those exported values

#### Scenario: Engine handed a router

- **WHEN** the convenience engine is constructed over a router
- **THEN** the router's own limit and cache configuration govern, and the router's zone routing remains intact

#### Scenario: Low-level build constructor stays unguarded

- **WHEN** an embedder builds through the low-level build constructor
- **THEN** its queries pass through no concurrency limit or cache and `end` is not aligned

#### Scenario: Embedder with a single URL gets the defaults

- **WHEN** an external module builds a single-backend table, constructs a router with no options, and builds a graph through the convenience engine with zero-valued engine options
- **THEN** its queries are bounded at the default limit per store, repeated identical queries are served from the cache, and `end` is aligned to the default grid

#### Scenario: Embedder passes a plain client

- **WHEN** an external module constructs the convenience engine directly over a single-store client with zero-valued engine options
- **THEN** the default limit and cache apply to that client

#### Scenario: Embedder opts out

- **WHEN** an external module disables the limit, the cache and alignment through their explicit options
- **THEN** its builds issue every query upstream with no in-process bound and evaluate at the caller's verbatim `end`

#### Scenario: Server and library defaults agree

- **WHEN** the server starts with no concurrency, cache or alignment flags
- **THEN** its effective limit, cache budget, TTL and grid equal the exported library defaults

#### Scenario: Negative cache lifetime disables the cache

- **WHEN** an external module constructs the convenience engine over a plain querier with a negative cache lifetime and leaves the cache budget at zero
- **THEN** a build repeated at the same instant issues every query upstream again
- **AND** the concurrency limit and the alignment still apply

### Requirement: Upstream endpoint URLs are rendered with userinfo redacted

Wherever the server renders an upstream endpoint URL for humans — `--prom-url` / `KSG_PROM_URL` and each routing-file backend `url` in startup and reload log lines, in the rendered form of a backend or table, and in a configuration or validation error — it SHALL render the URL with any userinfo password replaced (`url.URL.Redacted()`), and SHALL NOT echo a URL that cannot be parsed into a host-bearing form. The URL used to dial the backend SHALL be unchanged.

#### Scenario: Prom URL with userinfo in the startup log

- **WHEN** the server starts with `--prom-url=http://ksg:s3cret@vm.example:8428` and no `--backends-file`
- **THEN** every startup log line naming the endpoint carries `http://ksg:xxxxx@vm.example:8428` and none contains `s3cret`
- **AND** upstream requests still go to `vm.example:8428`

#### Scenario: Routing-file URL with userinfo in the table rendering

- **WHEN** a routing file declares a backend `url: http://ksg:s3cret@vm-a:8428` and the table is logged at startup or after a reload
- **THEN** the backend renders as `url=http://ksg:xxxxx@vm-a:8428` and the log contains no `s3cret`

#### Scenario: Invalid URL errors do not echo the input

- **WHEN** `--prom-url` or a routing-file `url` carries a password and is rejected as invalid (unparseable, opaque, hostless — including `http:/user:pass@host`, which keeps the credentials in the path — or with an unsupported scheme)
- **THEN** the startup or reload error names the setting or backend and contains no password from the input

### Requirement: Upstream evaluation timeout follows the caller's deadline

Every upstream instant or range query issued under a context that carries a deadline SHALL send the upstream API's `timeout` parameter, set to the time remaining before that deadline less a 500 ms margin, truncated to whole seconds. When less than one whole second would remain the parameter SHALL be omitted and the context deadline alone SHALL bound the query. A coalesced shared query SHALL derive it from the shared query's own deadline. No per-request share of a store's concurrency slots SHALL be imposed.

#### Scenario: Build deadline reaches the store

- **WHEN** a query is issued with 14.9 s left before its build deadline
- **THEN** the upstream request carries `timeout=14s`

#### Scenario: No deadline, no parameter

- **WHEN** a query is issued under a context with no deadline
- **THEN** the upstream request carries no `timeout` parameter

#### Scenario: Too little time left

- **WHEN** a query is issued with 1.2 s left before its deadline
- **THEN** the upstream request carries no `timeout` parameter

#### Scenario: Range query carries the timeout

- **WHEN** a range query is issued with 9.7 s left before its context deadline
- **THEN** the upstream range request carries `timeout=9s`

### Requirement: Upstream response size bound

Every upstream response body SHALL be bounded by `--upstream-max-response-bytes` / `KSG_UPSTREAM_MAX_RESPONSE_BYTES` (default 536870912, 512 MiB); `0` SHALL disable the bound and a negative value SHALL be a configuration error. A response whose declared length exceeds the bound SHALL be refused without reading its body, and a body that grows past it SHALL fail when the bound is crossed, never be truncated into a shorter result. Exceeding the bound SHALL be an upstream query error like any other: a required leg fails closed, an optional leg degrades, and nothing is cached. An embedder's client SHALL apply the same default unless it opts out.

#### Scenario: Oversized response fails the query

- **WHEN** the bound is 1 MiB and a backend answers a required query with a 2 MiB body
- **THEN** the query fails as an upstream error naming the backend and no result is cached

#### Scenario: Bound disabled

- **WHEN** the server starts with `--upstream-max-response-bytes=0`
- **THEN** no response body is bounded

### Requirement: Routed range query

The query layer SHALL offer a range query to Go consumers. It returns a series of points between a start and an end at a fixed step for one classified query, and SHALL leave the existing instant query interfaces unchanged. Backends SHALL be selected by the query's own family and the request's `az`, under the same rules as an instant query, and every selected backend SHALL receive the identical query string and range.

#### Scenario: Range query reaches the kubelet store

- **WHEN** the table declares backend `zone-a` serving `ksm` and `kubelet` with `zones: [zone-a]` and backend `zone-b` serving the same families with `zones: [zone-b]`
- **AND** a range query for a cAdvisor series is issued with `az=zone-a`
- **THEN** it is sent only to `zone-a`

#### Scenario: Existing instant interface unchanged

- **WHEN** a consumer that never calls the range query uses the engine
- **THEN** it observes byte-identical behaviour and unchanged method signatures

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

### Requirement: Range query parameters are passed through

The range query SHALL send the caller's start, end and step to every selected backend unchanged. It SHALL NOT align, round or default them, and SHALL reject a zero start, a zero end, an end not after its start, or a step below one second before any upstream call.

#### Scenario: Step is passed verbatim

- **WHEN** a range query is issued with start 11:00:00, end 12:00:00 and step 60 s
- **THEN** every selected backend receives exactly that start, end and step

#### Scenario: Invalid range is refused locally

- **WHEN** a range query is issued with a zero step
- **THEN** it fails without any upstream request

### Requirement: Range query degradation follows the instant rules

A range query SHALL fail with an error naming the failing backend when any selected backend errors, and SHALL NOT return a partial result. When zone restriction leaves no candidate backend, the range query SHALL return an empty result rather than an error and SHALL log a Warn naming the family and the unmatched zone values.

#### Scenario: One backend fails

- **WHEN** a range query fans out to two backends and one returns an error
- **THEN** the query fails with an error naming that backend

#### Scenario: Unmatched zone

- **WHEN** a range query is issued with an `az` value that no backend serving `kubelet` declares, and none of them is a catch-all
- **THEN** it returns an empty result and no error
- **AND** a Warn log names the family and the zone

### Requirement: Range fan-out merge is first-wins per series

When a range query reaches several backends, series SHALL be identified by their label set with the metric name removed. A series returned by more than one backend SHALL contribute exactly one stream, the one from the lexically-smallest backend name, and its points SHALL NOT be merged with another backend's. Distinct series SHALL be concatenated in ascending backend-name order.

#### Scenario: Duplicate series across backends

- **WHEN** backends `a` and `b` both return a series with the same label set, `a` with points at t1 and t2 and `b` with points at t1, t2 and t3
- **THEN** the merged result holds that series once, with `a`'s points t1 and t2 only

#### Scenario: Distinct series are concatenated

- **WHEN** backends `a` and `b` return series with different label sets
- **THEN** the merged result holds both, `a`'s first

#### Scenario: Metric name does not split a series

- **WHEN** backend `a` returns a series without `__name__` and backend `b` returns the same labels with `__name__`
- **THEN** the merged result holds one stream, `a`'s

### Requirement: Range merge reports disagreeing duplicates

A dropped duplicate stream whose points differ from the kept stream's SHALL be logged at Debug with the number of disagreeing streams, and SHALL NOT fail the query.

#### Scenario: Disagreeing duplicate is dropped and logged

- **WHEN** backends `a` and `b` return the same label set with different point values
- **THEN** the merged result holds `a`'s stream, the query succeeds, and a Debug log counts one disagreeing stream

### Requirement: Range queries take a concurrency slot

A range query SHALL acquire one concurrency slot per selected backend, on that backend's store guard, under the same limit, wait order and slot metrics as an instant query. Backends that name the same store SHALL each take a slot, since range queries are not coalesced. A store that cannot answer range queries SHALL fail the query with an error rather than being skipped.

#### Scenario: Range query waits on a saturated store

- **WHEN** a store's concurrency limit is fully held and a range query is routed to it
- **THEN** the range query waits for a slot until its context ends

#### Scenario: Two backends naming one store

- **WHEN** two selected backends name the same store and a range query is routed to both
- **THEN** two upstream range requests are sent and the store's guard grants two slots

#### Scenario: Client without range support

- **WHEN** a consumer-supplied client factory yields a client that cannot issue range queries
- **THEN** a range query routed to it fails with an error naming the backend

### Requirement: Range query self-metrics reuse the query name

A range query's upstream duration and failure observations SHALL be recorded on the existing per-query self-metrics under the classified query's fixed name. No existing self-metric SHALL gain a label.

#### Scenario: Range failure counted under the query name

- **WHEN** a range query for the cAdvisor CPU series fails upstream
- **THEN** `kube_state_graph_upstream_query_failures_total` increments under that query's fixed name

### Requirement: Range queries record series counts and backend failures

Each backend request of a range query that succeeds SHALL observe the number of series in that backend's matrix on `kube_state_graph_upstream_query_result_series` under the query's fixed name, and a backend request that fails SHALL observe nothing, whatever the other backends of the fan-out returned. A range leg's backend error, other than a cancellation caused by a sibling leg's failure, SHALL increment `kube_state_graph_backend_query_failures_total` for that backend.

#### Scenario: Series count observed per backend

- **WHEN** a range query reaches backend `zone-a`, which returns three series
- **THEN** `kube_state_graph_upstream_query_result_series` gains one observation of 3 under the query's fixed name

#### Scenario: Backend failure counted

- **WHEN** a range query fails on backend `zone-b`
- **THEN** `kube_state_graph_backend_query_failures_total{backend="zone-b"}` increments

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

As an exception to the fan-out merge, a `kubelet` query of the `node-detail` capability SHALL take the whole answer of the first selected backend by name that counted a step, or for the node's own pressure returned a row. It SHALL NOT merge rows, because a sum is only meaningful beside the divisor of the same store. A raw counter alone is not an answer. The node-capacity query SHALL merge as any instant query does.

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

A store that observed no step SHALL NOT answer, except for the node's own pressure, which any store holding the node's pressure series answers. A store that holds none of the series a query sums SHALL NOT answer for pod usage and for pod or container pressure. For node usage and for figures under pressure it MAY still answer, and the figures it lacks are then unknown.

#### Scenario: Store without pod usage

- **WHEN** store `a` holds only the node's root-cgroup series and store `b` holds the node's and its pods' series
- **THEN** every pod's `usage` is the one store `b` gives

### Requirement: Rejected queries are retried

An upstream query that its store answers with `429 Too Many Requests` SHALL be sent again to that store until it is answered otherwise, at most `--upstream-max-retries` / `KSG_UPSTREAM_MAX_RETRIES` times (default 2). A value of `0` SHALL disable the retries. This SHALL hold for instant and range queries alike. No other failure SHALL be retried, and neither SHALL the readiness and outside-retention probes.

#### Scenario: Store is full for a short time

- **WHEN** a store rejects a query with `429` after 10 seconds, accepts it the second time, and the caller's context allows 60 seconds
- **THEN** the caller receives the result and no error

#### Scenario: Store stays full

- **WHEN** a store answers a required query with `429` three times and the default applies
- **THEN** no fourth request is sent and the build fails as it does for any other upstream error

#### Scenario: Store fails otherwise

- **WHEN** a store answers a query with `503`
- **THEN** the query is not sent again

#### Scenario: Retries disabled

- **WHEN** the server starts with `--upstream-max-retries=0` and a store answers a query with `429`
- **THEN** the query is sent once

### Requirement: A retry needs time to succeed

A retry SHALL be preceded by a random pause, whose bound grows with each retry of the same query, up to 4 seconds. It SHALL be sent only when the deadline of the caller that waits for it leaves more time than the rejected attempt took plus that pause. Otherwise the query SHALL fail at once with the rejection. A query without a deadline SHALL be retried up to the bound. A pause SHALL end when the caller's context ends.

#### Scenario: Not enough time is left

- **WHEN** a query is rejected after 10 seconds and its build deadline is 5 seconds away
- **THEN** it is not sent again, and the rejection is reported without waiting for the deadline

#### Scenario: Client leaves during the pause

- **WHEN** the client cancels the request while its query waits to be sent again
- **THEN** the wait ends, no further request is sent, and the request surfaces as cancelled

### Requirement: Retries of optional reads leave time for the request

The retries of a query whose failure the request survives SHALL take at most a third of the time that was left when the query was first rejected. When they have not succeeded by then, the request SHALL go on as it does after a rejection without retries.

#### Scenario: Rejected after a queue

- **WHEN** an optional query of a graph build is rejected after 10 seconds and the build deadline is 5 seconds away
- **THEN** the build completes without its data instead of ending with `504`

#### Scenario: Accepted but slow

- **WHEN** an optional query is rejected at once, the build has 15 seconds, and the store needs 20 seconds to answer the retry
- **THEN** the retry is given up after about 5 seconds and the build completes without its data

#### Scenario: Time for one retry

- **WHEN** an optional query is rejected after 10 seconds, the caller's context allows 60 seconds, and the store answers the retry within a second
- **THEN** the result carries its data

### Requirement: A paused query holds no concurrency slot

A query SHALL hold its store's concurrency slot for each attempt and SHALL NOT hold it between attempts.

#### Scenario: One slot, two queries

- **WHEN** the limit is 1, two queries want the same store, and the store rejects the first with `429`
- **THEN** the second is sent while the first waits to be sent again

### Requirement: Retries are observable

The server SHALL count every query sent again in `kube_state_graph_upstream_retries_total`, labelled by backend and visible at zero for every backend of the live routing table. A reload that removes a backend SHALL remove its series. Each attempt SHALL record its own duration observation, and its own failure when it fails, under the query's existing name. A retry SHALL be logged with the query name and the backend, without the query text or the upstream address.

#### Scenario: One retry succeeds

- **WHEN** a query to backend `zone-a` is rejected once with `429` and then succeeds
- **THEN** `kube_state_graph_upstream_retries_total{backend="zone-a"}` rises by one
- **AND** `kube_state_graph_upstream_query_duration_seconds` records two observations and `kube_state_graph_upstream_query_failures_total` rises by one

### Requirement: Embedders control the retries

The in-process engine SHALL retry by default with the server's bound, for a router and for a single querier alike, and SHALL let the embedder change the bound or disable the retries. The deadline of the caller's context SHALL be the only deadline considered.

#### Scenario: Engine over a single querier

- **WHEN** an embedder constructs the engine from a plain querier without setting the option, and the querier's error for a query wraps a `429`
- **THEN** the query is sent again up to two times

### Requirement: Instant answers are decoded in one pass

The query layer SHALL decode the rows of a successful instant vector answer in one pass over the response body, storing each distinct label name and label value of that answer once. The outcome of the query — samples and their order, label sets, timestamps, values, warnings and error — SHALL equal the one the Prometheus client library produces for the same answer.

#### Scenario: Large vector answer

- **WHEN** a store answers an instant query with 50000 rows
- **THEN** the query returns the same samples, in the same order, as the client library decodes from that body
- **AND** a label value carried by many rows is stored once

#### Scenario: Warnings beside the rows

- **WHEN** a store answers with rows and a `warnings` list
- **THEN** the rows are returned and the warnings are logged

#### Scenario: Label strings do not keep the body alive

- **WHEN** a decoded result stays in the query-result cache
- **THEN** it holds copies of its label strings and no reference to the response body

### Requirement: Decoding does not change the request

The upstream request, its GET fallback, its credentials, its trace span, its evaluation timeout and its response size bound SHALL NOT depend on how the answer is decoded.

#### Scenario: Oversized answer keeps its error

- **WHEN** a body grows past the response size bound
- **THEN** the query fails with the size bound's own error

#### Scenario: GET fallback

- **WHEN** a store answers the POST request with `405` and the GET request with rows
- **THEN** the rows are returned and exactly those two requests were sent

### Requirement: Other answers are read by the client library from the same body

An answer that the one-pass decoder does not recognise completely SHALL be handed to the Prometheus client library with the body already received, and SHALL NOT cause a second upstream request. An answer too short to gain from the one-pass decoder MAY be read by the library as well.

#### Scenario: Rejected query keeps its error type

- **WHEN** a store answers `400` with `errorType` `bad_data`
- **THEN** the query fails with the client library's error of that type and one request was sent

#### Scenario: Truncated body fails

- **WHEN** a `200` answer ends in the middle of a row
- **THEN** the query fails with the client library's decoding error, no partial result is returned, and one request was sent

#### Scenario: Rows the decoder does not recognise

- **WHEN** a `200` answer is not a vector, or a row holds a histogram, a null, a repeated or unknown member, invalid UTF-8, or a timestamp or value the library rejects
- **THEN** the query's outcome is the client library's for that body and one request was sent

### Requirement: Duplicate last-seen rows keep the latest

For `ALERTS` and `kube_pod_container_info`, whose sample value is a last-sample timestamp, the copy of a duplicate series with the greatest value SHALL survive the merge, whichever backend returned it. The merge SHALL NOT modify a returned sample, because cached results are shared.

#### Scenario: Container image last seen by another backend

- **WHEN** backend `zone-a` last saw image `app:1` of a container at time 100 and `app:2` at time 90, and backend `zone-b` last saw `app:2` at time 200
- **THEN** the container's image is `app:2`

#### Scenario: Alert last seen by another backend

- **WHEN** two backends return one `ALERTS` series, `zone-a` with an earlier last-sample timestamp than `zone-b`
- **THEN** the merged result carries it once, with `zone-b`'s value

### Requirement: Stores agree on the steps to leave out

The query for the steps a node detail leaves out SHALL give an answer only when every selected backend names the same steps. It SHALL fail when any selected backend fails.

#### Scenario: Stores cover different steps

- **WHEN** stores `a` and `b` both serve the node's zone and only store `a` has a gap in the node's cAdvisor series
- **THEN** the query for the steps to leave out gives no answer
- **AND** every figure leaves out the steps missing in the store it is read from
