package promql

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/prometheus/common/model"
	"golang.org/x/sync/semaphore"
)

// LimiterMetrics is the OPTIONAL upgrade interface a Metrics implementation may
// satisfy to observe the per-store concurrency limit. backend is the
// routing-table name the query was issued through.
type LimiterMetrics interface {
	// AddInflight moves the in-flight gauge for backend by delta (+1 / -1).
	AddInflight(backend string, delta int)
	// ObserveSlotWait records how long a query waited for a slot, in seconds.
	ObserveSlotWait(backend string, seconds float64)
}

func limiterMetricsOf(m Metrics) LimiterMetrics {
	if lm, ok := m.(LimiterMetrics); ok && lm != nil {
		return lm
	}
	return noopLimiterMetrics{}
}

type noopLimiterMetrics struct{}

func (noopLimiterMetrics) AddInflight(string, int)         {}
func (noopLimiterMetrics) ObserveSlotWait(string, float64) {}

// RouterOption configures the concurrency limit, the query-result cache and the
// retries a Router (or Guard) applies to each backend store. With no option the
// defaults apply: DefaultMaxConcurrency, a DefaultQueryCacheMaxSeries /
// DefaultQueryCacheTTL cache and DefaultMaxRetries.
type RouterOption func(*guardConfig)

type guardConfig struct {
	maxConcurrency int
	cacheMaxSeries int
	cacheTTL       time.Duration
	maxRetries     int
	metrics        Metrics
	now            func() time.Time
}

func newGuardConfig(opts []RouterOption) guardConfig {
	cfg := guardConfig{
		maxConcurrency: DefaultMaxConcurrency,
		cacheMaxSeries: DefaultQueryCacheMaxSeries,
		cacheTTL:       DefaultQueryCacheTTL,
		maxRetries:     DefaultMaxRetries,
	}
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	return cfg
}

// WithMaxConcurrency bounds the upstream queries in flight to one backend
// store. n <= 0 disables the bound.
func WithMaxConcurrency(n int) RouterOption {
	return func(c *guardConfig) { c.maxConcurrency = max(0, n) }
}

// WithQueryCache sizes the query-result cache by total resident series and
// per-entry TTL. maxSeries <= 0 disables the cache; ttl <= 0 with a positive
// budget uses DefaultQueryCacheTTL.
func WithQueryCache(maxSeries int, ttl time.Duration) RouterOption {
	return func(c *guardConfig) {
		c.cacheMaxSeries = max(0, maxSeries)
		c.cacheTTL = ttl
		if c.cacheTTL <= 0 {
			c.cacheTTL = DefaultQueryCacheTTL
		}
	}
}

// WithGuardMetrics supplies the recorder Guard reports limiter, cache and retry
// observations to. A Router ignores it — it reports to the Metrics passed to
// NewRouter.
func WithGuardMetrics(m Metrics) RouterOption {
	return func(c *guardConfig) { c.metrics = m }
}

// withClock replaces the cache's time source (tests).
func withClock(now func() time.Time) RouterOption {
	return func(c *guardConfig) { c.now = now }
}

// guard fronts ONE backend store: query-result cache, then miss coalescing,
// then the store's concurrency slot, then the real client. A caller whose
// query the store rejects with a 429 goes through all of it again (see
// withRetries). It is shared by every routing-table backend naming the same
// store and survives a reload that keeps the store, so the bound is per store
// and process-wide.
//
// Probe-family queries bypass all of it: readiness and retention must observe
// the live upstream, and must never queue behind builds.
type guard struct {
	inner   Querier
	store   uint64
	sem     *semaphore.Weighted // nil ⇒ no bound
	cache   *queryCache         // shared across stores; nil ⇒ disabled
	limiter LimiterMetrics
	cm      CacheMetrics
	retries RetryMetrics

	maxRetries int // per query; 0 ⇒ a rejected query fails

	// mu guards flights and every mutable field of each flight in it.
	mu      sync.Mutex
	flights map[cacheKey]*flight // in-flight coalesced misses (see flight)
}

var _ Querier = (*guard)(nil)

func newGuard(inner Querier, store uint64, cfg guardConfig, cache *queryCache, m Metrics) *guard {
	g := &guard{
		inner:   inner,
		store:   store,
		cache:   cache,
		limiter: limiterMetricsOf(m),
		cm:      cacheMetricsOf(m),
		retries: retryMetricsOf(m),

		maxRetries: cfg.maxRetries,
	}
	if _, guarded := inner.(*guard); guarded {
		g.maxRetries = 0 // the inner guard has already retried
	}
	if cfg.maxConcurrency > 0 {
		g.sem = semaphore.NewWeighted(int64(cfg.maxConcurrency))
	}
	return g
}

// Guard wraps a single plain Querier in the same concurrency limit,
// query-result cache and retries a Router applies to each of its stores, with
// the same defaults. Use it when handing build.New one client rather than a
// Router; kubegraph.New does it itself.
func Guard(q Querier, opts ...RouterOption) Querier {
	cfg := newGuardConfig(opts)
	cache := newQueryCache(cfg.cacheMaxSeries, cfg.cacheTTL, cacheMetricsOf(cfg.metrics), cfg.now)
	return newGuard(q, 1, cfg, cache, cfg.metrics)
}

