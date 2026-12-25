# Tasks

## 1. Degraded inputs (`pkg/build`, `pkg/graph`)

- [x] 1.1 Add `Graph.DegradedInputs` and the `Degraded` collector with `markDegraded` (D1). Replace `JobAnnotationsDegraded`, `topologyLeg.degraded` and `fetchOptionalTracking` with it, and carry the names through `Topology.DegradedInputs` and `freeze`. Verify with a test that walks every optional entry of `topologyLegs`, fails that query alone, and gets exactly its name; the Job → CronJob suppression tests must pass unchanged
- [x] 1.2 Report the QoS families (once however many chunks fail) and the two RED companions. Verify with a test that fails two of three `qos_read_ops` chunks plus the failure counter and gets the two names in order
- [x] 1.3 Report `up` when the retention probe fails, and `DegradedRouteResolution` for a collected key with no entry or a failed entry (D2). Verify with tests on both resolver paths (per key and batch) for: one error in ten, more keys than `maxRouteKeys`, a batch that panics, and answers that are only misses (not reported)
- [x] 1.4 Test the absences that must not be reported: `alerts` served by no backend, a zone no backend declares, a successful portable `ALERTS` retry, and queries that return nothing. Test that a failed portable retry is reported, and that storage and k8s builds report `ALERTS` only
- [x] 1.5 Add a component test that fails one optional query on `GET /v1/graph` and checks that the body has exactly `apiVersion`, `clusters` and `elements` and that no response header names the query (the goldens are built by hand and cannot show a leak). Verify it passes, and that `go test ./pkg/... ./internal/api/ -race` leaves `internal/api/testdata/golden` unchanged
- [x] 1.6 Document `DegradedInputs` in `.claude/rules/graph-model.md`, rewrite its Job → CronJob sentence, which names the two removed symbols, and state the `route_resolution` report in `.claude/rules/route-resolution.md`. Verify that `grep -rn 'JobAnnotationsDegraded\|fetchOptionalTracking' pkg .claude CLAUDE.md docs` finds nothing

## 2. Ended context (`pkg/build`)

- [x] 2.1 Make `Builder.freeze` return the ended context's error, classify it in `Build` and `buildStorage` (D3), and adapt the two tests that call `freeze` directly (`build_k8s_test.go`, `topology_order_test.go`). Route every storage wait through `waitSignal`, which must not report a signal once the context has ended (the data race recorded in D3). Verify with tests, run with `-race`, for:
  - a resolver that outlives the deadline (`ReasonTimeout`) and a caller that cancels (`ReasonCanceled`);
  - a storage build whose context ends right after one family's answer, for `volume_labels`, the claim info, the claim bindings and `kube_pod_info`, repeated enough to fail reliably without the check;
  - a storage and a k8s build over a warm query cache with a cancelled context;
  - a component test that `/v1/graph` still answers `504` `timeout` and moves the rejected-build counter by exactly one
- [x] 2.2 Add the `# NOT breaking —` entry to `docs/BREAKING.md` with this correction under "What changed", and state in `.claude/rules/route-resolution.md`, and in the `CLAUDE.md` line that says route resolution can never fail a build, that the build's own ended context fails the build while a resolution failure does not. Verify that the entry has the same sections as the neighbouring ones

## 3. Build result, key and version (`pkg/kubegraph`)

- [x] 3.1 Add `Endpoint`, `Result` and `BuildResult` over one shared parse-and-align step, and turn the three `*FromValues` methods into calls to it (D4). Verify with tests that all three endpoints give the same body as the HTTP handler, that `Start` / `End` are the aligned window, that `DegradedInputs` arrives, and that invalid parameters or an unknown endpoint issue no query
- [x] 3.2 Add `BodyVersion` and `CacheKey` (D5). Verify with table tests for every equivalence and every difference the spec lists, plus:
  - invalid parameters returning the parser's reason;
  - 1600 and 1601 pod roots both giving a key of the usual length, the second failing its build with `invalid_scope`;
  - a window beyond the year 9999 giving a key, and another such window a different one;
  - unsorted input values left unchanged
- [x] 3.3 Add the recorded golden digests, their test and its rewrite flag in `internal/api` (D6). Verify on a temporary copy of the directory that a changed golden fails with a message naming `kubegraph.BodyVersion` and cannot be re-recorded under the same version, also beside an added one or when renamed, that an added golden alone can, and that a lost record is not created anew
- [x] 3.4 Document storing results outside the engine:
  - `docs/upstream-backend-routing.md`, embedder section: `BuildResult` and `CacheKey` with a short example, the namespace requirement, a short lifetime for degraded graphs, never storing errors, and the known limits of the design's Risks;
  - one paragraph in the embedding section of `README.md` and `README.zh-tw.md`;
  - `CLAUDE.md`: the `pkg/kubegraph` bullet, the rule for raising `BodyVersion`, and the sentence naming the two places that align `end`, which `.claude/rules/upstream-queries.md` repeats;
  - the `docs/BREAKING.md` entry.

  Verify that the example compiles as an `Example` test in `pkg/kubegraph`

## 4. Query-result cache corrections (`pkg/promql`, `pkg/kubegraph`)

- [x] 4.1 Count results that cost more than the budget through `CacheOversizedMetrics`, and export `kube_state_graph_query_cache_oversized_total` from `internal/observability` (D7). Verify with tests that two oversized fetches count two and evict nothing, that a disabled cache counts nothing, that a recorder with only `CacheMetrics` still works, and that `/metrics` lists the counter
- [x] 4.2 Make a negative `Options.QueryCacheTTL` disable the cache in `kubegraph.New` (D8). Verify with a test that a repeated build issues every query again, while zero still gives the default lifetime
- [x] 4.3 Document both:
  - `docs/upstream-backend-routing.md`: the metric row; that a budget smaller than one build makes an identical build miss, which shows as evictions; and that only the budget disables `promql.WithQueryCache`;
  - `.claude/rules/upstream-queries.md`: the metric and the TTL rule;
  - the `docs/BREAKING.md` entry: the TTL correction.

  Verify that `grep -rn query_cache_oversized docs .claude/rules` lists both files

## 5. Integration checks

- [x] 5.1 Run `make ci` and the `pkg/` build, vet and test on Go 1.27.1 with `GOTOOLCHAIN=local`. Verify that all pass and that `git status` shows no change under `internal/api/testdata/golden`, `docs/swagger.*` or any `mocks/` directory
- [x] 5.2 Add a VictoriaMetrics integration test that builds one estate twice through `BuildResult` and gets equal keys, byte-equal bodies and no degraded input. Verify it passes with Docker running
