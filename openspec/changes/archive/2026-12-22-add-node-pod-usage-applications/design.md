# Design

## Context

See `proposal.md` (Why) for motivation. The requirements are in `specs/pod-application-batch-lookup/spec.md`, `specs/node-pod-usage/spec.md` and `specs/cluster-topology-source/spec.md`. The current state that shapes the approach:

- **Two embedder-only lookups, two narrow seams.**
  - `ResolvePodApplication` takes `LabelQuerier` (`QueryLabels` only, `pkg/build/podapplication.go:21-23`).
  - `ResolveNodePodUsage` takes `NodeUsageQuerier` (`QueryLabels` + `QueryRange`, `pkg/build/nodepodusage.go:20-23`).
  - Neither can issue an instant query. `LabelQuery` renders exact equalities only (`pkg/promql/labelquery.go:211-233`), so it cannot carry an alternation over many pods or controllers.
- **The batch machinery already exists in `/v1/k8s-graph`, all on `promql.Querier.Instant`:**
  - the pair-chunked pod reads `issuePairReads` (`pkg/build/k8spairs.go:121-175`), rendered by `promql.RenderNamesAcrossNamespaces` and split by `promql.ChunkNamePairs`;
  - the name-scoped controller reads `issueScopedFamilies` (`pkg/build/scopedread.go:62-120`);
  - the two-stage controller read with a read-ahead guess, `controllerReads.firstStage` / `secondStage` (`pkg/build/k8scontrollers.go:65-112`).
  - `issuePairReads` and `issueScopedFamilies` touch `*topologyVectors` and the mutex only through `markScopeIssued`, which allocates lazily (`topology_read.go:25-32`). A scratch `topologyVectors{}` plus a `sync.Mutex` is enough. `controllerReads{}` is usable at its zero value (`unrequested` allocates, `k8scontrollers.go:41-58`).
- **One statement of the chain.** These index resolvers produce every pod's Application in the graph build:
  - `resolvePodOwners`;
  - `resolveControllerApplications`;
  - `resolveJobCronJobOwners`;
  - `resolvePodApplications` → `resolveOwnerApplication` (`pkg/build/topology_owners.go:31-337`).

  `ResolvePodApplication` reuses `resolveOwnerApplication` through the `ownerAppSource` interface.
- **A known divergence.** `resolvePodOwners` collapses a ReplicaSet with a plain map overwrite (`topology_owners.go:47`), so the last of several Deployment owner rows wins. `ResolvePodApplication` takes the lexically smallest (`minLabel`, `podapplication.go:198`). The existing parity test (`assertLookupMatchesBatch`, `podapplication_test.go:269-327`) does not cover that case.
- **Routing.**
  - `*promql.Router` satisfies `promql.Querier` (`Instant`, `router.go:298`) and `promql.QuerierSource` (`QuerierFor`, `router.go:278`).
  - `Router.Instant` alone fans out to every backend with no zone routing.
  - `fanoutQuerier.Instant` derives the family from the query name, so a name must be a `promql.Query` constant (`fanout.go:250-258`).
  - All nine chain queries are `ksm`, `dimsNamespaced` (`queries.go:319-337`, `family.go:124-133`).
- **Node usage concurrency.** `readNodeUsage` runs discovery and the eight range legs in one `errgroup.WithContext` with no limit and no panic recovery (`nodepodusage.go:234-273`). Discovery's window is `End - Start + lookback`, ending at `End` (`nodepodusage.go:279-293`).

## Goals / Non-Goals

**Goals:**

- One shared, uncapped internal resolver behind both entry points, so the batch, the node usage opt-in, the graph build and the single-pod lookup cannot drift.
- A fixed number of sequential rounds whatever the pod count: one when no pod has a controller owner, two when the read-ahead guess covers every Deployment and CronJob, three on a miss.
- No interface signature change, no new `Query` constant, no mock regeneration.

**Non-Goals:**

- A `kubegraph.Engine` method or an HTTP route.
- Label-based ArgoCD tracking (`app.kubernetes.io/instance`). Only the tracking-id annotation is read, as everywhere else.
- Replacing `ResolvePodApplication`. It stays: optional `az` / `env` with pinning and `ErrAmbiguousPod` is a different contract.
- Latest-wins picks over a window. The build's lexically-smallest rule is kept.

