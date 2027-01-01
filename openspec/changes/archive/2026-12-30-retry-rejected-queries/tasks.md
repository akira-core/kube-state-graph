# Tasks

## 1. Retry

- [x] 1.1 Tests for which errors are retried, the bound, the time rule, the slot, coalescing, cancellation and the probe
- [x] 1.2 `withRetries` in the guard for instant and range queries; `WithMaxRetries`, `DefaultMaxRetries`, `IsTooManyRequests`
- [x] 1.3 `kubegraph.Options.MaxRetries`
- [x] 1.4 Decide per caller, free the slot during a pause, and bound the retries of optional reads (`promql.OptionalRead`), with build tests at 15 and 60 seconds

## 2. Server

- [x] 2.1 `--upstream-max-retries` / `KSG_UPSTREAM_MAX_RETRIES`, validated and passed to the router
- [x] 2.2 `kube_state_graph_upstream_retries_total{backend}`, removed with its backend

## 3. Documents and checks

- [x] 3.1 Routing document, `CLAUDE.md` and the upstream query rules, including the `503` correction, and an entry in `docs/BREAKING.md`
- [x] 3.2 Try it against a real VictoriaMetrics whose concurrency limit is reached
- [x] 3.3 Full checks: lint, race tests, integration, Go 1.27.1, docs and mocks drift
