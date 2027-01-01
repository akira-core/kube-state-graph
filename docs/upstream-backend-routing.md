# Upstream backend routing

`kube-state-graph` assembles one graph from a **set** of Prometheus-compatible
installations. Which installation answers a given query is decided by a routing
table declared in a mounted file, reloadable without a restart.

This exists because two splits are ordinary in production:

- **by availability zone** — metrics are collected per zone and no single
  VictoriaMetrics holds the whole estate;
- **by metric family** — NetApp Harvest series are ingested into a different
  installation from the kube-state-metrics / kubelet / service-graph series.

Without routing, such an estate needs one process per store, which defeats the
point of a cross-cluster graph.

> **Configuring nothing keeps today's behaviour.** With no routing file, an
> implicit backend named `default` at `--prom-url` serves every family (the five
> required plus optional `alerts`), every
> rendered query string is unchanged, and every response body is byte-identical
> to a deployment from before routing existed when the store holds no `ALERTS`
> series.

## Configuration

| Setting | Flag | Environment | Default |
|---|---|---|---|
| Routing table path | `--backends-file` | `KSG_BACKENDS_FILE` | *(unset — implicit single backend)* |
| Reload interval | `--backends-reload-interval` | `KSG_BACKENDS_RELOAD_INTERVAL` | `30s` (`0` disables) |

When both `--backends-file` and `--prom-url` are set, the **file wins** and a
`WARN` says so.