## Decisions

### D1. `ResolvePodApplications` takes `promql.Querier`

```go
type PodApplicationsRequest struct {
    Cluster, AZ, Env string            // all required; Cluster is RAW, `unknown` rejected
    Pods             []promql.NamePair // (namespace, pod); duplicates allowed
    At               time.Time         // required
    Window           time.Duration     // > 0
    LabelKeys        promql.LabelKeys
}
var ErrInvalidPodApplicationsRequest = errors.New("pod applications: invalid request")
func ResolvePodApplications(ctx context.Context, q promql.Querier, req PodApplicationsRequest) (map[promql.NamePair]string, error)
```

- **Routing.** When `q` also implements `promql.QuerierSource`, the function binds `q.QuerierFor(sel)` ONCE with `sel = Selector{AZ:{AZ}, Env:{Env}, Cluster:{Cluster}}`. Every round then shares one routing snapshot and the zone's `ksm` backends. Otherwise `q` is used as given: the matchers still render, so a `promql.Guard(...)` querier gives the same answer over every `ksm` backend. This is the type-assert-an-optional-upgrade pattern `build.New` uses (`build.go:62`, `.claude/rules/upstream-queries.md`).
- **The result** holds only non-empty Applications and is non-nil on success. `promql.NamePair` is reused as the key; it is already exported and comparable.
- **AZ and Env are required.** Every row then composes to the single identity `<az>-<env>-<cluster>`, so projecting `podNameKey{identity, ns, pod}` to `(ns, pod)` cannot collide. `ErrAmbiguousPod` cannot arise.
- **`unknown` is rejected.** The selector renders it `cluster=~"unknown|"`, while the single-pod lookup renders `cluster="unknown"`. Rejecting it, as node pod usage already does, keeps the two lookups from answering differently.

**Alternatives:**

- **`LabelQuerier`.** Rejected: it cannot express the alternations.
- **A new seam interface.** Rejected: `promql.Querier` is already the seam, with a mockery mock (`pkg/promql/mocks/mock_querier.go`).
- **Optional `az` / `env` with per-pod pinning.** Rejected: a `Selector` cannot express "label absent", and per-pod ambiguity outcomes would need their own contract. A caller without a zone can still use the single-pod lookup.

### D2. One internal resolver, uncapped

```go
// resolveApplicationsByPair runs on an already-bound querier.
func resolveApplicationsByPair(ctx context.Context, q promql.Querier, window time.Duration, end time.Time,
    opts Options, sel promql.Selector, pairs []promql.NamePair, chunks []pairChunk) (map[promql.NamePair]string, error)
```

1. **Round 1:** `issuePairReads` with `{QPodOwner, PodLabel, chunks}`, then `promql.KeepNamePairs(rows, PodLabel, pairs)`. Cross pairs are dropped BEFORE the controller round, so an unrequested pod never widens the controller names (spec: "Pairs outside the request are not resolved").
2. **Round 2:** `ctrl.firstStage(&v, owners)` → `nonEmpty` → issue → commit into the scratch `v`.
3. **Round 3:** `ctrl.secondStage(&v)` → `nonEmpty`. Skipped when empty, which is the case when the read-ahead guess covered every Deployment and CronJob.
4. **Resolve:** `resolvePodApplications(resolvePodOwners(v.PodOwner, v.ReplicaSetOwner, mc), resolveControllerApplications(v, mc), resolveJobCronJobOwners(v.JobOwner, mc), false)` with `mc := newClusterResolver(opts.LabelKeys)` and no observe pass. Keep only keys whose cluster is the request identity and whose `(namespace, pod)` is in `pairs`.

`pairs` is sorted and de-duplicated (`promql.SortedNamePairs`); `chunks` is its split, computed once by the caller (D3). A nil `chunks` means the resolver splits `pairs` itself with `chunksOfPairs`, which is what the node usage opt-in passes.

Two details of these rounds:

