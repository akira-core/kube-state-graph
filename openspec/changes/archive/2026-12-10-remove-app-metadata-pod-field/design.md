# Design

## Context

See `proposal.md` for the motivation and `specs/` for the requirements. Three facts about the current code shape this design:

- **One parse point covers every endpoint.** `parseTopology` (`pkg/build/topology.go`) is the single consumer of the application-metadata vector for `/v1/graph`, `/v1/storage-graph` and `/v1/k8s-graph`. It calls `resolveAppMetadata` and, when `v.AppMetadata != nil`, builds `Graph.NamespaceMetadata` / `Graph.ApplicationMetadata`; a nil vector is the metric-unset shape. The pod pick (`metricApps`) is the only reason the resolve call runs when the vector is nil.
- **The metric is read on three paths with three error behaviours.** `/v1/graph` reads it as a first-wave optional leg through `fetchOptionalVia` (degrades, Warn with the raw error chain). `/v1/storage-graph` reads it in `readScopedAppMetadata` → `issueAppMetadata` → `issueScopedFamilies` inside the topology errgroup (fails closed, cancels every sibling wave). `/v1/k8s-graph` reads it as one member of `k8sRead.fanOut`'s `r.parallel` round (fails closed, cancels the claim, node and controller members). In both scoped paths `issueAppMetadata` writes only local `parts` and the vector reaches `v.AppMetadata` only on success; the router's fan-out already fails a whole query on any backend error. Whole-vector discard therefore already holds structurally — only the error handling has to change.
- **The `pod` field has three consumers and some dead weight after them.** The pod pick, the `application=` seed (`appscope.go`, plus `appMetadataRootChunks`, `appMetadataSeedActive`, `appMetadataSeedCap`, `rejectWideAppMetadataSeed`, `appMetadataPodKeys`, `unionPodSeriesKeys`, `promql.RenderAppMetadataByApp`) and the lookup (`lookupUsesAppMetadata`, `appMetadataRows`). `promql.AppMetadataMatcherCost` is used only by the seed. `promql.FamilyServer` and `appMetadataServed` stay live (k8s wrapper, scoped read gate).

## Goals / Non-Goals

**Goals:**

- One classification rule for an application-metadata read error, shared by all three endpoints, so the Warn text, its attributes and the fatal/degrade split cannot drift.
- `parseTopology` stays a pure function of its vectors; the once-per-field Warn state lives on an instance, not in a package global.
- No production code exists only for tests (no reset hooks, no setters); no `pkg/` → `internal/*` import; mocks unchanged.

**Non-Goals:**

- Making any other optional family degrade on `/v1/storage-graph` or `/v1/k8s-graph`, or adding a per-family error class to `issueScopedFamilies`.
- Changing `kube_state_graph_upstream_query_failures_total` or `Client.Instant`'s own Error log on a failing query (it still counts and logs per chunk and backend).
- Changing the namespace-scoped read, its chunking, its `appmeta` routing, or any group pick rule.

## Decisions

### D1. One degrade classifier above `issueAppMetadata`, keyed on the group context

A single unexported helper in `pkg/build` classifies the outcome of one application-metadata read, in this order:

1. `err == nil` → keep the rows.
2. The context the read ran under is done → return `err` unchanged, no Warn. That context is the readTopology errgroup context (storage), the `r.parallel` round context (k8s) or the readTopology errgroup context (`/v1/graph`). Each descends from the caller's context, so a cancelled caller or an expired deadline is always caught here; `classifyReadError` keeps mapping it to 499 / 504. A cancel caused by a failing sibling is also caught: errgroup records the sibling's error first, so the build fails with the sibling's reason and no misleading degrade Warn is logged.
3. `errors.As(err, *QueryError)` → degrade: leave the vector nil, log one Warn, return nil so the errgroup does not cancel siblings.
4. Anything else (a panic converted by `issueScopedChunk`, the "no scoped rendering" error) → return `err`, fatal. Same as a panic on the `/v1/graph` leg today.

Call sites: `readScopedAppMetadata` around `issueAppMetadata`; the app-metadata member of `k8sRead.fanOut` around `issueAppMetadata`; and a dedicated case for `QAppMetadata` in `readTopology`'s first-wave start switch, whose issue function wraps the raw `q.Instant` error with `wrapQueryError` before classification (`fetchOptionalTracking` does not wrap; without it a real `/v1/graph` upstream failure would turn into a 502).

