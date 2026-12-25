# Proposal

## Why

A Go module that embeds the engine and wants to store finished graphs (in Redis, on disk, in its own process) cannot do so safely today:

- **A degraded graph looks healthy.** When an optional read fails, the build logs a warning and returns a smaller graph with no error. A cache would keep that graph for its whole lifetime.
- **There is no key.** Every embedder has to derive one from `url.Values`, and has to repeat the engine's own rules for alignment, defaults, value order and ignored parameters. A mistake serves one request's graph to another.
- **An expired build can succeed.** When the deadline passes between two rounds of reads of a storage graph, or during route resolution, the build returns a graph with elements missing and a nil error. Over HTTP a later check hides this; an embedder has no such check.

Two smaller faults sit in the query-result cache these embedders already rely on: a result too large for the budget is dropped without a trace, and `kubegraph.Options.QueryCacheTTL` set to a negative value is documented as "disabled" but runs with the default 60 s lifetime.

## What Changes

- **Degraded inputs are reported.** `graph.Graph` gains `DegradedInputs`: the sorted names of the inputs whose read failed and was skipped. It covers the optional topology queries, the QoS workload queries, the two RED companion queries, `ALERTS`, the retention probe and route resolution. It is empty for a complete build. The JSON body does not carry it.
- **One call returns the body with its facts.** `kubegraph.Engine.BuildResult(ctx, endpoint, values)` returns the same body as the matching `*FromValues` method, plus the aligned `Start` / `End` and `DegradedInputs`. The three `*FromValues` methods keep their signatures and run through it.
- **A canonical cache key.** `kubegraph.Engine.CacheKey(endpoint, values)` returns one string per distinct request, computed from the same parsed request the build uses. It covers the request only. Whatever tells two engines apart (upstream, routing table, route store, label keys, tenant) is the caller's namespace.
- **A body version.** `kubegraph.BodyVersion` is part of every key, and is raised in any change that alters a body for the same request and upstream data. A test fails when a golden body changes without it.
- **An ended context fails the build.** All three graph builds return the timeout or cancelled error when their context ended before the graph was complete. HTTP responses do not change: the handler already answered `504` / `499`.
- **Oversized results are counted.** New self-metric `kube_state_graph_query_cache_oversized_total`, through a new optional metrics interface. No existing interface or metric changes.
- **A negative `QueryCacheTTL` disables the cache**, as documented.

Nothing here is **BREAKING** in signature. Two corrections are observable to an embedder: the negative TTL, and the error where an ended context used to give a graph.

Out of scope:

- a graph or body cache in this repository, a Redis client or any other dependency;
- an HTTP header, a body field or a flag;
- a graph codec;
- changes to the default cache budget or lifetime.

## Capabilities

### New Capabilities

- `embedded-result-caching`: what the in-process engine guarantees to a caller that stores finished graphs outside it. It owns the degraded-input report, the build result, the cache key, the body version and the rule that an ended context is an error.

### Modified Capabilities

- `upstream-query-cache`: "Cache bounds and eviction" and "Cache observability" gain the oversized-result counter.
- `upstream-backend-routing`: "Embedded engine enables limit, cache and alignment by default" states that a negative lifetime disables the cache.
- `pod-service-graph`: "Route-resolution degradation", "Bounded route-resolution work per build", "Batched route matching per RouteConfiguration", "Process-wide route-engine limit", "Ingress chain preconditions" and "Ingress LB Service fallback resolution" separate a resolution failure, which degrades, from the build's own context ending, which fails the build.

## Impact

- **Code:**
  - `pkg/build`: the read sites that swallow an error, `freeze`, where every graph build ends, and `waitSignal`, whose data race on an ended context is fixed;
  - `pkg/graph`: one new `Graph` field;
  - `pkg/kubegraph`: `BuildResult`, `CacheKey`, `BodyVersion`, the endpoint names, the TTL fix;
  - `pkg/promql`: the oversized count and its optional interface;
  - `internal/observability`: one counter.
- **APIs:** additive for embedders. No HTTP route, parameter, flag or body changes, and no golden file changes.
- **Dependencies:** none. No interface in `.mockery.yaml` changes, so no mock is regenerated.
- **Upstream load:** unchanged. No query is added or removed.
- **Docs:**
  - `docs/upstream-backend-routing.md`: the metric table, cache sizing and an embedder section on storing results;
  - `docs/BREAKING.md`: one `# NOT breaking —` entry naming the two corrections;
  - `README.md` and `README.zh-tw.md`: the embedding section;
  - `CLAUDE.md` and the rule files `graph-model.md`, `route-resolution.md` and `upstream-queries.md` under `.claude/rules/`.
