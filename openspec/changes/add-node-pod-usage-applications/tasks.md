# Tasks

## 1. ReplicaSet collapse tie-break (`pkg/build/topology_owners.go`)

- [x] 1.1 Make `resolvePodOwners` keep the lexically smallest Deployment `owner_name` per `(cluster, namespace, replicaset)` instead of the last row (D4), with a unit test that feeds the two Deployment owner rows in both orders and gets `web-a` both times; verify `go test ./pkg/build/ -run 'ResolvePodOwners|Owner'` and `go test ./internal/api/ -run Golden` pass with no golden diff
- [x] 1.2 Extend `assertLookupMatchesBatch` (`podapplication_test.go`) with the two-Deployment-owner case and check that `ResolvePodApplication` and the index now agree; verify `go test ./pkg/build/ -run TestResolvePodApplication_MatchesBatchResolver` passes

## 2. Shared batch resolver (`pkg/build`)

- [x] 2.1 Lift `issueNameReads` to a package-level function taking `(ctx, q, window, end, opts, sel, v, mu, reads)`, with the `k8sRead` method forwarding to it as `issuePairReads` already does. Reuse the already package-level `commitNameReads(reads)` as it is. Verify `go test ./pkg/build/ -run 'BuildK8s|K8s'` passes unchanged
- [x] 2.2 Add `resolveApplicationsByPair(ctx, q, window, end, opts, sel, pairs, chunks)` in a new `pkg/build/podapplications.go`, the D2 rounds:
  - pod-owner pair read, then `KeepNamePairs`;
  - `firstStage`, then `secondStage` only when non-empty;
  - the index resolvers with `jobAnnotationsDegraded=false`;
  - projection to the request identity and `pairs`.

  Verify with unit tests on `pkg/internal/promqlfake` (its per-matcher filtering over-returns the cross pairs, so no `stubQuerier` is needed) covering:
  - round counts: one when no pod has an owner, two on a read-ahead hit, three on a miss;
  - a cross pair neither resolved nor widening a controller scope;
  - fail-closed per family naming the query (`*QueryError`), including a failure of the second pod-owner chunk;
  - cancellation;
  - shuffled rows giving an identical map;
  - the tracking-id fixture `a-app` then `b-app` resolving `a-app`;
  - no mutation of returned samples (the `TestCachedSamplesNotMutated` pattern)
- [x] 2.3 Add `PodApplicationsRequest`, `ErrInvalidPodApplicationsRequest` and the exported `ResolvePodApplications(ctx, promql.Querier, req)` (D1, D3):
  - validation of identity values, `unknown`, label keys (`cluster` / `namespace` / `pod` reserved), instant and window, and pairs with an empty half;
  - the 1600-pair and 16-chunk caps, with the validated chunks passed through;
  - an empty pod list returning a non-nil empty map;
  - a single `QuerierFor(sel)` binding when `q` is a `promql.QuerierSource`.

  Verify with unit tests for:
  - every rejection, asserting zero upstream calls;
  - the pinned `p0001`…`p1600` fixture plus a repeat being accepted, and a 17-chunk fixture under 1600 pairs being rejected;
  - one `QuerierFor` call per request with the zone selector;
  - rendered-query assertions for the `az` / `env` / `cluster` matchers with default and custom label keys;
  - no query outside family `ksm` on an `appmeta`-serving table;
  - a plain `promql.Querier` and a `QuerierSource` giving the same result;
  - fixed self-metric names through a real `Router` and a naming client
- [x] 2.4 Add `TestResolvePodApplications_ThreeWayParity` checking `batch == ResolvePodApplication == index` over the fixtures of 1.2 plus the Job → CronJob hop, the Job's own annotation, a malformed tracking-id, an ownerless pod and a `ReplicationController` owner; verify `go test ./pkg/build/ -run 'ThreeWayParity|MatchesBatchResolver' -race` runs and passes both tests
- [x] 2.5 Document `ResolvePodApplications` in four places:
  - `docs/upstream-backend-routing.md`, beside "Pod ArgoCD Application": the request, rounds, cap, fail-closed and window semantics;
  - `docs/pod-application-lookup.zh-tw.md`: the batch section, the request table and errors;
  - the README embedding paragraph in `README.md` and `README.zh-tw.md`, replacing the "two lookups" sentence;
  - the pod Application paragraph of `.claude/rules/graph-model.md`, and the end-alignment rule in `.claude/rules/upstream-queries.md` (the lookups that take an explicit instant and align nothing).

  Verify that `grep -l ResolvePodApplications` lists all six files

## 3. Node pod usage opt-in (`pkg/build/nodepodusage*.go`)

