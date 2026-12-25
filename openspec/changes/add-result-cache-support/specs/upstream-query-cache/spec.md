# Spec Delta

## MODIFIED Requirements

### Requirement: Cache bounds and eviction

The cache SHALL be bounded by a total budget (`--query-cache-max-series` / `KSG_QUERY_CACHE_MAX_SERIES`, default 100000) in which an entry costs the larger of one and its series count, plus one unit per whole KiB of its rendered query. Before an insertion evicts any live entry, the cache SHALL release expired entries from its least-recently-used end, and SHALL then evict least-recently-used entries until the insertion fits. A single result costing more than the whole budget SHALL NOT be cached and SHALL still be returned to its caller. A budget of `0` SHALL disable the cache entirely, restoring byte-for-byte the uncached behaviour. The resident-series gauge SHALL report resident series, not budget units.

#### Scenario: LRU eviction under budget pressure

- **WHEN** the budget is 1000 units, entries A (600 series) and B (300 series) with short queries are resident, A was read more recently than B, and a new 300-series result C is inserted
- **THEN** B is evicted, A and C remain resident

#### Scenario: Long query charged for its length

- **WHEN** the budget is 100 units and empty results of distinct 16 KiB queries are inserted
- **THEN** each costs 17 units, at most five stay resident, and the resident-series gauge reads 0

#### Scenario: Oversized result is not cached

- **WHEN** a single query returns more series than the whole budget
- **THEN** the caller receives the full result and nothing is inserted or evicted
- **AND** the oversized-result counter moves by one

#### Scenario: Cache disabled

- **WHEN** the server starts with `--query-cache-max-series=0`
- **THEN** every query is sent upstream and no cache metric other than the zero-valued series changes

### Requirement: Cache observability

The server SHALL expose self-metrics for the cache: counters of hits, misses, coalesced waits, evictions and results too large to cache, and a gauge of resident series. These SHALL be new metric names; no existing self-metric SHALL gain a label. A hit SHALL NOT record an upstream query-duration or query-failure observation, since no upstream query was issued.

#### Scenario: Hit counted without an upstream observation

- **WHEN** a query is served from the cache
- **THEN** the hit counter increments and `kube_state_graph_upstream_query_duration_seconds` records no new observation for it

#### Scenario: Oversized results are visible

- **WHEN** the same query, whose result costs more than the whole budget, is issued twice in a row
- **THEN** both are sent upstream and `kube_state_graph_query_cache_oversized_total` moves by two, while the eviction counter does not move

#### Scenario: Disabled cache counts nothing

- **WHEN** the cache is disabled and a query returns any number of series
- **THEN** the oversized-result counter does not move
