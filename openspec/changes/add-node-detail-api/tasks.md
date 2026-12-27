# Tasks

## 1. Summary queries (`pkg/promql`)

- [x] 1.1 Add the eleven `node_detail_*` `Query` constants with their `queryDims` and `queryFamily` entries, and the renderer for them (D2, D3, D4). Verify with exact-string tests for all eleven at a 1-hour and a 24-hour window, a test that the longest one stays under 16 KB with identity values of 100 bytes each, a test that a node name with a quote is escaped, and the existing completeness tests; `Render` must return `""` for each
- [x] 1.2 Add `NodeDetailQuery` and `Router.QueryNodeDetail` (D5). Verify with tests that a query outside the set, an empty node and a window below the step fail without an upstream call; that `kubelet` and `ksm` queries reach their own store and zone; that one failing store fails the query naming it; and that a repeated query is served from the cache. Give the label query's own limit a testable error with its message unchanged
- [x] 1.3 Record the closed set in `docs/upstream-backend-routing.md` (family table, a "Node detail query" section, the rule that node_exporter and cAdvisor share a store) and in `.claude/rules/upstream-queries.md`. Verify that `grep -rn 'node_detail_' docs .claude/rules` lists both

## 2. Summary lookup (`pkg/build`)

- [x] 2.1 Add `NodeDetailQuerier` (with its mock), `NodeDetailRequest`, `NodeDetail`, the step ladder and `ResolveNodeDetail` with its required and optional reads (D7). Verify with tests on a mock querier for: exactly twelve queries for 1 and for 300 pods; each required read failing alone; each optional read failing alone and naming itself in the failed inputs; an ended context during an optional read failing the call; every ladder boundary; and a window of 1 hour less 250 ms
- [x] 2.2 Assemble the figures. Verify with one test per scenario of the `node-detail` spec that states a number, and with these cases: no pressure at any step; node status absent; pod status all-zero; pod absent during the pressure giving 0; a ratio of 1.12 reported as 1; pod pressure absent, failed or missing for one resource giving no `other_waiting_pods`; a failed under-pressure read changing no status; I/O objects carrying nothing but `psi` and `other_waiting_pods`; container series present without pod series and the reverse; a container series of an unlisted pod adding nothing; container counters all zero; and pressure and usage in different stores logging a Warn
- [x] 2.3 Add `ErrTooManySeries`, `ErrInvalidNodeDetailRequest` and the three new `Reason` values, and return the outcomes in the design's order. Verify with tests for a mistyped node, pods without usage, an idle node, 1001 pods in one signal, 1800 and 5001 containers in one signal, 1001 pods only discovery lists, a discovery result over the label query's limit, a label-key collision giving no `Reason`, and two outcomes applying at once
- [x] 2.4 Verify with `-race` tests that a changed result does not change the next identical call served from the cache, and that shuffled upstream series give an equal result

## 3. Pressure opt-in on the series lookup (`pkg/promql`, `pkg/build`)

- [x] 3.1 Add the four pressure range queries to the range path's closed set (D11). Verify with exact-string tests and a test that `Router.QueryRange` accepts them and still refuses a `node_detail_*` query
- [x] 3.2 Add `ResolvePressure`, the result fields and the statuses. Verify that every existing node pod usage test passes unchanged with the opt-in off, and with sibling tests for it on: one per scenario of the `node-pod-usage` delta, the exact query set and self-metric names, each pressure query failing alone, the bound counted per signal and checked after the eight, and pressure series not adding a pod or preventing `ErrNoUsageSeries`
- [x] 3.3 Document the opt-in in the node pod usage sections of `docs/upstream-backend-routing.md` and `docs/upstream-metrics.md`, and correct the comments and prose that say the range path takes only eight queries, `.claude/rules/upstream-queries.md` included. Verify that `grep -rn 'eight' pkg/promql pkg/build docs README.md CLAUDE.md .claude/rules` finds no sentence that is no longer true

## 4. Body, parser and engine (`pkg/nodedetail`, `pkg/kubegraph`)

- [x] 4.1 Add `pkg/nodedetail` with the JSON types and `Serialise` (D9). Verify with tests that an unknown figure is absent and never `null` or 0, a known zero is present, PSI ratios sit in `psi` and nowhere else, an empty `psi` object is absent, figures have 6 significant digits, and the body carries no `start`, `end`, `clusters` or `elements`
- [x] 4.2 Add `ParseNodeDetailValues`. Verify with a table test over the error order, repeated and conflicting values, `cluster=unknown`, a 254-byte value, a control character, windows of 119 and 120 seconds, a 90-second window without `node`, a window with a fraction of a second, and an ignored extra parameter
- [x] 4.3 Add `Engine.NodeDetailFromValues` and `ErrNodeDetailNeedsRouter` (D8). Verify with tests for a routed engine, a plain querier issuing no query, custom label keys reaching the queries, and end alignment giving two requests the same queries

