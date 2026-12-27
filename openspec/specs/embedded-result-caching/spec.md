# embedded-result-caching Specification

## Purpose

Lets a Go module that embeds the graph engine store finished graphs in a cache of its own: the engine names each distinct request, says which inputs a graph is missing, and never passes off an interrupted build as a finished one.

## Requirements

### Requirement: A graph names its degraded inputs

Every built graph SHALL carry the names of the inputs whose read failed and was skipped, sorted and without repeats. An upstream query SHALL be named by its query name, and route resolution by one fixed name of its own. A build in which no read was skipped SHALL carry an empty list.

#### Scenario: Optional topology query fails

- **WHEN** the `kube_pod_container_info` query fails during a `/v1/graph` build and every other query succeeds
- **THEN** the build succeeds and its degraded inputs are exactly `kube_pod_container_info`

#### Scenario: Several inputs fail

- **WHEN** the `qos_read_ops` query fails for two of its three chunks, and the failure-counter query of the RED metrics fails
- **THEN** the degraded inputs are `qos_read_ops` and `traces_service_graph_request_failed_total`, each once, in ascending order

#### Scenario: Complete build

- **WHEN** every query of a build succeeds, whether or not some return no series
- **THEN** the degraded inputs are empty

#### Scenario: Fail-closed endpoints

- **WHEN** the `ALERTS` query fails during a `/v1/storage-graph` or `/v1/k8s-graph` build
- **THEN** the build succeeds and its degraded inputs are exactly `ALERTS`

#### Scenario: Retention probe fails

- **WHEN** an unfiltered build finds no pod and no node, and the probe that tells an empty estate from an expired window fails
- **THEN** the build returns an empty graph whose degraded inputs contain `up`

### Requirement: Route resolution reports what it could not answer

When route resolution is enabled, the route-resolution name SHALL be among the degraded inputs when at least one endpoint offered to it got no answer: the resolver returned an error, or the endpoint was left out by the per-build limit, or it was never reached. An answer that names no destination SHALL NOT count.

#### Scenario: Resolver error

- **WHEN** the route store fails for one of ten endpoints and answers the other nine
- **THEN** the build succeeds and route resolution is among the degraded inputs

#### Scenario: Endpoints over the per-build limit

- **WHEN** a build collects more endpoints than it resolves in one build
- **THEN** route resolution is among the degraded inputs

#### Scenario: A miss is an answer

- **WHEN** every endpoint is answered and some answers are "no gateway", "no route" or an ambiguous ingress cluster
- **THEN** route resolution is not among the degraded inputs

### Requirement: Expected absences are not degradation

An input that the deployment does not provide SHALL NOT be reported as degraded. Only a failed read is reported.

#### Scenario: Optional family served by no backend

- **WHEN** the routing table serves `alerts` on no backend
- **THEN** `ALERTS` is not among the degraded inputs

#### Scenario: Requested zone served by no backend

- **WHEN** a request selects a zone that no backend declares for the `harvest` family
- **THEN** no Harvest query is among the degraded inputs, and the existing warning is still logged

#### Scenario: Alert store without `tlast_over_time`

- **WHEN** the alert store rejects the first `ALERTS` query as invalid and answers the portable retry
- **THEN** `ALERTS` is not among the degraded inputs

#### Scenario: Alert retry fails too

- **WHEN** the alert store rejects the first `ALERTS` query as invalid and the portable retry fails
- **THEN** `ALERTS` is among the degraded inputs

### Requirement: Degradation stays out of the response body

The degraded inputs of a graph build SHALL be available to in-process callers only. No graph response body, response header or element attribute SHALL carry them, and a graph body SHALL be byte-identical to the one produced before they were reported. A node detail is not a graph build and names its failed inputs in its own body (the `node-detail` capability).

#### Scenario: Body of a degraded build

- **WHEN** a `/v1/graph` request is served while an optional query fails
- **THEN** the response has exactly the fields `apiVersion`, `clusters` and `elements`, and no header names the failed query

### Requirement: A build result carries the body and its facts

The engine SHALL offer one in-process call, taking the endpoint and its query parameters, that returns the endpoint's body together with the aligned start and end the body describes and the degraded inputs. Invalid parameters SHALL fail with the same reason as the endpoint and issue no query.

#### Scenario: Same body as the endpoint

- **WHEN** the same parameters are given to this call and to the matching HTTP endpoint against the same upstream state, with the same alignment
- **THEN** the two bodies are byte-identical, for each of the three graph endpoints

#### Scenario: Window is the aligned one

- **WHEN** the call is made with `end` 12 s past a grid point under the default 30 s alignment
- **THEN** the returned end is that grid point and the returned start is moved back by the same 12 s

#### Scenario: Invalid parameters

