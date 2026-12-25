# Spec Delta

## MODIFIED Requirements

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
