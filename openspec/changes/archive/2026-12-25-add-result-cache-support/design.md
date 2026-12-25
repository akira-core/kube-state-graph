# Design

## Context

See `proposal.md` (Why) for motivation and `specs/` for the requirements. The current state that shapes the approach:

- **Failed optional reads are swallowed in five places**, each with a log line and no trace on the graph:
  - the optional first-wave legs, in `fetchOptionalVia` (`pkg/build/topology_read.go:166-197`). It can set a `*bool`, but only `kube_job_annotations` passes one (`topologyplan.go:78`), and the flag never leaves the package;
  - the six QoS families, per chunk, in `runQoSChunk` (`pkg/build/qosscope.go`);
  - the two RED companions, as `failErr` / `durErr` (`pkg/build/servicegraph.go:155-166`);
  - route resolution, per key (`pkg/build/routeprescan.go:445-544`): a failed entry, a key over `maxRouteKeys`, or a key with no entry because nothing answered it;
  - the retention probe, whose error lets an empty graph through (`pkg/build/build.go:134-143`).
- **`graph.Graph` already carries one build fact beside its nodes and edges.** `ClusterIdentities` is set in `Builder.freeze`, where every build path ends (`build.go:533-539`).
- **The `*FromValues` methods drop the graph.** They return `(cytoscape.Body, error)`, so a field on `Graph` alone does not reach their callers.
- **The engine's alignment is private.** `Engine.endAlign` has no getter, and `BuildFromValues` applies it after parsing. A key derived outside the engine cannot know which window was built.
- **Parsing already normalises most of a request.** Roots are sorted and de-duplicated by `graph.NewStorageScope`. The `/v1/graph` selector values are not: they alias the caller's `url.Values` in request order (`pkg/kubegraph/parse.go:101-107`).
- **The query cache already limits what a rebuild costs.** A failed query is never cached, so rebuilding a degraded graph soon after re-issues the failed queries and reads the others from the cache, as long as they fit its budget.

## Goals / Non-Goals

**Goals:**

- One mechanism records every swallowed read, so an optional query added later is reported without extra code.
- The key and the body come from one parsed request, so they cannot disagree.
- No golden file changes, no signature changes, no new dependency.

**Non-Goals:**

- Storing graphs or bodies here. The `graph-api` "Cache scope" rule stands: the in-process cache holds upstream query results only.
- Refusing to return a degraded graph. Degrading stays the contract of `/v1/graph`.
- Advising a lifetime through the API. The caller knows its own tolerance; the documentation gives the reasoning.

## Decisions

### D1. A field on `Graph`, filled by one collector

```go
// pkg/graph
type Graph struct {
    // ...
    // DegradedInputs names the inputs whose read failed and was skipped,
    // sorted, without repeats. Nil for a complete build. Never serialised.
    DegradedInputs []string
}

// pkg/build
const DegradedRouteResolution = "route_resolution"
```

- **Collector.** `topologyVectors` gains `Degraded map[promql.Query]bool`, written through `markDegraded(v, mu, q)`, a twin of `markScopeIssued`. `fetchOptionalVia` calls it where it swallows an error, and `readScopedQoS` calls it for a family when any chunk swallowed one. The portable `ALERTS` retry runs inside the issue function, so a successful retry never reaches the swallow point.
- **It replaces the existing flag.** `JobAnnotationsDegraded`, `topologyLeg.degraded` and `fetchOptionalTracking` go away. The Job → CronJob gate reads `v.Degraded[promql.QJobAnnotations]`. Two ways to record one fact would drift.
- **Path to the graph.** `readTopology` sets `Topology.DegradedInputs` beside `RawSeriesCount`; `resolveServiceGraph` sets `ServiceGraphResult.DegradedInputs`; `Build` joins both, adds `up` when the probe failed, and `freeze` sorts and compacts them onto the graph. `scopeMu` moves above the first launch in `readTopology`, because the first-wave legs now use it.
- **Names** are the bare query names, which are already the `query` label of the self-metrics, so an operator can match the two. They are plain strings because `pkg/graph` does not import `pkg/promql`.

**Alternatives:**

- **Return a second value from `Build*`.** Rejected: it breaks every embedder.
- **A callback or metrics hook.** Rejected: the caller would have to match events to concurrent builds.
- **A boolean.** Rejected: `kube_pod_container_info` can fail on every build of a very large estate, where it meets an upstream series limit. A caller has to be able to accept that one and still distrust the rest.

### D2. Only a failed read counts

A family that no backend serves, and a zone that no backend declares, return an empty vector without an error. They are not reported, because they follow from the routing table: they last until the table changes, and a short lifetime would not improve the next answer. A zone nobody serves keeps its warning.

