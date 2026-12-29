# Proposal

## Why

VictoriaMetrics answers `429 Too Many Requests` when a query found no free `-search.maxConcurrentRequests` slot, normally after it has waited `-search.maxQueueDuration` (10 seconds). Today one such answer to a required query fails the whole graph, and one to an optional query removes a part of it. The store has not started the query, so sending it again repeats no work. A Go module that embeds the engine with a 60-second context has the time to do so and no way to ask for it.

## What Changes

- **A query rejected with `429` is sent again**, at most twice by default, after a random pause of up to one and then two seconds. This covers instant and range queries on every endpoint and lookup.
- **Only when there is time.** The time each caller has left must exceed what the rejected attempt took plus the pause. Under the server's default 15-second deadline a query rejected after a 10-second queue therefore fails or degrades at once, as today.
- **Optional data never costs the request.** The retries of a read the request can do without take at most a third of the time left; then the request goes on without it.
- **Callers that share one query share its retries**, except those whose own deadline is too close. The concurrency slot is free during a pause.
- **Settings.** `--upstream-max-retries` / `KSG_UPSTREAM_MAX_RETRIES` (default 2, `0` disables), `promql.WithMaxRetries` and `kubegraph.Options.MaxRetries` (zero is the default, negative disables).
- **New self-metric** `kube_state_graph_upstream_retries_total{backend}`, through a new optional metrics interface.
- **Documentation fix.** The routing document said a full VictoriaMetrics answers `503`; it answers `429` since 2024.

No exported signature or interface changes, and no graph body changes for the same upstream answers.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `upstream-backend-routing`: when and how a rejected query is retried, and what is recorded.
- `upstream-query-cache`: callers that share a query share its retries.

## Impact

- `pkg/promql` (guard), `pkg/build` (marks its optional reads), `pkg/kubegraph` (option), `internal/config`, `internal/observability`, `cmd/kube-state-graph`.
- An embedder without a deadline waits longer before a permanently full store fails its build: up to three queue times instead of one.
