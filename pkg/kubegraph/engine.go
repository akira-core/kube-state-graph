// Package kubegraph is the convenience facade over the reusable graph engine.
// It folds request parsing, the multi-cluster build, projection, and Cytoscape
// serialisation into a single call so an embedding application can obtain the
// exact /v1/graph response body in-process, with no HTTP hop and no JSON
// round-trip. kube-state-graph's own HTTP handler shares the same parser
// (ParseValues) so the request contract cannot drift between the server and an
// embedded consumer.
package kubegraph

import (
	"context"
	"net/url"
	"time"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/clock"
	"github.com/akira-core/kube-state-graph/pkg/cytoscape"
	"github.com/akira-core/kube-state-graph/pkg/graph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// Options configures an Engine. Clock and Metrics are optional: a nil Clock
// falls back to the system clock, and a nil Metrics disables build self-metrics
// (an embedder that does not want kube-state-graph's Prometheus series leaves it
// nil). APITimeout mirrors the build-layer setting.
type Options struct {
	// APITimeout bounds the cheap up{} retention probe inside the build.
	APITimeout time.Duration
	// Clock is the time source for "now"; nil means the system clock.
	Clock clock.Clock
	// Metrics records last-build observational gauges; nil means no-op.
	Metrics build.Metrics
	// RouteResolver mirrors build.Options.RouteResolver: an optional Istio
	// route-resolution engine for global-FQDN server="unknown" peers. Nil
	// (the default) disables the feature. An embedder that wants it imports
	// pkg/route itself and passes the resolver in — kubegraph deliberately
	// does not import pkg/route (dependency containment).
	RouteResolver build.RouteResolver
	// RouteResolveTimeout mirrors build.Options.RouteResolveTimeout.
	RouteResolveTimeout time.Duration
	// LabelKeys names the upstream labels the request's `az` / `env` filter
	// dimensions are matched against. Zero value ⇒ the defaults (`az`, `env`).
	LabelKeys promql.LabelKeys
	// ApplicationSource mirrors build.Options.ApplicationSource: label or
	// annotation, never both. Zero value ⇒ label. It is engine configuration, so CacheKey does not
	// carry it: change the cache namespace when you change it.
	ApplicationSource build.ApplicationSource

	// The knobs below follow one convention: zero ⇒ the exported default
	// (so an embedder writing no option gets what the server runs with),
	// negative ⇒ disabled, positive ⇒ that value.

	// EndAlign is the grid BuildResult, CacheKey and the *FromValues methods
	// floor a request's end to (see AlignWindow). Default DefaultEndAlign.
	EndAlign time.Duration
	// MaxConcurrency bounds upstream queries in flight when New is handed a
	// plain Querier. Default promql.DefaultMaxConcurrency. Ignored for a
	// *promql.Router, which carries its own limit (set at promql.NewRouter).
	MaxConcurrency int
	// QueryCacheMaxSeries sizes the query-result cache when New is handed a
	// plain Querier. Default promql.DefaultQueryCacheMaxSeries. Ignored for a
	// *promql.Router.
	QueryCacheMaxSeries int
	// QueryCacheTTL is the cache entry lifetime when New is handed a plain
	// Querier. Default promql.DefaultQueryCacheTTL. Negative disables the
	// cache, as a negative QueryCacheMaxSeries does. Ignored for a
	// *promql.Router.
	QueryCacheTTL time.Duration
	// MaxRetries bounds how often one query is sent again after the store
	// answered 429 Too Many Requests, when New is handed a plain Querier. A
	// retry is only sent while ctx leaves more time than the rejected attempt
	// took plus the pause before it, so a ctx without a deadline allows them
	// all; the retries of a read a build can do without take at most a third
	// of the time left. Default
	// promql.DefaultMaxRetries. Ignored for a *promql.Router
	// (promql.WithMaxRetries).
	MaxRetries int
}

// Engine wraps a build.Builder and exposes the build → project → serialise
// pipeline as a single call. Construct one per upstream Querier.
//
// An Engine applies NO default build deadline and no admission bound. The
// server's --build-timeout, --max-inflight-builds and --max-window live in
// its HTTP layer, not here: every Build* method runs for as long as ctx allows,
// waiting on upstream slots and queries until ctx is done. An embedder bounds
// a build by passing a context with a deadline (context.WithTimeout), and its
// own concurrency if it needs one. Options.APITimeout bounds only the cheap
// up{} retention probe inside a build, not the build itself.
type Engine struct {
	builder  *build.Builder
	q        promql.Querier // unguarded: Probe must observe the live upstream
	clk      clock.Clock
	endAlign time.Duration
	// labelKeys and applicationSource are for the lookups that do not go
	// through builder.
	labelKeys         promql.LabelKeys
	applicationSource build.ApplicationSource
}

// New constructs an Engine querying through q. The caller owns q (typically a
// *promql.Client built from a VictoriaMetrics URL, or any Querier).
//
// A plain Querier is wrapped in promql.Guard — a per-store concurrency limit
// and query-result cache, and retries of rejected queries, ON by default (see
// Options). A promql.QuerierSource
// (a *promql.Router) is used as-is: it already guards each of its stores, and
// wrapping it would hide the zone routing the builder type-asserts for.
func New(q promql.Querier, opts Options) *Engine {
	clk := opts.Clock
	if clk == nil {
		clk = clock.System{}
	}
	bq := q
	if _, routed := q.(promql.QuerierSource); !routed {
		// The server's recorder satisfies promql.Metrics as well; an
		// embedder's may not, which leaves the guard's observations no-op.
		m, _ := opts.Metrics.(promql.Metrics)
		cacheSeries := resolveInt(opts.QueryCacheMaxSeries, promql.DefaultQueryCacheMaxSeries)
		if opts.QueryCacheTTL < 0 {
			// WithQueryCache reads a lifetime <= 0 as "the default"; only the
			// budget turns its cache off.
			cacheSeries = 0
		}
		bq = promql.Guard(q,
			promql.WithMaxConcurrency(resolveInt(opts.MaxConcurrency, promql.DefaultMaxConcurrency)),
			promql.WithQueryCache(cacheSeries, opts.QueryCacheTTL),
			promql.WithMaxRetries(resolveInt(opts.MaxRetries, promql.DefaultMaxRetries)),
			promql.WithGuardMetrics(m),
		)
	}
	b := build.New(bq, build.Options{
		APITimeout:          opts.APITimeout,
		RouteResolver:       opts.RouteResolver,
		RouteResolveTimeout: opts.RouteResolveTimeout,
		LabelKeys:           opts.LabelKeys,
		ApplicationSource:   opts.ApplicationSource,
	}, opts.Metrics, clk)
	return &Engine{
		builder: b, q: q, clk: clk,
		endAlign:          resolveDuration(opts.EndAlign, DefaultEndAlign),
		labelKeys:         opts.LabelKeys,
		applicationSource: opts.ApplicationSource,
	}
}

// NewRouted constructs an Engine dispatching through a routing table, so a
// build's `az` values select which upstream installation answers each query
// family.
//
// It is New plus the routing seam made visible in the signature. Passing the
// router to New works identically — *promql.Router satisfies promql.Querier,
// and the builder type-asserts the promql.QuerierSource upgrade — but that is a
// fact an embedder would have to be told in prose; a named constructor states
// it instead.
//
// Build the table with promql.SingleBackendTable for a single upstream, with
// promql.NewTable for one assembled in code, or with backendsfile.Read for the
// file an operator mounts.
func NewRouted(r *promql.Router, opts Options) *Engine {
	return New(r, opts)
}

// Probe reports upstream reachability via a cheap count(up) instant query — the same
// signal the build's retention check uses — suitable for a readiness check.
func (e *Engine) Probe(ctx context.Context) error {
	_, err := e.q.Instant(ctx, string(promql.QUpProbe),
		promql.Render(promql.QUpProbe, 0, promql.LabelKeys{}, promql.Selector{}), e.clk.Now().UTC())
	return err
}

// Build runs the multi-cluster build for [end-window, end] and returns the
// immutable graph. sel carries the request-scoped selector dimensions pushed
// into the upstream queries; a zero Selector is the unfiltered build. The
// caller supplies any build deadline via ctx.
func (e *Engine) Build(ctx context.Context, window time.Duration, end time.Time, sel promql.Selector) (*graph.Graph, error) {
	return e.builder.Build(ctx, window, end, sel)
}

// BuildFromValues parses the /v1/graph query parameters, builds the graph,
// applies the projection, and serialises to the Cytoscape body — the whole
// pipeline in one call. Parsing failures are returned as *ParseError (HTTP 400
// in kube-state-graph's API); build failures propagate the build layer's typed
// errors. The caller supplies any build deadline via ctx. It is BuildResult
// without the facts a cache needs.
func (e *Engine) BuildFromValues(ctx context.Context, v url.Values) (cytoscape.Body, error) {
	r, err := e.BuildResult(ctx, EndpointGraph, v)
	return r.Body, err
}

// BuildStorage runs the storage-flow build for [end-window, end] — topology
// only, no service-graph read. sel carries the request-scoped selector; az
// and env are always set for this endpoint. roots are the request's storage
// roots: the pod names of its pod roots join the build's pod scope, so a pod
// root that mounts no claim is still read and drawn. Pass graph.StorageRoots{}
// for a request with no roots — and pass the SAME roots to
// graph.ProjectStorage, or a claimless pod root cannot be drawn.
func (e *Engine) BuildStorage(ctx context.Context, window time.Duration, end time.Time, sel promql.Selector, roots graph.StorageRoots) (*graph.Graph, error) {
	return e.BuildStorageWith(ctx, window, end, sel, roots, build.StorageOptions{})
}

// BuildStorageWith is BuildStorage with explicit storage options: the QoS
// rollup and the io_delta switch. The zero StorageOptions selects
// last_over_time for the six QoS workload queries and issues no delta read,
// which is what BuildStorage does. An invalid IORollup is
// build.ReasonInvalidScope and issues no query.
func (e *Engine) BuildStorageWith(ctx context.Context, window time.Duration, end time.Time, sel promql.Selector, roots graph.StorageRoots, opts build.StorageOptions) (*graph.Graph, error) {
	return e.builder.BuildStorageWith(ctx, window, end, sel, roots, opts)
}

// BuildStorageFromValues parses the /v1/storage-graph query parameters, builds
// the storage-flow graph, applies the storage projection, and serialises to
// the Cytoscape body. Parsing failures are *ParseError; build failures
// propagate the build layer's typed errors. The parsed io_rollup and io_delta
// are forwarded to BuildStorageWith; an invalid value of either is a
// *ParseError invalid_scope before any query. The HTTP handler uses the same parser, so the request contract
// cannot drift.
func (e *Engine) BuildStorageFromValues(ctx context.Context, v url.Values) (cytoscape.Body, error) {
	r, err := e.BuildResult(ctx, EndpointStorageGraph, v)
	return r.Body, err
}

// BuildK8s runs the Kubernetes-only build for [end-window, end] — topology
// only, no Harvest and no service-graph read. sel carries the request-scoped
// selector (cluster, az and env are always set for this endpoint). roots are
// the request's one pod or node root, which seeds the by-reference read; any
// other kind, or no value, is a build.ReasonInvalidScope error before a query.
// Pass the SAME roots to graph.ProjectK8s, or the body cannot be scoped to them.
func (e *Engine) BuildK8s(ctx context.Context, window time.Duration, end time.Time, sel promql.Selector, roots graph.StorageRoots) (*graph.Graph, error) {
	return e.builder.BuildK8s(ctx, window, end, sel, roots)
}

// BuildK8sFromValues parses the /v1/k8s-graph query parameters, builds the
// Kubernetes-only graph, applies the root-reachability projection, and
// serialises to the Cytoscape body. Parsing failures are *ParseError; build
// failures propagate the build layer's typed errors. The HTTP handler uses the
// same parser, so the request contract cannot drift.
func (e *Engine) BuildK8sFromValues(ctx context.Context, v url.Values) (cytoscape.Body, error) {
	r, err := e.BuildResult(ctx, EndpointK8sGraph, v)
	return r.Body, err
}