For route resolution one rule covers all cases: after `resolveRouteQueries`, a collected key with no entry, or with a failed entry, is unanswered. Dropped keys have no entry, so `maxRouteKeys` needs no separate check. A miss outcome is an entry, so it does not count.

### D3. The ended context is checked in `freeze`

An ended context fails a query that is sent or waited for, but three paths go on without an error:

- the later rounds of a storage read wait for an earlier round or for the context, and return nil when the context ends first (`waitSignal` in `pkg/build/flowless.go`, and the same select in the pod, node, controller, claim, volume-label and QoS reads). If no query is in flight at that moment, nothing fails and the later rounds are missing;
- route resolution stops asking and leaves the endpoints external;
- a query answered from the query-result cache never looks at the context (`guard.instant`).

An experiment on a storage build with an `aggr` root, its context ended right after one family's answer, returned a nil error in 20 of 20 runs for each of four families, with some nodes and in most cases every edge missing.

`Builder.freeze` is where every graph build ends, so it returns `ctx.Err()` before it bakes anything, and its two callers (`Build` and `buildStorage`, which also runs `BuildK8s`) pass that to `classifyReadError`. A graph build added later is covered without its author knowing the rule. The check also covers a retention probe that failed because the build's context ended.

Over HTTP the error now comes from `runBuild` instead of `stageErr`. Status, reason, message and the single `BuildRejected` increment stay the same.

**The waits also had a data race, fixed here.** `waitSignal` returned "go on" when its signal channel was closed, but a read that gives up waiting on the ended context closes its own channel too. The reads waiting on that one then used rows an earlier read was still writing (the QoS and flowless readers against `readRootedVolumeLabels`, found by the race detector in the D3 storage test). `waitSignal` now answers "go on" only when the context is still live after the signal, and every hand-written copy of that select calls it. No build that completes changes: the graph the race could corrupt is one this section turns into an error.

**Alternatives:**

- **Make every wait return the context's error.** Rejected: the waits return nil on purpose, so that a failed sibling's error is the one reported, and each new wait would have to remember the rule.
- **Check in the `*FromValues` methods after serialising**, as the HTTP handler does. Rejected: `Engine.Build` and `BuildStorage` callers would keep the fault, and a body finished just after the deadline is still correct.

### D4. `BuildResult`, with the endpoint as a parameter

```go
// pkg/kubegraph
type Endpoint string
const (
    EndpointGraph        Endpoint = "graph"
    EndpointStorageGraph Endpoint = "storage-graph"
    EndpointK8sGraph     Endpoint = "k8s-graph"
)

type Result struct {
    Body           cytoscape.Body
    Start, End     time.Time // aligned: the window Body describes
    DegradedInputs []string
}

func (e *Engine) BuildResult(ctx context.Context, ep Endpoint, v url.Values) (Result, error)
func (e *Engine) CacheKey(ep Endpoint, v url.Values) (string, error)
```

One unexported step parses the values for an endpoint and aligns the window. It returns the parsed request, the aligned window, and the build and projection to run. `BuildResult` runs them and `CacheKey` hashes the request. `BuildFromValues`, `BuildStorageFromValues` and `BuildK8sFromValues` become `BuildResult` with their endpoint, returning `Body`.

A cache in front of the engine treats the three endpoints alike, so one method with a parameter fits it better than three more methods. `End` is returned because a caller may keep a historical window longer than one that ends now.

**Alternative:** a prepared-request object with `Key()` and `Build()`. Rejected: it saves one cheap parse and adds a type to learn.

### D5. The key is a digest of the parsed request

`v<BodyVersion>:<endpoint>:<hex SHA-256>`, where the digest is over the JSON encoding of the aligned window and the parsed request.

- **The whole request struct is encoded**, not a list of chosen fields. An exported field added to `Request`, `StorageRequest` or `K8sRequest` later enters the key without anyone remembering it. The failure mode is an extra miss, not a wrong hit.
- **The request's own `Start` and `End` are cleared first**, and the aligned pair is encoded beside it. Left in, the caller's raw instants would give two requests of one alignment step different keys.
- **Normalisation before encoding.** The four selector lists go through `nonEmptySorted`, which returns new slices, and an empty scope set becomes nil. Roots, `prune`, `io_rollup` and `io_delta` are already canonical after parsing.
- **JSON** quotes every value and sorts map keys, so it is unambiguous and deterministic without a format of our own. The parsers reject invalid UTF-8, which JSON would otherwise fold together.
- **The two instants are encoded as Unix seconds and nanoseconds.** `time.Time` refuses to encode a year above 9999, which the parser accepts as Unix seconds. With this, a key fails only where parsing fails. (`AlignWindow` itself is exact only from 1678 to 2262, where `UnixNano` does not wrap. Outside that range equal requests still share a key, but two requests of one step may not.)
- **A request that parses but that the build refuses has a key.** The root-set cap depends on the byte budget and the configured label names, which the key leaves out. Its build fails without a query and there is nothing to store.
- **The version and endpoint are in clear text**, so an operator can find or delete one kind of entry.

