# Spec Delta

## ADDED Requirements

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

A range query SHALL be accepted only for the eight cAdvisor usage queries of the `node-pod-usage` capability, SHALL name exactly one non-empty node, and SHALL carry a lookback that is a whole number of seconds and at least one second. A range query for any other query, with an empty node, or with another lookback SHALL fail before any upstream call, so the lookback rendered upstream is never truncated.

#### Scenario: Other query refused

- **WHEN** a range query is issued for the `ALERTS` query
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

## MODIFIED Requirements

### Requirement: Query family classification

Every upstream query the server issues SHALL belong to exactly one of seven fixed families through a hardcoded mapping with no configuration surface. The classification table SHALL be exhaustive over the query set by construction: a query with no declared family SHALL be a build-time failure of the repository's own test suite, not a runtime default.

#### Scenario: Family membership

- **WHEN** a server-issued query is classified
- **THEN** `ksm` holds every `kube_*` kube-state-metrics series (pod, node, PVC, Service, EndpointSlice, owner, and controller-annotation families)
- **AND** `kubelet` holds `kubelet_volume_stats_used_bytes` and `kubelet_volume_stats_capacity_bytes`, and the eight cAdvisor queries of the `node-pod-usage` capability. These are the pod-level reads of `container_cpu_usage_seconds_total`, `container_memory_working_set_bytes`, `container_network_receive_bytes_total` and `container_network_transmit_bytes_total`, plus the node root-cgroup reads of the same four series. The node reads are classified under their own logical query names, since one metric backs two queries
- **AND** `harvest` holds every NetApp Harvest series: `volume_labels`, the six `qos_*` workload families, the two `qos_policy_fixed_max_throughput_*` families, `aggr_new_status`, `aggr_space_used`, `aggr_space_total`, `node_new_status`, `node_labels`, `node_cpu_busy`, `node_total_ops`, `node_total_latency`, `node_total_data`
- **AND** `servicegraph` holds the three `traces_service_graph_*` series, and `probe` the `up{}` probe
- **AND** `alerts` holds the `ALERTS` series (the `alert-overlay` capability); it is zone-routable (`az` selects its backends, and `az` / `env` / `namespace` are rendered as matchers on it) and a valid table may leave it unserved
- **AND** `appmeta` holds the operator-named application-metadata metric (the `app-metadata-source` capability), classified under its logical query name `app_metadata` whatever metric name is configured; it is zone-routable, with `az` / `env` / `cluster` / `namespace` rendered as matchers, and a valid table may leave it unserved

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

- **WHEN** the table declares one backend serving `ksm` at one URL and another serving `appmeta` at a different URL, and the metric is configured as `argocd_app_pod_info`
- **THEN** the query reading `argocd_app_pod_info` is sent only to the second URL and never to the first
- **AND** configuring the application-metadata metric's NAME does not change its family, which stays a hardcoded contract

#### Scenario: cAdvisor follows the kubelet family

- **WHEN** the table declares one backend serving `ksm` at one URL and another serving `kubelet` at a different URL
- **THEN** every cAdvisor `container_*` query is sent only to the second URL and never to the first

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
