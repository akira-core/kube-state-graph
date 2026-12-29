## ADDED Requirements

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

A retry SHALL be preceded by a random pause, whose bound grows with each retry of the same query. It SHALL be sent only when the deadline of the caller that waits for it leaves more time than the rejected attempt took plus that pause. Otherwise the query SHALL fail at once with the rejection. A query without a deadline SHALL be retried up to the bound. A pause SHALL end when the caller's context ends.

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