**The key leaves the engine's configuration out.** The engine can see that a resolver is set and which label names are configured, but not which upstream or route store lies behind an interface. A key covering part of the configuration would look complete. One rule is easier to follow: the key names the request, the caller's namespace names the engine and the tenant. `promql.Table.String()` is not such a namespace, because it hides user names.

**Alternatives:**

- **A namespace argument to `CacheKey`.** Rejected: a caller normally wants its namespace as a readable prefix, to delete by it.
- **`url.Values.Encode()` of the raw parameters.** Rejected: it separates requests that differ only in defaults, order or ignored parameters, and does not know the alignment.

### D6. `BodyVersion` is a constant guarded by the goldens

`const BodyVersion = 1` in `pkg/kubegraph`. A file in `internal/api/testdata` records that version and one digest per golden. A test compares it with the goldens and the constant, and a flag of its own rewrites it:

- a recorded golden whose digest changed fails the test with a message naming the constant, and the flag refuses to rewrite the file until the constant is raised;
- a golden that was only added, removed or renamed needs a rewrite, not a new version;
- a golden that disappears while an unrecorded body appears counts as changed, because a scenario renamed and altered at once looks exactly like that;
- a missing or empty record is an error that asks to restore it, and the flag does not create one: without a record nobody can tell what changed.

The file also holds one digest over all goldens, on the line below the version. Two branches that each raise the version to the same number then conflict there, where they would otherwise merge cleanly and ship two different sets of bodies under one version.

That digest alone would be shorter, but `-update` rewrites every golden at once. A change that adds one golden and alters another by accident would then look like an addition.

The goldens do not cover every build rule, so `CLAUDE.md` gets the rule in words: a change that can alter a body for the same request and upstream data raises `BodyVersion`.

**Alternative:** read the module version from `debug.ReadBuildInfo`. It needs no upkeep, but it is missing or `(devel)` under a `replace` directive and in some build systems, where two versions would then share keys. The documentation suggests adding the module version to the namespace for a caller that wants a cold cache on every upgrade.

### D7. Oversized results: a new optional interface

```go
// pkg/promql
type CacheOversizedMetrics interface{ IncCacheOversized() }
```

`queryCache.put` calls it where it returns early because the entry costs more than the whole budget. It is found by type assertion on the recorder already passed in, like `CacheMetrics` itself, so no existing implementation breaks. The counter has no `query` label: `kube_state_graph_upstream_query_result_series{query}` already shows which queries are large.

The counter does not show the more common sizing fault, a budget smaller than one build. There the entries evict each other and an identical build misses again. While planning this change, a synthetic build of 100,100 series against the default budget of 100,000 re-issued 1,202 of its 1,240 queries on an identical second run. That already shows as evictions, so the documentation explains it instead of a second metric.

### D8. The negative lifetime is resolved in `kubegraph.New`

`resolveDuration` turns a negative `QueryCacheTTL` into zero, and `promql.WithQueryCache` reads zero as "use the default". `New` passes a zero budget when the lifetime is negative. `WithQueryCache` keeps its documented rule: only the budget disables the cache.

## Risks / Trade-offs

- **[A caller ignores `DegradedInputs`]** → It is as well off as today. The embedder section says so in its first lines.
- **[A caller refuses to store degraded graphs, and one input fails on every build]** → Every request would rebuild. The documentation recommends a short lifetime instead of none.
- **[Someone changes a body and does not raise `BodyVersion`]** → The golden test catches serialised shapes, `CLAUDE.md` the rest. The damage is bounded by the caller's lifetime.
- **[Two tenants share a store without a namespace]** → One would see the other's graph. The `CacheKey` comment and the documentation state it as a requirement, not a hint.
- **[The report misses upstream losses nobody signals]** → Known limits, listed in the documentation:
  - a VictoriaMetrics cluster can answer from part of its storage nodes and mark it `isPartial`, which the Prometheus client library does not expose;
  - upstream warnings are only logged;
  - samples near the current time may still change after a graph was stored.
- **[`Topology` loses the internal `JobAnnotationsDegraded` flag]** → It is unexported state of `topologyVectors`. One test names it and is updated.

## Migration Plan

Nothing to migrate. An embedder that sets a negative `QueryCacheTTL` gets no query cache after the upgrade, and has to use `0` for the default lifetime. Rollback is a revert: no stored data depends on this change until an embedder adopts the key.