*Why not the proposal's literal `optionalQueryFatal(callerCtx, err)` at each site:* it needs the caller context threaded into `readScopedAppMetadata` and `k8sRead` (neither has it), it degrades panic- and render-converted errors that `/v1/graph` treats as fatal, it keeps logging a degrade Warn when a sibling cancelled the group, and three copies of the rule would drift. *Why not a per-family error class in `issueScopedFamilies`:* it is per chunk by nature (fights whole-vector discard and one-Warn-per-build), and it breaks that engine's documented "no per-family error class" invariant for a single consumer. *Why not only exempting `QAppMetadata` in `topologyPlan.failsClosed`:* the scoped readers never consult that predicate, so on its own it changes nothing; it is not used.

### D2. The degrade Warn carries no error chain

The Warn keeps the existing message `optional topology query failed; continuing with empty vector` and the attribute `query=app_metadata`, and drops the `error` attribute. The error chain embeds the backend URL (`url.Error`), the backend name, and possibly an upstream `bad_data` message echoing the rendered query with the configured metric — all forbidden by the scenario "The Warn carries no configured name or URL". `Client.Instant`'s own Error log already records the full error for operators. This also changes `/v1/graph`'s Warn, which today logs the raw error.

### D3. Removal is structural, with no shim

- `resolvePodApplications` loses its `metricApps` parameter, so "controller chain only" is enforced by the signature, not by an empty map. `appMetadataIndex.podApps` and the pick in `appMetadataPicks.add` go.
- `parseTopology` calls `resolveAppMetadata` and builds the group maps only when `v.AppMetadataSource != nil && v.AppMetadata != nil` (a nil source with a vector must not be dereferenced). An empty non-nil vector still yields non-nil empty group maps, as today. The `len(v.AppMetadata) > 0` guard applies only to the missing-label check and its stash (D5), because the router and query cache return `model.Vector{}` (not nil) for zero rows, and a build that read no row must not warn.
- The `application=` seed and every helper only it uses are deleted, along with the `rejectWideAppMetadataSeed` call in `readTopology` and the then-unused `pkg/graph` import in `appmetadata_scope.go`. The tracking-id cap in `plan.prepare` is the only remaining root cap.
- The lookup loses `PodApplicationRequest.AppMetadata`, `lookupUsesAppMetadata` and `appMetadataRows`; an ownerless pod returns `""` before any pinning, and `pinScope` runs only on pod-owner rows.
- `promql` loses `AppMetadataSource.Pod`, `DefaultAppMetadataPodLabel`, `RenderAppMetadataByApp` and, because only the seed used it, `AppMetadataMatcherCost` (an extra Go API removal beyond the proposal's list). `Validate` drops `pod` from its field table, so the label `pod` becomes bindable by another field.

### D4. A tombstone list in `internal/config` for the removed field

`Config.AppMetadata()` checks each `field=label` entry against a small removed-field set (`pod`) inside the per-entry loop, before the known-field check, returning `app-metadata-labels: field "pod" was removed`. Entries are still processed left to right, so with several bad entries the first one decides the error; with no metric configured, the existing "requires app-metadata-metric" error still wins. Both orders are pinned by tests. The tombstone lives in config parsing, not in `pkg/promql`, because an embedder never parses these flags. `appMetadataDefaults` keeps exactly the eight live fields so `TestAppMetadataFieldListsAgree` keeps holding.

### D5. Missing-label state on the `Builder`, observation on the `Topology`

- `resolveAppMetadata` makes one read-only pass per row over the eight bound labels, before any skip, setting a presence bit for each label with a non-empty value. Absent and empty are the same thing (Prometheus and VictoriaMetrics never return an empty value, and every pick skips `""`). Presence must not reuse the picks' reads: `ns_group_owner` is read only when `ns_group` is set, and `deploy_time` only when `app` and `user` are.
- The same pass counts the join-key skips, exclusively: a row with an empty namespace is counted only as namespace-skipped and leaves every pick (a new early return in `appMetadataPicks.add`, placed after the cluster bucketing so the existing missing-cluster Warn counts do not move); a row with a namespace and an empty `app` is counted as app-skipped whatever its `user` holds. A namespace-less row still counts toward label presence ("every row that build read").
- `parseTopology` logs the per-build Debug line (`app_metadata_rows_skipped` with both counts) when either count is non-zero, separate from `app_metadata_deploy_time_unparsed`, and stores the missing `(field, label)` pairs in an unexported `Topology` field (as `alertWindow` is carried today).
- The `Builder` holds a zero-value per-field once array (`atomic.Bool` with `CompareAndSwap`). A `Builder` method emits one `slog.WarnContext(ctx, …)` per newly-missing field, in fixed field order, with `query=app_metadata`, `field` and `label` — never the metric name. It is called right after the topology read succeeds in `Build` and in `buildStorage` (which also serves `BuildK8s`), so a cancelled, timed-out or failed read never spends the once, and a degraded read (vector nil) never reaches it.

*Scope of "once per process":* the server constructs exactly one `Builder` per process, so per-Builder is per-process there. An embedder gets one Warn per `kubegraph.Engine`; a direct caller of the exported `ReadTopology` gets the Debug line but no Warn. *Why not a package-level once table:* tests would become order-dependent under `-shuffle=on` (24 existing builds with application metadata read rows missing optional labels and would spend the once first), a reliable test would need a production reset hook, and one Engine could silence another's Warn under a different label binding.

### D6. Scan-count shape on a degraded scoped read

A degraded storage or k8s read is absent from `RawSeriesCount` (its chunks are never marked issued), while a degraded `/v1/graph` leg tallies present-and-zero as today. Both shapes are log-only (`largest_leg`, `raw_series_counts`), never the body; aligning them would mean marking a failed read as issued. Pinned by tests so the asymmetry is deliberate.

## Risks / Trade-offs

- [The `/v1/graph` call site forgets to wrap the raw error] → a real upstream failure becomes fatal on `/v1/graph` (200 → 502). Mitigation: the existing `/v1/graph` degrade component test (`server_app_metadata_test.go`) and `appmetadata_leg_test.go` keep asserting a 200 and the Warn.
- [Upstream evaluation timeout fires before the build deadline] → `Client.Instant` sends `timeout` = remaining − 500 ms, truncated to whole seconds, so a slow `appmeta` store can fail with a non-context error up to ~1.5 s before the deadline and degrade to 200 instead of 504. Accepted: `/v1/graph`'s optional legs already behave so. Tests for the 504 scenario expire the context itself rather than returning a store error.
- [The first build to read rows spends the once] → a narrow storage or k8s build, or a build that later fails at `outside_retention`, may log the Warn; a label missing only in one zone's store stays silent after the first Warn until restart. Accepted: the Warn is a configuration hint, not a per-request signal.
- [Error noise is more visible] → `upstream_query_failures_total{query="app_metadata"}` and the client's Error log still fire per failing chunk and backend, now on a 200. Existing behaviour; documented in `docs/upstream-metrics.md`.
- [Public Go maps lose `{cluster, ""}` entries] → `Graph.NamespaceMetadata` / `ApplicationMetadata` no longer carry rows with an empty namespace. No wire change: `pkg/cytoscape` never synthesises a group for an empty namespace. Recorded in `docs/BREAKING.md`.
- [Example and integration fixtures relied on the metric for pod Application] → `pkg/kubegraph/example_appmetadata_test.go` and `internal/integration/appmetadata_test.go` must gain a controller chain resolving the Application their group-metadata assertions rely on; the integration suite fails only on CI (Docker-gated).
- [Docs drift] → `internal/api/handlers.go` annotations (the `application` parameter and the storage / k8s 502 text) change, so `make docs` regenerates `docs/swagger.{json,yaml}`; CI `check-docs` enforces it.

## Migration Plan

- Operators: remove `pod=…` from `--app-metadata-labels` / `KSG_APP_METADATA_LABELS` before upgrading; startup fails otherwise. No other configuration changes.
- Embedders: drop `AppMetadataSource.Pod`, `PodApplicationRequest.AppMetadata` and any use of `RenderAppMetadataByApp`, `AppMetadataMatcherCost` or `DefaultAppMetadataPodLabel`; the compiler finds each one.
- Consumers: pods previously labelled by the metric now carry their controller-chain Application (or none); a failing `appmeta` store now yields a 200 without the six group fields on `/v1/storage-graph` and `/v1/k8s-graph` instead of a 502.
- Rollback: revert the release; restore any removed `pod=` binding.

## Open Questions

None.