- **WHEN** a storage-graph result is requested without `az`
- **THEN** the call fails with reason `missing_az` and no upstream query is issued

#### Scenario: Unknown endpoint

- **WHEN** the call names an endpoint the engine does not know
- **THEN** it fails with an error and no upstream query is issued

### Requirement: Canonical request key

The engine SHALL derive a cache key from an endpoint and its query parameters without any upstream query. Two requests with the same endpoint, aligned window, filters, roots and options SHALL have the same key. Two requests that differ in any of them SHALL have different keys. The key SHALL have a bounded length whatever the parameters.

#### Scenario: Equivalent requests share a key

- **WHEN** two requests differ only in the order, repetition or empty values of a filter or root parameter, in a default written out (`prune=true`, `io_rollup=last`, `io_delta=false`), in the timestamp notation, or in a parameter the endpoint ignores
- **THEN** their keys are equal

#### Scenario: First value counts for single-valued parameters

- **WHEN** one request carries `prune=true` and then `prune=false`, and another carries them in the opposite order
- **THEN** their keys differ, because the endpoint reads the first value of `prune`, `start` and `end`

#### Scenario: Requests in one alignment step share a key

- **WHEN** two requests have the same window length and their ends fall in the same alignment step
- **THEN** their keys are equal

#### Scenario: Every effective parameter separates keys

- **WHEN** two requests differ in the endpoint, the window length, the aligned end, any value of `cluster`, `namespace`, `az` or `env`, `prune` on `/v1/graph`, the root kind or a root value, `io_rollup` or `io_delta` on `/v1/storage-graph`
- **THEN** their keys differ

#### Scenario: Values cannot be confused with separators

- **WHEN** one request carries `namespace=a` and `namespace=b`, and another the single value `namespace=a,b`
- **THEN** their keys differ

#### Scenario: Invalid parameters have no key

- **WHEN** a key is requested for parameters the endpoint's request parser rejects
- **THEN** the call fails with the reason the endpoint gives

#### Scenario: Request refused only by the build

- **WHEN** a request parses and its root set exceeds what one build may read
- **THEN** it has a key, and building it fails with `invalid_scope` without an upstream query

#### Scenario: Caller's parameters are left alone

- **WHEN** a key is derived from parameters whose repeated values are not sorted
- **THEN** the caller's parameters are unchanged

### Requirement: The key does not identify the engine

The key SHALL describe the request only, and the documentation SHALL state that callers sharing a store between engines have to add their own namespace. Upstream addresses, credentials, the routing table, the route store, the configured label names, the Application source and any tenant SHALL NOT be part of the key.

#### Scenario: Two engines, one request

- **WHEN** two engines with the same alignment and different upstreams derive the key of one request
- **THEN** the keys are equal

#### Scenario: The Application source changes

- **WHEN** an embedder restarts its engine with the other Application source and the same store
- **THEN** the keys are unchanged, so the documentation tells it to change its namespace

### Requirement: Body version

The engine SHALL publish a version number for its graph bodies, and every key SHALL include it. The version SHALL be raised in each change that can alter a graph body for the same request and the same upstream data. The node detail body has no key and SHALL NOT be covered by this version.

#### Scenario: Version separates keys

- **WHEN** the body version is raised
- **THEN** no key derived after the change equals a key derived before it

#### Scenario: Changed golden body without a new version

- **WHEN** a change alters a golden graph body and leaves the version as it was
- **THEN** the test suite fails and names the version to raise, also when the same change adds other golden bodies

#### Scenario: Changed node detail body

- **WHEN** a change alters only a golden node detail body
- **THEN** the version stays as it was and stored graph bodies stay valid

### Requirement: An ended context is never a finished graph

A graph build of any endpoint whose context has ended by the time its inputs are read and resolved SHALL return an error, with the timeout reason for an expired deadline and the cancelled reason for a cancellation. It SHALL NOT return a graph.

#### Scenario: Deadline passes during route resolution

- **WHEN** all queries of a build have succeeded and its deadline passes while endpoints are being resolved
- **THEN** the build fails with the timeout reason

#### Scenario: Deadline passes between two rounds of a storage build

- **WHEN** a `/v1/storage-graph` build has answered queries only, none in flight, and its deadline passes before the next round starts
- **THEN** the build fails with the timeout reason, and no graph lacking the later rounds is returned

#### Scenario: Every query answered from the cache

- **WHEN** a build is started with a cancelled context and the query-result cache holds all its queries
- **THEN** the build fails with the cancelled reason

#### Scenario: HTTP responses are unchanged

- **WHEN** the deadline of a `GET /v1/graph` request passes during route resolution
- **THEN** the response is `504` with `reason: "timeout"`, and the rejected-build counter moves by one, as before this change