// Instant satisfies Querier for a guard used outside a Router.
func (g *guard) Instant(ctx context.Context, name, query string, ts time.Time) (model.Vector, error) {
	return g.instant(ctx, "", name, query, ts)
}

// CloseIdleConnections forwards to the wrapped client so a Router reload still
// releases a retired store's pool.
func (g *guard) CloseIdleConnections() { closeIdle(g.inner) }

// instantVia issues through q, passing the backend name when q is a guard.
func instantVia(ctx context.Context, q Querier, backend, name, query string, ts time.Time) (model.Vector, error) {
	if g, ok := q.(*guard); ok {
		return g.instant(ctx, backend, name, query, ts)
	}
	return q.Instant(ctx, name, query, ts)
}

func isProbe(name string) bool {
	fam, ok := FamilyOf(Query(name))
	return ok && fam == FamilyProbe
}

func (g *guard) instant(ctx context.Context, backend, name, query string, ts time.Time) (model.Vector, error) {
	if isProbe(name) {
		return g.inner.Instant(ctx, name, query, ts)
	}
	return withRetries(ctx, g, opInstant, name, func(ctx, wait context.Context, retry int) (model.Vector, error) {
		return g.instantOnce(ctx, wait, backend, name, query, ts, retry)
	})
}

// instantOnce answers a query from the cache, a running flight or one attempt
// of its own. The caller stops waiting when wait, which never outlasts ctx,
// ends.
func (g *guard) instantOnce(ctx, wait context.Context, backend, name, query string, ts time.Time, retry int) (model.Vector, error) {
	if g.cache == nil {
		return g.fetch(wait, backend, name, query, ts, retry)
	}

	key := cacheKeyFor(g.store, query, ts)
	if v, ok := g.cache.get(key); ok {
		g.cm.IncCacheHit()
		return v, nil
	}
	g.cm.IncCacheMiss()

	// Concurrent misses on one key share one upstream query (see flight).
	// The fetch runs in its own goroutine so that every caller, the one that
	// started it included, waits on its OWN context and can leave without
	// ending the query for the others.
	f, leader := g.join(ctx, key)
	if leader {
		go g.run(key, f, backend, name, query, ts, retry)
	}
	return g.await(wait, key, f, leader, name)
}

func isContextErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// cloneVector returns a fresh slice header over the same samples; a nil vector
// stays nil so the uncached path's shape is preserved.
func cloneVector(v model.Vector) model.Vector {
	if v == nil {
		return nil
	}
	out := make(model.Vector, len(v))
	copy(out, v)
	return out
}

// fetch acquires the store's slot and issues the real query once.
func (g *guard) fetch(ctx context.Context, backend, name, query string, ts time.Time, retry int) (model.Vector, error) {
	return attempt(ctx, g, backend, opInstant, name, retry, func(ctx context.Context) (model.Vector, error) {
		return g.inner.Instant(ctx, name, query, ts)
	})
}

// acquire takes the store's concurrency slot (when bounded), records the wait
// and the in-flight gauge, and returns the context to issue under plus the
// release to defer. Instant misses and range queries share it, so both obey
// one limit, one wait order and one set of slot metrics. op prefixes the
// error, so a range query's slot wait reads as one.
func (g *guard) acquire(ctx context.Context, backend, op, name string) (context.Context, func(), error) {
	release := func() {}
	if g.sem != nil {
		start := time.Now()
		if err := g.sem.Acquire(ctx, 1); err != nil {
			return ctx, nil, fmt.Errorf("%s %s: waiting for upstream slot: %w", op, name, err)
		}
		release = func() { g.sem.Release(1) }
		wait := time.Since(start)
		g.limiter.ObserveSlotWait(backend, wait.Seconds())
		ctx = withSlotWait(ctx, wait)
	}
	g.limiter.AddInflight(backend, 1)
	return ctx, func() {
		g.limiter.AddInflight(backend, -1)
		release()
	}, nil
}

// queryRange issues a range query, each attempt under the store's slot, and
// retries it like an instant query. It never reads or fills the result cache
// and never coalesces: the cache key holds one
// evaluation instant and its cost counts series, not points, so a range
// result could be neither keyed nor charged correctly.
func (g *guard) queryRange(ctx context.Context, backend, name, query string, r Range) (model.Matrix, error) {
	rq, ok := g.inner.(RangeQuerier)
	if !ok {
		return nil, fmt.Errorf("%s %s: %w", opRange, name, ErrRangeUnsupported)
	}
	return withRetries(ctx, g, opRange, name, func(_, wait context.Context, retry int) (model.Matrix, error) {
		return attempt(wait, g, backend, opRange, name, retry, func(ctx context.Context) (model.Matrix, error) {
			return rq.QueryRange(ctx, name, query, r)
		})
	})
}

type slotWaitKey struct{}

func withSlotWait(ctx context.Context, d time.Duration) context.Context {
	if d <= 0 {
		return ctx
	}
	return context.WithValue(ctx, slotWaitKey{}, d)
}

// slotWaitFrom returns the time the current query waited for its store slot.
func slotWaitFrom(ctx context.Context) time.Duration {
	d, _ := ctx.Value(slotWaitKey{}).(time.Duration)
	return d
}
