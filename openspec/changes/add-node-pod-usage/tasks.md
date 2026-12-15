# Tasks

## 1. Query constants and renderer (`pkg/promql`)

- [x] 1.1 Declare the four pod-level and four `node_root_*` constants in `pkg/promql/queries.go` with `queryFamily` (`FamilyKubelet`) and `queryDims` (`dimsNamespaced` / `dimsClusterScoped`) entries, and an explicit `""` arm in `Render`; verify `go test ./pkg/promql/ -run 'Family|Dims|Baseline'` passes with the baseline test excluding the eight constants by name
- [x] 1.2 Add `RenderNodeUsage(q, window, keys, sel, node)` producing the D3 / D3a expressions (fixed selector, request matchers, escaped `node=`), `ok` false for an empty node or another query; verify table tests cover all eight expressions, `az` present and absent, non-default label keys and an escaped node name
- [x] 1.3 Add `Range`, `AlignRange` and the exported identity-value and label-name validation helpers that share `labelquery.go`'s rules; verify `AlignRange` tests cover flooring, collapse to an equal pair and a sub-second step

## 2. Range client and guard (`pkg/promql`)

- [x] 2.1 Add the optional `RangeQuerier` interface, `ErrRangeUnsupported`, and `Client.QueryRange` reusing the statement bound, span attributes, warnings log, `evaluationTimeout`, duration / failure metrics and `ObserveQuerySeries`; verify `client_range_test.go` covers the fakeAPI cases (result-type mismatch, warnings, upstream error), the `query_range` request (`step`, `timeout=9s` at 9.7 s, none without a deadline) and an oversized matrix
- [x] 2.2 Extract the guard's slot logic and add the guard's `QueryRange`: slot only, no cache or flight map, `ErrRangeUnsupported` naming the backend when the inner client lacks range support; verify guard tests show a held slot, untouched cache metrics, and two concurrent identical range queries both reaching upstream

## 3. Range dispatch (`pkg/promql`)

- [x] 3.1 Add `RangeQuery` and `Router.QueryRange` (validation, `RenderNodeUsage`, `issueRange`) sharing backend selection, unmatched-zone Warn, fail-closed errgroup, backend failure counter and fan-out span attribute with `issue`; verify router tests for zone selection, fail-closed naming the backend, unmatched zone returning empty with a Warn, two backends on one store taking two slots, and refusal of another query / empty node / invalid range with no upstream call
- [x] 3.2 Implement the first-wins matrix merge keyed on the label set without `__name__`, concatenated in ascending backend order, with a Debug count of disagreeing duplicates; verify merge unit tests for duplicates, distinct series order, `__name__`-insensitivity and the disagreement count

## 4. Resolver (`pkg/build`)

- [x] 4.1 Add `NodeUsageQuerier`, register it in `.mockery.yaml` and run `make mocks`; verify `pkg/build/mocks/` holds `MockNodeUsageQuerier` and `make verify-mocks` is clean
- [x] 4.2 Add the request / result types, constants, sentinels and validation (identity, `unknown`, label keys, range, step, lookback, `MaxSeries`, point count); verify unit tests for every rejection, each asserting zero upstream calls on the mock
- [x] 4.3 Implement the nine-leg errgroup, the series bound, the outcome order (`ErrNodeNotObserved`, then `ErrNoUsageSeries`) and the assembly (union, UIDs, host-network, empty-pod drop, non-finite drop, interfaces union, copying, sorting); verify unit tests for each spec scenario that a mock can express, including shuffled input and caller mutation

## 5. Integration and docs

- [x] 5.1 Add a VictoriaMetrics integration test with timestamped cAdvisor and `kube_pod_info` fixtures: rate values, a series that stops, a container restart (pinning the overlap value), a sandbox-only network series, a host-network pod and root-cgroup series on `eth0` and a `cali*` interface; verify `go test ./internal/integration/ -run NodePodUsage` passes with Docker
- [x] 5.2 Update `docs/upstream-metrics.md`, `docs/upstream-backend-routing.md`, `README.md`, `README.zh-tw.md`, `docs/BREAKING.md`, `CLAUDE.md` and `.claude/rules/upstream-queries.md` per the design's Migration Plan; verify `make check-docs` passes and each file names the range path where the guard order is stated
- [ ] 5.3 Run `make ci`; verify lint, vuln, tests, docs drift and mocks drift all pass

## Workflow follow-up

- Run `/opsx:verify` against this change before archiving.
- Archive the change after review with `openspec archive add-node-pod-usage`.