- [x] 3.1 Add the opt-in fields and validation (D5 Seam, Label keys):
  - `NodePodUsageRequest.ResolveApplications`, `PodUsage.Application` and `NodePodUsage.ApplicationsDegraded`;
  - with the opt-in on, `validateLabelKeys` also rejects `namespace` / `pod`;
  - in `ResolveNodePodUsage`, after `req.validate()`, assert `promql.Querier` (failing with `ErrInvalidNodePodUsageRequest` before any query) and bind `QuerierFor` once when available.

  Verify with unit tests, on a test-local struct embedding `MockNodeUsageQuerier` and `promql` `MockQuerier`, for:
  - the instant-less querier rejection, with zero calls;
  - the `pod` key rejected with the opt-in on and accepted with it off;
  - opt-in off issuing exactly discovery plus the 8 legs, so `_SelfMetricNamesAreFixed` and `_UndeclaredZoneIsNotObserved` stay green unchanged;
  - an opted-in naming test whose client returns a complete `kube_pod_info` row and a ReplicaSet → Deployment chain, asserting the names are the existing nine plus the nine chain names;
  - a two-zone `Router` asserting every Application query reaches only the request zone's backend
- [x] 3.2 Start the application wave from the discovery goroutine on `discoveredPods(rows)` pairs, under `gctx`, as D5 specifies:
  - `recoverScopedPanic`, the result carried on new `nodeUsageReads` fields, and `nil` returned to the errgroup;
  - no wave when discovery lists no pod;
  - after the existing checks, the `settleAppMetadataRead`-style settle: fill, return the context's error, degrade on a `*QueryError` with one Warn naming the query, or fail on anything else.

  Verify with unit tests for:
  - the pod-owner read issued while the range legs are held, before any of them returns;
  - the idle node issuing no instant query;
  - the degrade on a `kube_job_annotations` failure (usage populated, every Application empty, no CronJob substitution) and on a `kube_pod_owner`-only failure, each with exactly one captured Warn;
  - a recovered panic failing the request;
  - a range-leg failure still failing and cancelling the wave;
  - a deadline during a controller read returning the deadline error;
  - the missing-usage error winning over that deadline and over a degraded wave;
  - the series bound winning over a degraded wave;
  - a usage-only pod with an empty Application and no query naming it;
  - 2000 discovered pods with `MaxSeries` 2000 not rejected and all resolved
- [x] 3.3 Set `Application` in `assemblePods`; verify the `_Deterministic` and `_CallerMutationIsIsolated` tests pass with the opt-in on and shuffled owner and annotation rows
- [x] 3.4 Document the opt-in in four places:
  - `docs/upstream-backend-routing.md` "Node pod usage": the field, the querier requirement, the label-key rule, timing, window, degrade and usage-only pods;
  - `docs/upstream-metrics.md`: the node pod usage introduction and outcome text, plus the `--metric-annotations-allowlist` precondition;
  - the README embedding paragraph in `README.md` and `README.zh-tw.md`;
  - the `ResolveNodePodUsage` doc comment.

  Verify that `grep -l ResolveApplications` lists the four Markdown files and `pkg/build/nodepodusage.go`

## 4. Integration and release notes

- [x] 4.1 Extend `internal/integration/node_pod_usage_test.go` with timestamped `kube_pod_owner`, `kube_replicaset_owner`, `kube_deployment_annotations`, `kube_job_owner`, `kube_job_annotations` and `kube_cronjob_annotations` fixtures. Cover a Deployment pod, a CronJob pod that left mid-range, and an ownerless pod, through both the opt-in and a direct `ResolvePodApplications` call on the same data. Verify `go test ./internal/integration/ -run NodePodUsage` passes with Docker
- [x] 4.2 Add a `# NOT breaking — batch pod Application lookup` entry at the top of `docs/BREAKING.md` (What changed / Unchanged / Who is affected / Migration), including the D4 ReplicaSet tie-break; verify the entry follows the format of the existing node pod usage entry
- [x] 4.3 Stage the docs edits (`check-docs` compares `docs/` against the index), then run `make ci`; verify lint, vuln, test, check-docs, verify-mocks (no mock diff expected) and the containment checks all pass
- [x] 4.4 Build, vet and test `./pkg/...` on Go 1.27.1 with `GOTOOLCHAIN=go1.27.1 go vet ./pkg/... && GOTOOLCHAIN=go1.27.1 go test ./pkg/...` (the `embedder-go` CI job, which `make ci` leaves out); verify both commands exit 0, or record that the check was left to the CI job

## Workflow follow-up

- Run `/opsx:verify` against this change before archiving.
- Archive the change after review with `openspec archive add-node-pod-usage-applications`.