- **Issuing name reads.** `issueNameReads` is a `k8sRead` method (`k8spairs.go:180`). It becomes a package-level function taking `(ctx, q, window, end, opts, sel, v, mu, reads)`, and the method forwards to it, as `issuePairReads` already does (`k8spairs.go:114-116`). `commitNameReads(reads)` is already package-level (`k8spairs.go:190`) and is reused as is. The new one-element caller of `issuePairReads` made gosec report G602 on its post-wave loop, so that loop now indexes through `read := &reads[ri]`; behaviour is unchanged. The batch then needs no `k8sRead` or `topologyPlan`. `fromRoots` / `fanOut` are not reused, because they read claims and nodes and may issue `app_metadata`.
- **Degrade flag.** `jobAnnotationsDegraded` is `false`, because the scoped engine fails closed: a read that failed returns an error, never a partial vector.

`Options{LabelKeys: req.LabelKeys}` leaves the scope byte budget at `DefaultQoSScopeBatchBytes` (8192). The request exposes no budget.

**Alternatives:**

- **A zero-plan `k8sRead` (`plan.kind = pod`).** Rejected: its orchestration also reads PVC bindings, claims, nodes and the application-metadata metric, and keeps only pods "newest on" a root.
- **N calls to `ResolvePodApplication`.** Rejected: that is two to five sequential queries per pod (proposal, Why).

### D3. The pod-list cap is on the exported function only

`ResolvePodApplications` validates in this order: identity values, label keys, instant and window, pairs. It then applies two caps:

- distinct pairs at most `maxPodRootPairs` (1600);
- `chunksOfPairs(pairs, PodLabel, pairBudget(QPodOwner, opts, sel))` at most `maxRootedVolumeLabelChunks` (16).

It hands those exact chunks to the resolver, so the validated split is the issued split, as `preparePodSeed` does for the pod root (`topologyplan.go:527-558`). Every failure wraps `ErrInvalidPodApplicationsRequest`, not the HTTP-flavoured `NewError(ReasonInvalidScope, …)`, because no HTTP surface maps it.

The node usage opt-in calls the resolver directly with discovery's pairs. They are data-derived, so they are chunked and never rejected (storage-graph rule: a data-derived scope is chunked, never widened or refused). Discovery is already bounded by the label query's 10000 label sets.

Controller-name scopes are data-derived in both paths and chunked by `ChunkScopeWithOverhead` (100 values, 8192 bytes).

### D4. The ReplicaSet → Deployment collapse takes the lexically smallest Deployment

`resolvePodOwners` keeps the smallest `owner_name` per `(cluster, namespace, replicaset)` instead of overwriting.

- **Why:** this makes the build order-independent, as its own doc comment already claims, and equal to `ResolvePodApplication`'s `minLabel`. Only then can the batch-equals-build-equals-single-pod parity hold in this case.
- **Effect on bodies:** it changes a body only when one ReplicaSet reports several Deployment owners in the window, which Kubernetes does not produce for a live object. Goldens are unaffected; task 1.1 runs them to prove it.
- **Spec:** the `cluster-topology-source` delta pins it.

### D5. Node usage opt-in wiring

- **Fields.**
  - `NodePodUsageRequest.ResolveApplications bool`;
  - `PodUsage.Application string`;
  - `NodePodUsage.ApplicationsDegraded bool`.

  All are zero by default, so keyed literals and existing callers are unaffected.
- **Seam.**
  - `req.validate()` cannot see `q`, so the check sits in `ResolveNodePodUsage`, right after `req.validate()` and before `readNodeUsage`. With the opt-in set it type-asserts `q.(promql.Querier)`; a failed assertion wraps `ErrInvalidNodePodUsageRequest`, before any query.
  - If `q` is also a `promql.QuerierSource`, the bound querier is `QuerierFor(Selector{AZ, Env, Cluster})`, taken once before the errgroup starts.
  - `NodeUsageQuerier` is NOT widened: widening would break every embedder type implementing it and force regenerating `MockNodeUsageQuerier`. The rule in `.claude/rules/upstream-queries.md` prefers an optional upgrade.
  - This revises the exploration's first sketch, which widened the interface.