An invalid file **at startup** is fatal: there is no previously-good table to
fall back to, and starting on a guess would route queries somewhere the operator
did not ask for. An invalid file **at reload** is rejected wholesale — see
[Hot reload](#hot-reload).

## File format

YAML or JSON; the same fields either way.

```yaml
backends:
  - name: zone-a
    url: http://vmselect-zone-a.monitoring.svc:8481/select/0/prometheus
    families: [ksm, kubelet, servicegraph, probe]
    zones: [zone-a]
    usernameEnv: KSG_PROM_USERNAME_ZONE_A
    passwordEnv: KSG_PROM_PASSWORD_ZONE_A

  - name: zone-b
    url: http://vmselect-zone-b.monitoring.svc:8481/select/0/prometheus
    families: [ksm, kubelet, servicegraph, probe]
    zones: [zone-b]

  - name: netapp
    url: http://vmselect-netapp.monitoring.svc:8481/select/0/prometheus
    families: [harvest]
```

| Field | Required | Meaning |
|---|---|---|
| `name` | yes | Unique identity. Appears in logs, in `kube_state_graph_backend_query_failures_total{backend=…}`, on query spans, and in the `/readyz` failure body. It is also the **merge order key** — see [Fan-out and merge](#fan-out-and-merge). |
| `url` | yes | Query endpoint. Must parse as an absolute `http` or `https` URL. |
| `families` | yes | Non-empty subset of the six families below. `alerts` is optional: a table that serves it on no backend is valid. |
| `zones` | no | The `az` values this backend holds. **Omitted or empty means every zone** — a catch-all. |
| `usernameEnv` / `passwordEnv` | no | **Names** of environment variables holding this backend's basic-auth pair. |

A table is rejected when it is empty, declares a duplicate `name`, declares an
unparseable or non-HTTP(S) `url`, declares an unknown or empty `families` set,
declares an empty zone string, **or leaves any required family served by no backend** (`ksm`, `kubelet`, `harvest`, `servicegraph`, `probe` — `alerts` may be left unserved). An
unknown field is also rejected: a misspelled `zone:` for `zones:` would silently
turn a zone-scoped backend into a catch-all.

## Query families

Every query belongs to exactly one family. The mapping is hardcoded
(`queryFamily` in `pkg/promql/family.go`) and has no configuration surface.

| Family | Series | Routed by zone? |
|---|---|---|
| `ksm` | every `kube_*` kube-state-metrics series — pod, node, claim, Service, EndpointSlice, owner, instance-label, tracking-id-annotation; and `node_detail_capacity` | yes |
| `kubelet` | `kubelet_volume_stats_used_bytes`, `kubelet_volume_stats_capacity_bytes`; and the eight cAdvisor usage queries of the node pod usage lookup (`container_cpu_usage_seconds_total`, `container_memory_working_set_bytes`, `container_network_{receive,transmit}_bytes_total`, `node_root_{cpu_usage,memory_working_set,network_receive,network_transmit}`); its four [pressure queries](#range-query); and eleven of the [node detail queries](#node-detail-query). These read cAdvisor and node_exporter series, and no graph build issues them | yes |
| `harvest` | every NetApp Harvest series: `volume_labels`, the six `qos_*` families, the two `qos_policy_fixed_max_throughput_*`, `aggr_new_status`, `aggr_space_used`, `aggr_space_total`, `node_new_status`, `node_labels`, `node_cpu_busy`, `node_total_ops`, `node_total_latency`, `node_total_data` | yes — **without a matcher** |
| `servicegraph` | the three `traces_service_graph_*` series | **no** |
| `probe` | the `count(up)` store-health probe | **no** |
| `alerts` | the Prometheus / vmalert `ALERTS` series | yes (matcher AND route). **Optional**: a table serving it on no backend is valid — the overlay is simply off |

`servicegraph` and `probe` carry no request-scoped matcher of any kind, so they
are never narrowed by zone: a `?az=`-scoped request still reaches **every**
backend serving them. Narrowing them would drop edges whose series happen to
live in another zone's store, and the connectivity prune would then delete the
pods on both ends.

`harvest` is routed by zone like `ksm` and `kubelet`, and — unlike them —
carries no `az` or `env` matcher. The `qos_*` families and the restricted
`volume_labels` reads add only their data- or root-derived scope. A catch-all
`harvest` backend (no `zones`) under `?az=` therefore returns every zone's
series, and `?env=` does not narrow Harvest. A series is not required to carry
the configured `az` / `env` labels; see `netapp-harvest-preconditions.md`.
Operators who need the old isolation give each environment its own `harvest`
backend with `zones`.

## Backend selection

For a query of family `F` under a request whose `az` parameter carries the value
set `A`:

1. Candidates are the backends whose `families` contains `F`.
2. If `F` is zone-routed, keep the candidates whose `zones` is empty (catch-all)
   **or** intersects `A`. An empty `A` keeps every candidate.
3. If `F` is not zone-routed, `zones` is ignored entirely.

Routing composes **with** the PromQL matchers, never instead of them: an `az`
value that selects a backend is still rendered as a label matcher on every query
that accepts it. Routing narrows *which store is asked*; the matcher narrows
*what that store returns*. `env`, `cluster` and `namespace` play no part in
backend selection. `harvest` is the one family routed by zone without the
matcher: the store is its zone filter.

**A storage seed routes like every other storage build.** A
`/v1/storage-graph` request reads claims FROM the rooted filer's rows, or from
the workload root's pods, but every one of its queries is routed by the
request's `az`, and every one but the Harvest reads carries the request's matchers. No query reaches a store of
another zone; a filer shared across zones is drawn with the requested zone's
claims only.

A requested zone that no backend declares yields an **empty result, not an
error** — an empty filtered result is a legitimate empty graph. A `WARN` names
the family and the unmatched zone values, so a typo is distinguishable from an
estate that genuinely holds nothing.

## Fan-out and merge

A query issued to several backends is merged by concatenating each backend's
series in **ascending `name` order** and dropping any series whose label set was
already contributed. The surviving copy is the lexically-smallest backend's.

De-duplication is a correctness requirement, not tidiness: several readers *sum*
across contributing series — the service-graph request and failure totals most
visibly — so a series held by two backends would multiply an edge's `rate` and
`error_rate` by the number of backends holding it. A catch-all backend sitting
alongside a per-zone one makes that overlap ordinary.

A duplicate carrying a *different* value is logged at `DEBUG` and counted; the
first contributor still wins, so the response stays deterministic. The
exceptions are the two reads whose value is a last-sample timestamp, `ALERTS`
and `kube_pod_container_info`: there the copy with the GREATER value wins (HA
vmalert writing to two stores must report the later sample, not the first
store's, and a stale copy of a container's current image must not lose to the
image it replaced). The maximum is just as order-free.

A **range** query (the node pod usage lookup's series path, see
[Range query](#range-query)) merges the same way: streams are concatenated in
ascending backend order and a stream whose label set, `__name__` ignored, was
already contributed is dropped, so the first backend's stream wins. A duplicate
whose points differ is counted and logged at `DEBUG`.

The `kubelet` queries of the [node detail](#node-detail-query) are **not merged**:
the first backend in name order that counted a step, or for the node's own
pressure returned any row, supplies the whole answer.
Their rows are sums beside the number of steps or the weight they are divided by.
Two stores that cover different parts of the window would each contribute rows,
and a sum of one over the count of the other can read as 50 cores on a 16-core
node. Such a query still asks every selected backend and fails when one fails.
One of them, `node_detail_missing_steps`, returns no figure: it is used only when
every selected backend gives the same answer.

## Failure handling

**A backend error fails the query it was issued for**, and the error names the
backend. A partial fan-out result is indistinguishable from a smaller estate:
missing pods lose their edges, the connectivity prune then removes their nodes,
claims and aggregates, and the response is a plausible, smaller, **wrong** graph.

Legs the builder already treats as optional (the Harvest and kubelet families,
`kube_pod_container_info`, and the ReplicaSet and Job families of the selected
Application source on `/v1/graph`) keep degrading exactly as
they do for any upstream error: that leg is dropped, the build continues. The
[node detail](#node-detail-query) and the node pod usage
[pressure opt-in](#node-pod-usage) have their own lists of what may fail.

`/readyz` probes every backend serving `probe` concurrently within the one `--api-timeout`
budget and returns 503 unless all of them answer. Its body names the backends
that did not — names only, never a URL, host, or IP.

## Credentials

The routing file is a ConfigMap and **must never hold a secret**. A backend
names the environment variables holding its pair; a file carrying a literal
`username` or `password` field is rejected.

- Both `usernameEnv` and `passwordEnv` must be set together, or both omitted.
- A named variable that is unset or empty is a **load failure**, not a quiet
  fallback: a typo'd variable name would otherwise become 401s from one store,
  which — since a backend failure fails the whole query — points at the wrong
  thing.
- A backend naming neither variable falls back to the global
  `KSG_PROM_USERNAME` / `KSG_PROM_PASSWORD` pair.
- Credentials are attached only to requests addressed to that backend's own
  scheme AND host, so neither a cross-host redirect nor a same-host
  `https`→`http` downgrade carries an `Authorization` header.

Rotating a credential **value** requires a restart; only the variable **names**
are reloadable.

## Hot reload

The file is re-read on `--backends-reload-interval`. When its content changed it
is parsed, validated, and the live table is replaced **atomically**. A build in
flight keeps the table it started with, so a reload never changes which backends
a single request reaches part-way through.

"Changed" is measured against the exact bytes the live table was parsed from,
so an edit landing between startup and the first tick is applied. An embedder
passes those bytes as `backendsfile.ReloaderOptions.Content` (from
`backendsfile.ReadWithContent`); without them the first tick re-parses and
swaps once.

A file that fails to read, parse, or validate is rejected **wholesale**: the
previous table keeps serving, an `ERROR` names the reason, and
`kube_state_graph_backend_config_reload_total{result="error"}` increments on
every tick until the file is fixed. Applying the valid subset of a broken file
would silently route a family to fewer stores — a partial graph with no error.

Polling rather than `fsnotify`: a Kubernetes ConfigMap update replaces the
`..data` symlink rather than writing the file, so a watch has to be on the
directory with a subtle event shape — and one interval of latency is irrelevant
for a topology change.

Clients are keyed by `(url, username, password)` and reused across a reload, so
a table edit that only added a zone does not churn every connection pool. A
backend the new table no longer declares has its idle connections released.

## Observability

| Metric | Type | Meaning |
|---|---|---|
| `kube_state_graph_upstream_backends` | gauge | Backends in the live routing table |
| `kube_state_graph_backend_config_reload_total{result}` | counter | Reload attempts by `ok` / `error` / `unchanged` |
| `kube_state_graph_backend_query_failures_total{backend}` | counter | Upstream query failures per backend. A leg cancelled only because a sibling backend failed is not counted; a deadline on the request itself counts every backend it cut off |
| `kube_state_graph_upstream_query_result_series{query}` | histogram | Series returned per successful upstream query (buckets 1024 … 1048576); for a family read as an aggregation, fewer than the store selects. A routed query contributes one observation per backend it reaches; it carries no `backend` label |

`kube_state_graph_upstream_query_duration_seconds` and
`kube_state_graph_upstream_query_failures_total` keep their existing
`query`-only label sets — adding a `backend` label to an established
self-metric would break every dashboard and recording rule built on it.

Every upstream query span (`prometheus.query`) carries
`kube_state_graph.backend`; in a single-upstream deployment its value is
`default`.

## Concurrency limit and query cache

Every backend **store** — a distinct `(url, credentials)` pair, so two table
entries naming the same VictoriaMetrics share one — is fronted by a guard
applied in this order:

1. **Query-result cache.** A successful result is kept under
   `(store, SHA-256 of the rendered query, evaluation instant)`; an identical
   query at the same instant is answered in process. The key holds the 32-byte
   digest, never the query. Bounded by a budget in series units
   (`--query-cache-max-series`, default 100000, least-recently-used eviction):
   an entry costs its series count (at least 1) plus one unit per KiB of
   rendered query. Entries expire after `--query-cache-ttl` (default 60s); an
   insertion first releases expired entries from the least-recently-used end.
   Errors are never cached; an empty result is.
   Concurrent misses on one key issue ONE upstream query and every caller
   receives its result. That shared query is not bound to any one caller: it
   runs until it completes, until every caller waiting on it has left, or until
   the latest of their deadlines — so a client that disconnects never fails
   another request sharing its query.
2. **Concurrency slot.** At most `--upstream-max-concurrency` (default 32)
   queries are in flight to the store at once, across every request the
   process serves. A query finding the store saturated WAITS (first come,
   first served) until its build deadline; a deadline that expires while
   waiting is the ordinary `504 timeout`. A cache hit or a coalesced wait holds
   no slot, and one saturated store never delays a query to another.
3. **Retry of a rejected query.** A query the store answers with
   `429 Too Many Requests` is sent again, at most `--upstream-max-retries`
   times (default 2), after a random pause of 0.5–1 s, then 1–2 s. See
   [Retries of rejected queries](#retries-of-rejected-queries).

**Range queries take only the slot and the retries.** A range query (the node pod usage lookup)
is never cached and never coalesced: it waits for a slot on each store it is
sent to, exactly like a cache miss, and holds it until the store answers. It is
retried like an instant query. It
records the same per-query self-metrics as an instant query.

Every query issued under a deadline also sends the upstream API's `timeout`
parameter — the time left less 500 ms, in whole seconds, omitted below one
second — so the store stops evaluating, and the slot frees, before the build
gives up rather than at the store's own `-search.maxQueryDuration`.

Every upstream response body is bounded by `--upstream-max-response-bytes`
(default 512 MiB, `0` disables): a larger answer fails its query like any
upstream error.

The guard survives a routing-table reload for every store the reload keeps.
Readiness and the outside-retention probe bypass all three steps: they must
observe the live upstream and must never queue behind builds. The probe query
is `count(up)` — one series per store, empty exactly when `up` is. Concurrent
`/readyz` probes share one probe of each backend, and a completed outcome is
reused for one second (not one cut short by its own deadline); the retention
probe is always live.

With `--end-align` (default 30s) a request's `end` is floored to the grid and
`start` shifted by the same amount, so requests issued within one step render
identical queries at one instant and share cache entries.

**Sizing.** The limit is per replica. Keep
`--upstream-max-concurrency × replicas` at or below each vmselect's
`-search.maxConcurrentRequests`; above it VictoriaMetrics queues the excess
itself and answers `429` once a query has waited `-search.maxQueueDuration`
(default 10 s; releases before 2024 answered `503`). Budget roughly
1–2 KB of memory per cached series.

**A budget smaller than one build caches next to nothing.** The entries of one
build then evict each other before an identical request can read them, so the
second build issues almost every query again. That shows as evictions rising
with every build, not as oversized results, which count only a single result
above the budget. Size the budget to at least the series one build loads
(`kube_state_graph_upstream_query_result_series`), times the distinct requests
that should stay warm within one lifetime.

### Retries of rejected queries

VictoriaMetrics answers `429` when a query found no free
`-search.maxConcurrentRequests` slot, normally after it has queued for up to
`-search.maxQueueDuration`. It has not started the query, so sending it again
repeats no work. vmauth answers `429` for its own limits, some releases at once.

- **Only a `429` is retried.** After a `5xx`, a timeout or a broken connection
  the store may already have evaluated the query.
- **A retry needs time.** It is sent only while the caller's deadline leaves
  more time than the rejected attempt took plus the pause. With the default
  `--build-timeout` of 15 s, a query rejected after 10 s is therefore not
  retried, and the request fails or degrades at once as it would without
  retries. A query rejected at once is. For a store that queues for 10 s, allow
  at least 25 s for one retry and 35 s for two.
- **A read the request can do without gets less.** Its retries take at most a
  third of the time left when it was first rejected. If they do not succeed by
  then, the request goes on without that data. For a store that queues for 10 s
  this means one retry under a 60 s deadline. That time is still taken from the
  request: a filtered graph reads the service graph only after the topology, so
  it can time out when that read needs more than about two thirds of the
  deadline.
- **Callers that share one query decide separately.** One whose own deadline is
  too close gets the rejection at once; the others share the next attempt.
- **The concurrency slot is free during the pause**, and the retry waits for a
  slot like any other query.
- The store's `Retry-After` is not followed: VictoriaMetrics always sends 10 s.

Retries help while a store is full for a short time. They do not help a store
that receives more queries than it can answer. A steadily rising
`kube_state_graph_upstream_retries_total` means just that: lower
`--upstream-max-concurrency`, give the store more capacity, or send fewer
queries.

Each attempt is one upstream request: it records its own duration observation,
and each rejected one adds one to
`kube_state_graph_upstream_query_failures_total`, also when a later attempt
succeeds.

Setting any of the controls above to `0` disables it, except `--query-cache-ttl`,
which must be positive while the cache is enabled.

| Metric | Type | Meaning |
|---|---|---|
| `kube_state_graph_upstream_inflight{backend}` | gauge | Queries in flight, by the backend name they were routed through |
| `kube_state_graph_upstream_slot_wait_seconds{backend}` | histogram | Time spent waiting for a slot |
| `kube_state_graph_upstream_retries_total{backend}` | counter | Queries sent again after a `429` |
| `kube_state_graph_query_cache_hits_total` / `_misses_total` | counter | Cache lookups |
| `kube_state_graph_query_cache_coalesced_total` | counter | Misses answered by another caller's identical query instead of their own |
| `kube_state_graph_query_cache_evictions_total` | counter | Entries evicted to fit the budget |
| `kube_state_graph_query_cache_oversized_total` | counter | Results not cached because one of them costs more than the whole budget. Such a query reaches the upstream on every build |
| `kube_state_graph_query_cache_series` | gauge | Series resident in the cache (not budget units) |

A reload that removes a backend removes its `upstream_inflight`,
`upstream_slot_wait_seconds` and `upstream_retries_total` series; a query still in flight on it does not
bring them back.

A query that waited carries `kube_state_graph.slot_wait_ms` on its
`prometheus.query` span. A cache hit issues no upstream query and so records no
`kube_state_graph_upstream_query_*` observation.

## Embedding the engine

The graph engine is importable (`pkg/kubegraph`, `pkg/build`, `pkg/promql`), and
routing is configured through the **same code this binary runs** — an external
module cannot import `internal/`, so nothing here asks you to re-derive the
schema, the validation, or the credential rules.

```go
import (
    "github.com/akira-core/kube-state-graph/pkg/kubegraph"
    "github.com/akira-core/kube-state-graph/pkg/promql"
    "github.com/akira-core/kube-state-graph/pkg/promql/backendsfile"
)

// The operator's file — identical schema, identical errors. A nil lookup reads
// the process environment for the credential variables the file names.
table, err := backendsfile.Read("/etc/ksg/backends.yaml", nil)
if err != nil {
    return err // an invalid file at startup is fatal: there is no table to fall back to
}

router, err := promql.NewRouter(table, nil, nil) // nil metrics, default client factory
if err != nil {
    return err
}

engine := kubegraph.NewRouted(router, kubegraph.Options{APITimeout: 30 * time.Second})

// `az` selects the backend per request, exactly as ?az= does over HTTP.
g, err := engine.Build(ctx, window, end, promql.Selector{AZ: []string{"zone-a"}})
```

**The load controls are ON by default for an embedder too**, with the same
values as the server (exported as `promql.DefaultMaxConcurrency`,
`promql.DefaultQueryCacheMaxSeries`, `promql.DefaultQueryCacheTTL`,
`promql.DefaultMaxRetries`,
`kubegraph.DefaultEndAlign`):

- `promql.NewRouter` with no option guards every store. Pass
  `promql.WithMaxConcurrency(n)` / `promql.WithQueryCache(maxSeries, ttl)` /
  `promql.WithMaxRetries(n)` to change them, `0` to disable. For the cache only the budget does that: a
  `ttl` of zero or less means the default lifetime.
- `kubegraph.New` / `NewRouted` align `end` in `BuildResult`, `CacheKey` and
  the three `*FromValues` methods. `kubegraph.New` handed a plain `Querier` (not a
  Router) wraps it in `promql.Guard` with the default limit, cache and retries.
  The `Options` fields `EndAlign`, `MaxConcurrency`, `QueryCacheMaxSeries`,
  `QueryCacheTTL` and `MaxRetries` read **zero as the default, negative as
  disabled**; all but `EndAlign` are ignored for a Router, which carries its own
  guard.
- The engine sets no deadline of its own, so the `ctx` you pass decides whether
  a rejected query has time for a retry. Without a deadline every retry is sent.
  A `Querier` of your own is retried when its error wraps client_golang's `429`
  (`promql.IsTooManyRequests`).
- `pkg/build.New` is the unguarded low-level constructor; nothing is added
  behind it.

### Storing results outside the engine

The engine caches upstream query results, never finished graphs. An embedder
that keeps finished bodies in its own store (Redis, a disk, its own process)
builds on two calls:

- `Engine.CacheKey(endpoint, values)` names the request and issues no query.
  Requests that mean the same graph share one key: the order of parameters, the
  order of filter and root values, repeated or empty values, a default written
  out, the notation of `start` and `end`, and parameters the endpoint ignores
  make no difference. Two windows **of the same length** whose `end`s fall
  within one alignment step share a key too. A fixed `start` with a moving `end`
  gives a new key each time, so ask for "the last hour", not "since 09:00", or
  round `end` yourself.
- `Engine.BuildResult(ctx, endpoint, values)` returns the body the HTTP route
  serves for those parameters, the aligned window it describes, and
  `DegradedInputs`: the inputs whose read failed, so the body may lack them. It
  is nil for a complete build. The HTTP response does not carry it.

```go
func serve(ctx context.Context, params url.Values) ([]byte, error) {
    key, err := engine.CacheKey(kubegraph.EndpointGraph, params)
    if err != nil {
        return nil, err // *kubegraph.ParseError: invalid parameters
    }
    key = "prod-estate/" + key // your namespace, see below
    if body, ok := store.Get(ctx, key); ok {
        return body, nil
    }
    res, err := engine.BuildResult(ctx, kubegraph.EndpointGraph, params)
    if err != nil {
        return nil, err // never stored
    }
    body, err := json.Marshal(res.Body)
    if err != nil {
        return nil, err
    }
    ttl := time.Minute
    if len(res.DegradedInputs) > 0 {
        ttl = 5 * time.Second
    }
    store.Set(ctx, key, body, ttl)
    return body, nil
}
```

`ExampleEngine_BuildResult` in `pkg/kubegraph` is the same code, compiled and
run by the tests.

- **Put a namespace in front of the key.** The key describes the request and
  nothing else. Engines that differ in upstream, credentials, routing table,
  route store, `az` / `env` label names or tenant produce the same key for the
  same request, so a store they share without a namespace serves one of them
  the other's graph. The Application source (`kubegraph.Options.ApplicationSource`)
  is one of those settings: change your namespace when you change it, or bodies
  built under the other source are still served.
- **Store a degraded body for a few seconds, not for the full lifetime.** The
  same request can give a fuller body as soon as the upstream recovers. Not
  storing it at all is worse than it looks: if one optional input fails on every
  build, every request rebuilds.
- **Never store an error.** A build whose context ended is an error too, never a
  smaller graph. Some requests have a key although their build refuses them (a
  root set above the per-request cap, `invalid_scope`).
- **Upgrades are safe.** The key starts with `kubegraph.BodyVersion`, which is
  raised in every release that can change a body for the same request and data,
  so bodies stored before the upgrade are not read after it. To start with an
  empty cache on every upgrade anyway, put the module version in your namespace.

`DegradedInputs` reports failed reads only. It cannot tell you that:

- a VictoriaMetrics cluster answered from part of its storage nodes. The answer
  says so (`isPartial`), but the Prometheus client library does not pass it on.
  Run vmselect with `-search.denyPartialResponse` to turn that into an error;
- an upstream answered with warnings, which are only logged;
- samples near the current time were still arriving. The same window can give
  another graph a minute later, so keep the lifetime short for windows that end
  near now.

### Label query

`Router.QueryLabels` is the routed path for a metric the graph build does not
itself issue. The **family is required and caller-declared** — an arbitrary
metric has no `queryFamily` entry, so the caller names the store map. `az` is
optional and single-valued; every other label is an exact-match (`=`) filter.
The evaluation instant is required (the package holds no clock). A lookback
window, when set, wraps the selector in `last_over_time`.

The example below is the request `TestQueryLabels_DocumentedExample` issues:

```go
sets, err := router.QueryLabels(ctx, promql.LabelQuery{
    Metric: "kube_pod_info",
    Family: promql.FamilyKSM,
    AZ:     "zone-a",
    Filters: map[string]string{
        "namespace": "shop",
        "pod":       "checkout",
    },
    At:     end,
    Window: 5 * time.Minute,
})
```

| Family | `az` set |
|---|---|
| `ksm`, `kubelet`, `alerts` | routed to the zone's backends **and** rendered as a matcher (the configured `az` label key) |
| `harvest` | routed to the zone's backends, **without a matcher** |
| `servicegraph`, `probe` | **request error** naming the family; pass the `az` label as a filter with the field left empty |

Other rules:

- Filters are `=` only. A value is matched literally; it is never compiled as a regular expression.
- A filter whose key equals the configured `az` label key is rejected **when `AZ` is also set** (two matchers on one label). With `AZ` empty the filter is the escape hatch for a family that does not route by zone.
- The result is one `map[string]string` per matched series — label sets only, no sample values — sorted as a pure function of those maps. The reserved `__name__` label is stripped, and the result is de-duplicated by the STRIPPED label set (the vector merge keys on `__name__` too, and whether an upstream preserves it through a rolling function varies by engine).
- Every caller-supplied string that reaches the query is validated first: the metric name against the Prometheus metric-name grammar, every filter key and the configured `az` label key against the label-name grammar, and the `az` value and every filter value for control characters, invalid UTF-8 and a length cap (`promql.MaxLabelQueryValueLen`). A rejected request issues no upstream call.
- The result is bounded (`LabelQuery.Limit`, default `promql.DefaultLabelQueryLimit`). Exceeding it is an error naming the bound and the observed count, never a truncation; it wraps `promql.ErrLabelQueryLimit`.
- A family **no backend serves** is an error naming the family (unlike the server's optional `alerts` leg, which is Debug-empty). A requested zone no backend covers stays empty-plus-Warn. A backend error fails the call naming that backend.

#### Pod ArgoCD Application

`build.ResolvePodApplication` is built on this path. It resolves one pod's
Application with the graph build's rules (controller owner, ReplicaSet →
Deployment, the controller's Application in the selected source, Job → CronJob)
in at most four `ksm` queries:

```go
app, err := build.ResolvePodApplication(ctx, router, build.PodApplicationRequest{
    Cluster:   "c1",
    Namespace: "shop",
    Pod:       "checkout-7d9-abc",
    At:        end,
    Window:    5 * time.Minute,
})
```

`ApplicationSource` on each of these requests (`PodApplicationRequest`,
`PodApplicationsRequest`, `NodePodUsageRequest`, `NodeDetailRequest`) takes the
values of the server's `--application-source`; its zero value means `label`,
and an unknown value is rejected before any query. Only the selected source is
read: the `app.kubernetes.io/instance` label, or the tracking-id annotation.

`Cluster` is the raw `cluster` label. `AZ` and `Env` are optional, as on the
graph request. Each one left empty is read off the pod-owner series and pinned
for the remaining queries, so only the first query reaches every `ksm` backend.
A pod found in two zones or environments returns `build.ErrAmbiguousPod`; pass
`AZ` / `Env` to pick one. A pod with no Application returns `""` and no error.
Any upstream error fails the call.

`env`, `cluster` and `namespace` are ordinary filters here, not named dimensions: they never route, and the helper does not apply the graph build's per-query dimension rules to them. A `cluster` filter on `harvest` matches the ONTAP cluster label.

#### Many pods' Applications

`build.ResolvePodApplications` resolves the Applications of many pods of one
cluster identity at once, with the same rules. It does not use `QueryLabels`:
it issues the `/v1/k8s-graph` build's routed `ksm` instant queries in one to
three rounds whatever the pod count, each round a bounded number of queries
(the pod-owner round at most 16).

```go
apps, err := build.ResolvePodApplications(ctx, router, build.PodApplicationsRequest{
    Cluster: "c1",
    AZ:      "zone-a",
    Env:     "prod",
    Pods:    []promql.NamePair{{Namespace: "shop", Name: "checkout-7d9-abc"}, …},
    At:      end,
    Window:  5 * time.Minute,
})
// apps[promql.NamePair{Namespace: "shop", Name: "checkout-7d9-abc"}] == "shop-app"
```

- **Request.** `Cluster` (raw label; `unknown` rejected), `AZ`, `Env`, `At` and a
  positive `Window` are all required; `LabelKeys` names the `az` / `env` labels
  and may not be `cluster`, `namespace` or `pod`. Every value is checked like a
  label-query value. Any rejection wraps
  `build.ErrInvalidPodApplicationsRequest` and issues no query.
- **Bound.** At most 1600 distinct pairs (repeats count once), packed into at
  most 16 `kube_pod_owner` queries under the byte budget and the 100-value
  alternation bound. A set past either bound is rejected; the split that was
  checked is the split issued. An empty `Pods` returns an empty map and issues
  nothing.
- **Rounds.** One to three, each issued in parallel: the pod owners by
  `(namespace, pod)` pair (rows of unrequested cross pairs are dropped before
  anything else is scoped from them), then the controller
  families of the selected source, with a read-ahead of the Deployments /
  CronJobs the ReplicaSet and Job names imply, then only what that guess missed. A pod with no controller
  owner stops after the first round.
- **Routing.** A `promql.QuerierSource` (a `*promql.Router`) is bound once to
  the request zone, so every round reaches that zone's `ksm` backends and one
  routing snapshot. A plain `promql.Querier` is used as given; the `az` / `env`
  / `cluster` matchers keep the answer the same.
- **Result.** A map from `(namespace, pod)` to the Application, holding only the
  pods that resolved one; it is non-nil on success.
- **Errors.** Fail closed: any query error fails the call, wrapped in a
  `*build.QueryError` naming the family, with no partial result. A partial
  answer could otherwise put a CronJob's Application on a Job that carries its
  own. A cancelled or
  expired context returns the context's error, even when
  every read would be answered from the query-result cache.
- **Window.** Each series is read as its last value in `(At - Window, At]`, as
  the graph build reads it, so a pod that left inside the window still
  resolves. When one controller reports several label values or tracking-ids in
  the window, the lexically smallest wins, not the latest; a ReplicaSet with several Deployment
  owners likewise takes the smallest Deployment name.

Four ways to obtain the table, all producing the same validated value:

| Source | Call |
|---|---|
| The operator's mounted file | `backendsfile.Read(path, lookup)` |
| Bytes you already hold (a ConfigMap read through your own client) | `backendsfile.Parse(data, lookup)` |
| A table assembled in code | `promql.NewBackend(…)` + `promql.NewTable(…)` |
| A single upstream endpoint | `promql.SingleBackendTable(url, user, pass)` |

Hot reload is the same loop the binary arms, so the digest short-circuit, the
wholesale rejection and the atomic swap behave identically:

```go
backendsfile.Start(ctx, router, backendsfile.ReloaderOptions{
    Path:    "/etc/ksg/backends.yaml",
    Lookup:  nil, // process environment
    Logger:  nil, // nil = silent
    Metrics: nil, // nil = records nothing
}, 30*time.Second)
```

`Logger` and `Metrics` are optional: leaving them nil means an embedder inherits
neither kube-state-graph's log format nor its `kube_state_graph_*` series. Pass
`backendsfile.NewReloader(...)` instead of `Start` when you want to drive
`Once()` yourself.

Two containment rules hold, and CI enforces the second
(`make check-parser-containment`):

- `pkg/` imports no `internal/*`, so the engine is importable at all.
- `pkg/promql` itself reaches **no YAML parser and no file I/O** — the parser
  lives one package down, in `pkg/promql/backendsfile`. A module that builds its
  table in code imports `pkg/promql` alone and inherits neither.

Credential **values** never come from the file: a backend names the environment
variables holding its pair, and the same rules apply here as to the binary — a
half-declared pair is rejected, and a named-but-unset variable is a load failure
rather than a quiet fallback.

### Range query

`Router.QueryRange` is the routed range path (`/api/v1/query_range`). It accepts
only the eight node usage queries and the four pressure queries
(`node_usage_{cpu,memory,io}_pressure`, `node_usage_cpu_throttling`); any other
query, a node detail query included, an empty node, a lookback that is not a
whole number of seconds (at least 1s) or an invalid range is refused before any
upstream call. A
`promql.RangeQuery` carries the query, its lookback (`Window`), the label keys,
the `Selector` (whose `az` picks the backends), the node and a
`promql.Range{Start, End, Step}`, all passed through unchanged. Backend
selection, fail-closed degradation and the unmatched-zone Warn are the same as
for an instant query of the `kubelet` family; the merge is described under
[Fan-out and merge](#fan-out-and-merge). Each selected backend takes its own
slot, so two backends naming one store take two of its slots.

#### Node pod usage

`build.ResolveNodePodUsage` is built on this path and on the label query. It
reports which pods ran on one node over a range and how their CPU, memory and
network use moved, with the node's own root-cgroup CPU, memory and per-interface
network:

```go
// Start and End must be multiples of Step from the Unix epoch; an unaligned
// instant is rejected, never moved. Time.Truncate counts from year 1, a whole
// number of days before the epoch, so it lands on the grid for any step that
// divides 24h (floor Unix seconds yourself for any other step).
start, end := from.Truncate(time.Minute), to.Truncate(time.Minute)
usage, err := build.ResolveNodePodUsage(ctx, router, build.NodePodUsageRequest{
    Cluster: "c1",     // the raw cluster label; "unknown" is refused
    AZ:      "zone-a", // required, single-valued
    Env:     "prod",   // required, single-valued
    Node:    "worker-1",
    Start:   start,
    End:     end,
    Step:    time.Minute, // whole seconds, at least 1s
})
```

It issues one `kube_pod_info` label query over `(start - lookback, end]` and the
eight range queries concurrently; a failure of any of these fails the call. Every argument is
validated before any query (`build.ErrInvalidNodePodUsageRequest`): `start` and
`end` must sit on the step grid, a series spans at most
`build.MaxNodeUsagePoints` (11000) points, `MinLookback` is `0` (default 2m) or
1s to 1h, and `MaxSeries` is `0` (default 1000) or 1 to 10000. A node nothing
names is `build.ErrNodeNotObserved`; pods listed with no CPU or memory series
is `build.ErrNoUsageSeries`. The series and their labelling prerequisites are in
[`upstream-metrics.md`](upstream-metrics.md#cadvisor-and-node_exporter).

Set `ResolvePressure: true` to also read pressure (PSI) series for the node and
each pod, and each pod's CPU throttling. It adds exactly four range queries on
the same grid and needs no `promql.Querier` or label-key rule. The result gains
`NodePodUsage.NodePressure`, `NodePodUsage.PodPressureStatus` and
`PodUsage.Pressure`. An upstream error on one of the four keeps the usage result,
sets the status to `failed` and logs a Warn naming the query; a done context
still fails the request. With the opt-in off the queries, the result and the
failures are those of a request without it. The series and statuses are in
[`upstream-metrics.md`](upstream-metrics.md#pressure-series-opt-in).

Set `ResolveApplications: true` to also fill each pod's `PodUsage.Application`
with its ArgoCD Application, resolved as
[`build.ResolvePodApplications`](#many-pods-applications) resolves it:

- **Querier.** The querier must also be a `promql.Querier`, as a
  `*promql.Router` is; otherwise the request is rejected
  (`build.ErrInvalidNodePodUsageRequest`) before any query. A `Router` is bound
  once to the request zone, so the Application queries reach only that zone's
  `ksm` backends.
- **Label keys.** With the opt-in on, neither the `az` nor the `env` key may be
  `namespace` or `pod` (beside the existing `cluster` and `node`).
- **Timing.** The one to three rounds of `ksm` instant queries start as soon as
  the discovery query returns, beside the eight range queries, so they add
  latency only when they outlast the slowest range query.
- **Window.** The Applications are read at `end` over the discovery window,
  `(start - lookback, end]`, so a pod that left during the range still
  resolves. Discovered pods are never capped: past 1600 pods the reads are
  split into more queries, never refused.
- **Degrade.** An upstream error on any of those queries leaves every
  Application empty, sets `NodePodUsage.ApplicationsDegraded`, and logs one
  Warn naming the query; the usage is still returned. Nothing partial is kept.
  A done context fails the request with its error, any other error (a recovered
  panic) fails it too, and a failed range query still fails the request and
  cancels the Application queries. The usage outcomes win: a query failure, the
  series bound, `ErrNodeNotObserved` and `ErrNoUsageSeries` are reported first.
- **Usage-only pods.** A pod only cAdvisor names (no `kube_pod_info` row in the
  window) gets no Application and no query names it.

With the Application opt-in off no instant query is issued.

### Node detail query

`Router.QueryNodeDetail` is the routed instant path of the node summary. It takes
a `promql.NodeDetailQuery`: the query, the evaluation instant (`At`), the
`Window`, the `Step` and `Lookback`, the label keys, the `Selector` (whose `az`
picks the backends) and one `Node`. It accepts only these twelve queries (the
controller reads behind `application` are ordinary instant queries):

| Query | Family | Failure in `ResolveNodeDetail` | Result, told apart by a `signal` label |
|---|---|---|---|
| `node_detail_missing_steps` | `kubelet` | costs time, no figure | the steps without a cAdvisor CPU sample (`step` label), and a row without that label whose value is the instant the store evaluated at |
| `node_detail_pod_cpu` | `kubelet` | fails the lookup | a sum per pod, and the number of counted steps |
| `node_detail_pod_memory` | `kubelet` | fails the lookup | a sum per pod, and the number of counted steps |
| `node_detail_node_usage` | `kubelet` | fails the lookup | node CPU and memory sums, and the number of counted steps |
| `node_detail_node_pressure` | `kubelet` | degrades | five node means, three peaks |
| `node_detail_pod_pressure` | `kubelet` | degrades | six sums per pod, the number of counted steps, the highest raw CPU waiting counter |
| `node_detail_container_pressure` | `kubelet` | degrades | six sums per container, the number of counted steps, the highest raw CPU waiting counter |
| `node_detail_container_under_pressure` | `kubelet` | degrades | six weighted sums per container, a weight per resource |
| `node_detail_cpu_under_pressure` | `kubelet` | degrades | weighted pod usage, waiting and stalled; weighted CFS periods, all and throttled, per cgroup with a limit; node usage; weight |
| `node_detail_memory_under_pressure` | `kubelet` | degrades | weighted pod usage, waiting and stalled; node usage; weight |
| `node_detail_io_under_pressure` | `kubelet` | degrades | weighted pod waiting and stalled; weight |
| `node_detail_capacity` | `ksm` | degrades | one series per resource (`resource` label) |

Any other query, an empty node, a zero `At`, a window, step or lookback that is
not a whole number of seconds (at least 1s), or a window shorter than the step is
refused before any upstream call. Each query renders its matchers as `az`, `env`,
`cluster` and `node`, and never a namespace. It is an instant query, so the
result cache, coalescing, the per-store slot and the fail-closed fan-out apply.
Only the capacity query is merged like any other; each `kubelet` one takes
[one store's answer whole](#fan-out-and-merge). The returned vector may be shared with the cache: do not modify
it. An `az` no backend declares returns no rows and logs a Warn, which the route
answers with 404 `node_not_observed`.

**The missing steps are read first.** A step counts only when cAdvisor covered it.
Finding that out reads every CPU series of the node twice, so it is done once: the
other nine `kubelet` queries that need it start when `node_detail_missing_steps`
returns, and leave the missing steps out by time. In Go, pass
`promql.CountedStepsFrom(rows, q)` as `NodeDetailQuery.Steps`. The zero value is
always right and slower: each query then finds the steps itself. This happens
when that read fails or takes more than a third of the time left, when the window has more than 64 separate gaps, and when
the `kubelet` stores of the zone differ in the steps they cover. A second
`kubelet` store that holds nothing for the node is such a difference.

**node_exporter and cAdvisor share a store.** `node_pressure_*` series are looked
up in the stores serving `kubelet`, so an existing routing file needs no edit.
The figures under pressure multiply the two sources inside one query, evaluated
by one store: a zone that splits them over two `kubelet` stores loses every such
figure, with a Warn, while the other figures are still answered. Stores that share
a zone should hold the same `kubelet` series for a node: the store that answers
one query is chosen for that query alone, by name. Each figure is then right for
the store it came from, but two figures may describe different parts of the
window, and a figure under pressure whose series only another store holds is
unknown.

`build.ResolveNodeDetail(ctx, router, build.NodeDetailRequest{Cluster, AZ, Env,
Node, Start, End, LabelKeys, ApplicationSource})` is built on this query, the
label query and instant queries: one pod discovery and these twelve,
nine of them after the missing steps, then up to two rounds of controller reads for the pods'
[Applications](upstream-metrics.md#pod-applications). It takes `End` as given.
`kubegraph.Engine.NodeDetailFromValues` takes the `/v1/node-detail` query
parameters, aligns the window and returns the route's body; an engine whose
querier is not a `*promql.Router` (or another `build.NodeDetailQuerier`) returns
`kubegraph.ErrNodeDetailNeedsRouter`. What the figures mean is in the
[reading guide](upstream-metrics.md#reading-a-node-detail).

## Rollout

1. Ship with no routing file. Verify `kube_state_graph_upstream_backends` is 1.
2. Mount a **single**-entry file mirroring `--prom-url` (the five required
   families plus optional `alerts`, no zones). This exercises the file path,
   validation and reload loop with no change in routing outcome.
3. Split `harvest` onto its own backend. Verify the storage chain still draws:
   `pvc-to-netapp-aggr` edges present, aggregate I/O populated.
4. Add per-zone backends and their credential variables. Verify a `?az=`-scoped
   request and an unfiltered request agree on the scoped zone's node set.

Rollback at any step is reverting the ConfigMap and waiting one interval, which
needs no redeploy, or removing `--backends-file`, which needs a restart.
