# Spec Delta

## MODIFIED Requirements

### Requirement: Route-resolution degradation

Every route-resolution failure SHALL fall back to the external node specified in "Unknown-server peer-label enrichment", and SHALL NEVER fail a build. The build's own context ending is not a route-resolution failure. The reader SHALL record distinct diagnostic reasons for "no listener on the derived port", "no candidate ingress cluster", and "ambiguous ingress cluster" outcomes.

#### Scenario: Failures that fall back

- **WHEN** the engine is disabled, the endpoint carries no destination IPs, the store errors, no candidate ingress cluster exists for the IPs, the candidate set is ambiguous, no Gateway serves the host, no route matched, no listener exists on the derived port, or resolution times out
- **THEN** the endpoint falls back to the external node

#### Scenario: A mis-derived port is diagnosable

- **WHEN** the outcome is "no listener on the derived port"
- **THEN** its reason is separate from "no route matched", so a mis-derived port is diagnosable

#### Scenario: The build's own deadline passes during resolution

- **WHEN** the build's deadline passes while the engine is resolving endpoints
- **THEN** the build fails as a timeout, and no graph with the unresolved endpoints drawn as external nodes is returned

### Requirement: Bounded route-resolution work per build

Route resolution SHALL NOT let its per-build cost grow without bound on the request path. Within one build the deduplicated route keys SHALL be resolved with bounded concurrency, the number of keys resolved SHALL be capped, and a truncation SHALL be logged with the number of dropped keys, never silently. A panic while resolving one key SHALL be recovered and recorded as that key's engine error; it SHALL NOT end the process or affect any other key.

#### Scenario: Dropped keys keep the external fallback

- **WHEN** the cap drops keys
- **THEN** their endpoints fall back to the pre-existing external-node behaviour

#### Scenario: Concurrency does not change the index

- **WHEN** keys are resolved concurrently
- **THEN** each key's answer is independent of every other key's, so the resolved index's contents are unchanged, and any per-build memoisation shared across concurrent resolutions is safe for concurrent use

#### Scenario: Independent keys resolve concurrently

- **GIVEN** several distinct route keys collected from one service-graph vector
- **WHEN** the reader resolves them
- **THEN** the resulting index is identical to the index a strictly serial resolution produces

#### Scenario: Truncation is reported

- **GIVEN** a build whose collected route keys exceed the cap
- **WHEN** the reader resolves them
- **THEN** the number of dropped keys is logged and the corresponding endpoints fall back to external nodes

#### Scenario: A panicking key degrades alone

- **WHEN** resolving one route key panics
- **THEN** the panic is logged, that key's endpoint falls back to the external node with the engine-error reason, every other key is answered as usual, and the build completes

### Requirement: Process-wide route-engine limit

The route engine SHALL bound, across every concurrent build in the process, the number of translations and matcher invocations in progress at once, sized from the number of CPUs the process may use. A caller waiting for capacity SHALL stop waiting when its context ends and SHALL then receive an error carrying no routing outcome, so the endpoint degrades to an external node with the engine-error diagnostic reason and no miss is cached or used to gate the ingress LB Service fallback.

#### Scenario: Concurrent builds share one ceiling

- **GIVEN** more concurrent builds resolving route keys than the limit admits
- **WHEN** they translate and invoke the matcher
- **THEN** at no instant are more translations and matcher invocations in progress than the limit

#### Scenario: Saturation degrades to an external node

- **WHEN** a key cannot obtain capacity before its per-call timeout, while the build's own context is live
- **THEN** its resolution ends with an error and no outcome, and its endpoint falls back to the external node with the engine-error reason

#### Scenario: A translation stops when its caller gives up

- **WHEN** the context of a translation ends while it waits for its configuration controllers to synchronise
- **THEN** the translation returns the context's error instead of continuing to wait

### Requirement: Batched route matching per RouteConfiguration

A route resolver MAY offer a batch entry point that receives a build's whole route-key set. When the resolver offers it, the reader SHALL use it, and the engine SHALL invoke the matcher once per distinct RouteConfiguration among the keys that reach the matcher, posing every such key's host and path in that one invocation. Each key's outcome and destination SHALL equal those a per-key resolution produces. A resolver without the batch entry point SHALL be driven per key exactly as before.

#### Scenario: One matcher invocation per RouteConfiguration

- **GIVEN** 32 route keys behind one ingress IP whose ports and hosts all select one RouteConfiguration of one gateway
- **WHEN** the reader resolves them through a batch-capable resolver
- **THEN** the matcher is invoked once with all 32 host and path queries, and every key is answered

#### Scenario: A failed batch is retried query by query

- **WHEN** a batched matcher invocation fails while the caller's context is still live
- **THEN** the engine retries each of that batch's queries in its own invocation, so a query the matcher cannot answer fails only its own key

#### Scenario: Batch outcomes equal per-key outcomes

- **GIVEN** a key set mixing routed hits, route misses, listener misses, ingress LB Service fallbacks and keys selecting different RouteConfigurations
- **WHEN** it is resolved once through the batch entry point and once key by key
- **THEN** the two index contents are identical

#### Scenario: The build deadline still leaves unanswered keys without an entry

- **WHEN** the build deadline ends a batch before a key is answered
- **THEN** that key has no entry in the resolved index, exactly as a key the per-key loop never reached, and the build then fails as "Route-resolution degradation" requires

#### Scenario: The per-call timeout bounds each stage of a batch

- **WHEN** the reader passes its per-call route timeout to the batch entry point
- **THEN** each key's preparation (probe, configuration load, gateway selection, translation) and each RouteConfiguration's matcher invocation is bounded by that timeout independently