## 5. HTTP route (`internal/api`)

- [x] 5.1 Register `GET /v1/node-detail`, pass the `NodeDetailQuerier` to `api.New`, and map the new reasons to their statuses. Verify with component tests for every status in the spec, `--max-window`, a build timeout longer than the API timeout and counted once, a client that leaves, the admission limit, a missing API key, the last-build gauges staying unchanged, and an upstream error whose text holds a URL that must not reach the body
- [x] 5.2 Add goldens in `testdata/golden-node-detail/` (D12) for a contended node, a self-limited pod on an idle node, a node without pressure data, and a request with failed inputs. Verify that they pass twice in a row and that `testdata/golden` and `testdata/body-version.json` are unchanged
- [x] 5.3 Extend the parity test so the route and `Engine.NodeDetailFromValues` give equal bytes. Verify that it passes
- [x] 5.4 Annotate the handler, run `make docs` and commit the result. Verify that `make check-docs` passes and that `/openapi.json` lists the route with its parameters and error reasons

## 6. Documentation for operators and embedders

- [x] 6.1 Extend `docs/upstream-metrics.md`: the series and labels read, one `count(...)` check per series, the Kubernetes and node_exporter requirements, and the keep rules needed on kube-prometheus-stack, victoria-metrics-k8s-stack, OpenShift monitoring and Grafana k8s-monitoring. Verify each check query against the integration fixture and each chart claim against that chart's current default values
- [x] 6.2 Add a reading guide to the same page: the table of which PSI series feeds which field (D2), the four cases (a pod taking most of the node, a node with too many pods, a self-limited pod, a daemon outside pods) with the figures that identify each, a section on I/O (the figures name who waited; `/v1/storage-graph?node=<name>` for the load of NetApp volumes, with the limits D13 states; the kinds of I/O that pressure does not count), and the known limits from the design's Risks. Verify that every field it names exists in the body types
- [x] 6.3 Update `README.md` and `README.zh-tw.md` (route list, embedding section), add the "NOT breaking" entry to `docs/BREAKING.md`, and correct the statements that node usage data has no HTTP route. Verify with `grep -rn 'no HTTP' docs README.md`
- [x] 6.4 Add `.claude/rules/node-detail.md` with `paths:` for the new files (the selector rules, a pod's PSI from its own cgroup and never from its containers, successive runs summed with `increase / L` but `max` with `rate`, no `__name__` regex under `rate()`, required and optional reads, unknown against zero), and update `CLAUDE.md`: the design-reference table, the request-parameter and body-shape rules, the package list, and the rules this change narrows: the end-alignment call sites and the fixed-selector exception (both also in `.claude/rules/upstream-queries.md`), the body version, and failed inputs staying off the wire. Verify that every path in the new file exists

## 7. Integration checks

- [x] 7.1 Add a VictoriaMetrics integration test with hand-written counters for: one busy pod; three pods waiting for I/O at different ratios; one displaced pod with two containers waiting together; one self-limited pod with an unthrottled sidecar; one pod with a pod-level CPU limit; one restarting pod; one container that runs several times within one lookback; container ratios that differ between a main container and its sidecar; stalled ratios below the waiting ones; one short-lived pod; one pod recreated under its name; a pause-container pressure series; a cAdvisor gap; and node I/O waiting above 0. Compare every figure of the route's body with one the test computes from the rates it wrote, not from another query, and read the same node through `ResolvePressure`. Serve the route from a `promql.NewRouter` over the container with the default cache, because the shared `StartAPIServer` passes a plain client. Verify it passes with Docker running
- [x] 7.2 In the same suite, count the store's requests for two identical route calls and verify that the second adds none
- [x] 7.3 Run the eleven summary queries and the four pressure range queries through the Prometheus engine in a scratch module outside the repository, so no dependency is added, and record the result in the pull request. Verify that none is rejected
- [x] 7.4 Run `make ci`, and build, vet and test `pkg/` on Go 1.27.1 with `GOTOOLCHAIN=local`. Verify that all pass and that `go.mod` and `internal/api/testdata/golden` are unchanged

## Workflow follow-up

- Run the check queries of 6.1 in the target store before the first release that carries the route.
- Archive the change after review, then update the Purpose of `openspec/specs/node-pod-usage/spec.md` to name the optional pressure data and node_exporter; its statement that the lookup has no HTTP surface stays true.
