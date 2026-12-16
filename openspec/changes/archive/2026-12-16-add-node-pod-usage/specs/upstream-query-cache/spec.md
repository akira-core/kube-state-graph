# Spec Delta

## ADDED Requirements

### Requirement: Range queries bypass the cache and coalescing

A range query SHALL neither read nor populate the query-result cache, and concurrent identical range queries SHALL NOT be coalesced: each SHALL be sent upstream. The cache's key holds one evaluation instant and its cost counts series, not points, so a range result cannot be keyed or charged correctly. Range queries SHALL NOT count as cache hits, misses or coalesced waits in the cache self-metrics.

#### Scenario: Identical range queries both reach upstream

- **WHEN** two callers issue the same range query to the same backend at the same time
- **THEN** two upstream range requests are sent

#### Scenario: Range query leaves the cache untouched

- **WHEN** a range query completes successfully
- **THEN** the cache's resident series gauge and its hit, miss and coalesced-wait counters are unchanged

#### Scenario: Instant cache unaffected

- **WHEN** an instant query is issued after a range query over the same series
- **THEN** the instant query's cache lookup behaves exactly as if the range query had never run