- **Label keys.** With the opt-in set, `validateLabelKeys` also rejects an `az` / `env` key equal to `namespace` or `pod`, the batch's rule. An env key `pod` would otherwise render `pod="<env>"` on every controller read, whose series carry no `pod` label, and every Application would come back empty with no error and no degraded marker. With the opt-in off the existing rules are unchanged.
- **Start.**
  - Inside the discovery goroutine, right after `QueryLabels` returns, the pairs are taken from `discoveredPods(rows)`, the rows left after the empty-`uid` / `namespace` / `pod` filter, matching the result's pod set.
  - When there is at least one pair, it calls `g.Go` for the application wave. Calling `g.Go` from a running member before `Wait` returns is valid.
  - The wave uses `At = End` and `Window = End - Start + lookback`. That window is already proven to fit a `time.Duration` (`validateSpan`).
- **Degrade, all-or-nothing.**
  - The wave goroutine runs under `gctx`, so a range-leg failure cancels it.
  - It always returns `nil` to the errgroup. Its map and its error travel out of `readNodeUsage` on two new `nodeUsageReads` fields (`apps map[promql.NamePair]string`, `appsErr error`), each written once by that goroutine and read only after `Wait`. An application error therefore never cancels the range legs.
  - It defers `recoverScopedPanic` into `appsErr`.
  - After `Wait`, the existing error, series-bound and outcome checks run first and unchanged (spec: "Outcomes are checked in a fixed order"). Then `appsErr` is settled exactly as `settleAppMetadataRead` settles the application-metadata read (`appmetadata_scope.go:131-143`):
    - `nil`: Applications are filled;
    - the parent `ctx` is done: the request fails with an error that wraps the context's error, and the wave's own error when that is a different one (cancellation and deadline are not degraded);
    - an `errors.As` `*QueryError`: every Application is left empty, `ApplicationsDegraded` is set, and one `slog.WarnContext` names its `Query`;
    - anything else (a recovered panic, a "no scoped rendering" error): the request fails with it.
  - Partial maps are never used, so a failed `kube_job_annotations` can never let the Job → CronJob hop fire.
- **Usage-only pods** get no Application and no tail round. A pod only cAdvisor names is one that discovery's `kube_pod_info` read missed, typically inside VictoriaMetrics' `-search.latencyOffset` of now. The `kube_pod_owner` series from the same kube-state-metrics scrape is missing there too. A tail round after `Wait` would add a sequential round to the request's latency, for a pod it would almost never resolve.
- **Assembly.** `assemblePods` reads `nodeUsageReads.apps` (a `map[promql.NamePair]string`) and sets `Application` for each pod, `""` when absent. The map holds only immutable strings, so there is no aliasing concern.

**Alternatives:**

- **Fail-closed, like every other node usage query.** Rejected for the opt-in: it would let an enrichment read kill a usage panel that is otherwise answerable.
- **Per-pod degrade (keep what resolved).** Rejected: it reopens the wrong-value hazard the build gates with `JobAnnotationsDegraded`, and needs per-family bookkeeping.
- **Running the wave after `Wait`.** Rejected: it would add up to three sequential rounds to every opted-in request's latency.

### D6. Tests

- **Batch, unit:**
  - on the recording, name-keyed fake `pkg/internal/promqlfake` (`QueriesFor`, as in `claimseed_test.go:203-212`); the fake applies each matcher on its own, so `namespace=~"dev|shop"` with `pod=~"a|b"` over-returns the cross rows by itself and the cross-pair case needs no `stubQuerier`;
  - rendered-query assertions for the `az` / `env` / `cluster` matchers with default and custom label keys, and no query outside family `ksm` (an `appmeta`-serving table included);
  - a plain `promql.Querier` giving the same result as a `QuerierSource`, and a fixed-name check through a real `Router`;
  - a failure of the second pod-owner chunk;
  - the tracking-id fixture `a-app` then `b-app` resolving `a-app`;
  - every validation rejection with zero calls;
  - cross-pair drop;
  - QuerierSource binding;
  - fail-closed per family;
  - cancellation, including a cancelled caller over a warm query-result cache, whose hits never look at the context (the resolver checks the context after every round);
  - shuffled input;
  - `TestCachedSamplesNotMutated`-style isolation.
- **Parity:** a new `TestResolvePodApplications_ThreeWayParity` checks `batch == single-pod == index` over the RS chain, the Job → CronJob hop, Job-own-annotation, a malformed tracking-id, an ownerless pod and two Deployment owner rows, reusing `assertLookupMatchesBatch`'s fixtures.
- **Node usage, unit:**
  - a test-local struct embedding `MockNodeUsageQuerier` and `promql` `MockQuerier`;
  - opt-in off issuing exactly 1 + 8 queries, so `TestResolveNodePodUsage_SelfMetricNamesAreFixed` and `_UndeclaredZoneIsNotObserved` stay green unchanged;
  - an opted-in naming test whose client returns a complete `kube_pod_info` row and a ReplicaSet → Deployment chain, asserting the name set is the existing nine plus the nine chain names (the existing `namingClient` returns empty vectors, so a plain copy would pass vacuously);
  - a two-zone `Router` asserting every Application query reaches only the request zone's backend, through one binding;
  - the `pod` label-key rejection with the opt-in on, and its acceptance with it off;
  - the captured single Warn, and a `kube_pod_owner`-only failure degrading;
  - overlap (the pod-owner read issued while the range legs are held and before any of them returns);
  - the degrade, cancellation and outcome-order scenarios;
  - a querier without `Instant`.
- **Integration:** extend `internal/integration/node_pod_usage_test.go` with timestamped `kube_pod_owner`, `kube_replicaset_owner`, `kube_deployment_annotations`, `kube_job_owner`, `kube_job_annotations` and `kube_cronjob_annotations` fixtures. Include a pod that left mid-range, using the `appmetadata_test.go` / `graph_e2e_test.go` chains as templates. Add a direct `ResolvePodApplications` case on the same data.

## Risks / Trade-offs

- [Long windows: node usage can span 11000 steps, so `last_over_time` may cover days] → Store limits (`-search.maxQueryDuration`, `-search.maxSamplesPerQuery`) decide. The opt-in degrades rather than failing the usage; the batch fails closed with the query named. Documented beside the existing discovery window.
- [Name reuse over a long window, such as a recreated StatefulSet pod or a renamed Application, resolves by the lexically-smallest rule, not the latest value] → Specified in "Window semantics are those of the graph build" and documented. Same behaviour as `/v1/graph` over the same window.
- [Extra load beside the range legs: up to 16 chunk queries per round, sharing the per-store slots (32) with the 8 range legs and concurrent builds] → Opt-in only. The instant reads are cached and coalesced by the guard, and identical requests on the step grid hit the cache.
- [Controller name reads carry no namespace matcher, so a same-named controller in another namespace adds rows] → Harmless: every index is keyed by namespace, and it costs rows, not correctness (same as `/v1/k8s-graph`).
- [Range legs and application reads may bind different routing snapshots if the table reloads mid-request] → Accepted. Each read set is internally consistent, and the same is already true of discovery versus the range legs.
- [Clusters using label-based ArgoCD tracking resolve no Application] → Pre-existing, stated in the docs.
- [D4 changes a `/v1/graph` body in the multi-Deployment-owner case] → Defensive case only. Noted in `docs/BREAKING.md`'s NOT-breaking entry.

## Migration Plan

- Additive Go API. No configuration, flag or routing-table change; no HTTP route; no new `Query` constant or self-metric label.
- Embedders opt in by setting `ResolveApplications` and passing a `*promql.Router` (already the documented querier), or call `ResolvePodApplications` directly.
- Docs:
  - a `# NOT breaking — batch pod Application lookup` entry at the top of `docs/BREAKING.md`, including the D4 tie-break;
  - the README embedding paragraph (English and zh-TW);
  - `docs/upstream-backend-routing.md` (pod Application and node pod usage sections);
  - `docs/pod-application-lookup.zh-tw.md`;
  - `docs/upstream-metrics.md` (node pod usage introduction and outcome text, the annotation allowlist the opt-in relies on) and the `ResolveNodePodUsage` doc comment;
  - the pod Application paragraph of `.claude/rules/graph-model.md`.
- Rollback: revert the change. Nothing is persisted.
