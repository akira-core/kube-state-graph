package promql

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/internal/testlog"
)

// fakeRangeBackend answers range queries with a fixed matrix (or error) and
// records what it was asked. Instant is answered empty so it satisfies Querier.
type fakeRangeBackend struct {
	mu       sync.Mutex
	mat      model.Matrix
	err      error
	block    chan struct{} // when set, each call waits for it or ctx
	calls    int
	instants int
	names    []string
	queries  []string
	ranges   []Range
}

func (f *fakeRangeBackend) Instant(context.Context, string, string, time.Time) (model.Vector, error) {
	f.mu.Lock()
	f.instants++
	f.mu.Unlock()
	return model.Vector{}, nil
}

func (f *fakeRangeBackend) QueryRange(ctx context.Context, name, query string, r Range) (model.Matrix, error) {
	f.mu.Lock()
	f.calls++
	f.names = append(f.names, name)
	f.queries = append(f.queries, query)
	f.ranges = append(f.ranges, r)
	block := f.block
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.mat, nil
}

func (f *fakeRangeBackend) seen() (int, []string, []Range) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, append([]string(nil), f.queries...), append([]Range(nil), f.ranges...)
}

func routerWithQueriers(t *testing.T, tbl *Table, clients map[string]Querier, m Metrics, opts ...RouterOption) *Router {
	t.Helper()
	r, err := NewRouter(tbl, m, func(b Backend) (Querier, error) {
		q, ok := clients[b.Name()]
		require.True(t, ok, "no client registered for backend %q", b.Name())
		return q, nil
	}, opts...)
	require.NoError(t, err)
	return r
}

func stream(labels map[string]string, points ...float64) *model.SampleStream {
	m := model.Metric{}
	for k, v := range labels {
		m[model.LabelName(k)] = model.LabelValue(v)
	}
	s := &model.SampleStream{Metric: m}
	for i, v := range points {
		s.Values = append(s.Values, model.SamplePair{Timestamp: model.Time(int64(i) * 60_000), Value: model.SampleValue(v)})
	}
	return s
}

var testRange = Range{Start: time.Unix(1_700_000_000, 0), End: time.Unix(1_700_003_600, 0), Step: time.Minute}

func cpuRangeQuery(az ...string) RangeQuery {
	return RangeQuery{
		Query:    QContainerCPUUsage,
		Window:   2 * time.Minute,
		Selector: Selector{AZ: az, Env: []string{"prod"}, Cluster: []string{"c1"}},
		Node:     "n1",
		Range:    testRange,
	}
}

// --- mergeMatrices ---------------------------------------------------------

func TestMergeMatrices_FirstWinsWhole(t *testing.T) {
	a := model.Matrix{stream(map[string]string{"pod": "p"}, 1, 2)}
	b := model.Matrix{stream(map[string]string{"pod": "p"}, 1, 2, 3)}
	got, conflicts := mergeMatrices([]model.Matrix{a, b})
	require.Len(t, got, 1)
	assert.Same(t, a[0], got[0], "a's stream is kept whole")
	assert.Len(t, got[0].Values, 2, "b's extra point is not merged in")
	assert.Equal(t, 1, conflicts, "the dropped stream's points differ")
}

func TestMergeMatrices_DistinctConcatenateInBackendOrder(t *testing.T) {
	a := model.Matrix{stream(map[string]string{"pod": "a"}, 1)}
	b := model.Matrix{stream(map[string]string{"pod": "b"}, 1)}
	got, conflicts := mergeMatrices([]model.Matrix{a, b})
	require.Len(t, got, 2)
	assert.Zero(t, conflicts)
	assert.Equal(t, model.LabelValue("a"), got[0].Metric["pod"])
	assert.Equal(t, model.LabelValue("b"), got[1].Metric["pod"])
}

func TestMergeMatrices_IgnoresMetricName(t *testing.T) {
	a := model.Matrix{stream(map[string]string{"pod": "p"}, 1)}
	b := model.Matrix{stream(map[string]string{"pod": "p", "__name__": "container_cpu_usage_seconds_total"}, 1)}
	got, conflicts := mergeMatrices([]model.Matrix{a, b})
	require.Len(t, got, 1)
	assert.Same(t, a[0], got[0])
	assert.Zero(t, conflicts, "identical points are not a disagreement")
	assert.Contains(t, b[0].Metric, model.LabelName("__name__"), "the input metric is not written to")
}

func TestMergeMatrices_HistogramDisagreementCounts(t *testing.T) {
	hist := func(count float64) *model.SampleStream {
		return &model.SampleStream{
			Metric:     model.Metric{"pod": "p"},
			Histograms: []model.SampleHistogramPair{{Timestamp: 0, Histogram: &model.SampleHistogram{Count: model.FloatString(count)}}},
		}
	}
	_, conflicts := mergeMatrices([]model.Matrix{{hist(1)}, {hist(2)}})
	assert.Equal(t, 1, conflicts, "histogram points are compared, not only counted")
	_, conflicts = mergeMatrices([]model.Matrix{{hist(1)}, {hist(1)}})
	assert.Zero(t, conflicts)
}

// A histogram point is compared nil-safely (a body's "buckets":[null] decodes
// to a nil bucket) and with NaN equal to NaN, as float points are.
func TestMergeMatrices_HistogramCompareIsNilSafeAndNaNEqual(t *testing.T) {
	withBuckets := func(b ...*model.HistogramBucket) *model.SampleStream {
		return &model.SampleStream{
			Metric:     model.Metric{"pod": "p"},
			Histograms: []model.SampleHistogramPair{{Timestamp: 0, Histogram: &model.SampleHistogram{Count: 1, Buckets: b}}},
		}
	}
	bucket := &model.HistogramBucket{Boundaries: 0, Lower: 0, Upper: 1, Count: 1}
	var conflicts int
	require.NotPanics(t, func() {
		_, conflicts = mergeMatrices([]model.Matrix{{withBuckets(nil)}, {withBuckets(bucket)}})
	})
	assert.Equal(t, 1, conflicts, "a nil bucket differs from a real one")
	_, conflicts = mergeMatrices([]model.Matrix{{withBuckets(nil)}, {withBuckets(nil)}})
	assert.Zero(t, conflicts)

	nilHist := &model.SampleStream{Metric: model.Metric{"pod": "p"}, Histograms: []model.SampleHistogramPair{{Timestamp: 0}}}
	require.NotPanics(t, func() {
		_, conflicts = mergeMatrices([]model.Matrix{{nilHist}, {withBuckets(bucket)}})
	})
	assert.Equal(t, 1, conflicts)

	nan := func() *model.SampleStream {
		return &model.SampleStream{
			Metric:     model.Metric{"pod": "p"},
			Histograms: []model.SampleHistogramPair{{Timestamp: 0, Histogram: &model.SampleHistogram{Count: 1, Sum: model.FloatString(math.NaN())}}},
		}
	}
	_, conflicts = mergeMatrices([]model.Matrix{{nan()}, {nan()}})
	assert.Zero(t, conflicts, "NaN equals NaN in a histogram too")
}

// Every field of a histogram point takes part in the comparison: a pair that
// differs in one field alone is a disagreement, and NaN in any float field
// equals NaN.
func TestMergeMatrices_HistogramFieldsCompared(t *testing.T) {
	nan := model.FloatString(math.NaN())
	point := func(edit func(*model.SampleHistogramPair, *model.HistogramBucket)) *model.SampleStream {
		b := &model.HistogramBucket{Boundaries: 0, Lower: 0, Upper: 1, Count: 1}
		p := model.SampleHistogramPair{Timestamp: 0, Histogram: &model.SampleHistogram{Count: 1, Sum: 1, Buckets: model.HistogramBuckets{b}}}
		if edit != nil {
			edit(&p, b)
		}
		return &model.SampleStream{Metric: model.Metric{"pod": "p"}, Histograms: []model.SampleHistogramPair{p}}
	}
	differ := map[string]func(*model.SampleHistogramPair, *model.HistogramBucket){
		"timestamp":         func(p *model.SampleHistogramPair, _ *model.HistogramBucket) { p.Timestamp = 1 },
		"count":             func(p *model.SampleHistogramPair, _ *model.HistogramBucket) { p.Histogram.Count = 2 },
		"sum":               func(p *model.SampleHistogramPair, _ *model.HistogramBucket) { p.Histogram.Sum = 2 },
		"bucket boundaries": func(_ *model.SampleHistogramPair, b *model.HistogramBucket) { b.Boundaries = 1 },
		"bucket lower":      func(_ *model.SampleHistogramPair, b *model.HistogramBucket) { b.Lower = 0.5 },
		"bucket upper":      func(_ *model.SampleHistogramPair, b *model.HistogramBucket) { b.Upper = 2 },
		"bucket count":      func(_ *model.SampleHistogramPair, b *model.HistogramBucket) { b.Count = 2 },
	}
	for name, edit := range differ {
		_, conflicts := mergeMatrices([]model.Matrix{{point(nil)}, {point(edit)}})
		assert.Equal(t, 1, conflicts, "a pair differing in %s alone", name)
	}
	nanEverywhere := func(p *model.SampleHistogramPair, b *model.HistogramBucket) {
		p.Histogram.Count, p.Histogram.Sum = nan, nan
		b.Lower, b.Upper, b.Count = nan, nan, nan
	}
	_, conflicts := mergeMatrices([]model.Matrix{{point(nanEverywhere)}, {point(nanEverywhere)}})
	assert.Zero(t, conflicts, "NaN equals NaN in every float field")
}

func TestMergeMatrices_SinglePartAsIs(t *testing.T) {
	a := model.Matrix{stream(map[string]string{"pod": "p"}, 1)}
	got, _ := mergeMatrices([]model.Matrix{nil, a, {}})
	assert.Equal(t, a, got)

	empty, _ := mergeMatrices([]model.Matrix{nil, {}})
	assert.NotNil(t, empty)
	assert.Empty(t, empty)

	withNil := model.Matrix{nil, a[0]}
	got, _ = mergeMatrices([]model.Matrix{withNil})
	assert.Equal(t, model.Matrix{a[0]}, got)
	assert.Nil(t, withNil[0], "the input is not filtered in place")
}

// --- Router.QueryRange -------------------------------------------------------

func TestQueryRange_ZoneSelectionAndPassThrough(t *testing.T) {
	fa := &fakeRangeBackend{mat: model.Matrix{stream(map[string]string{"namespace": "ns", "pod": "p"}, 0.5)}}
	fb := &fakeRangeBackend{}
	r := routerWithQueriers(t, twoZoneTable(t), map[string]Querier{"zone-a": fa, "zone-b": fb}, nil)

	got, err := r.QueryRange(t.Context(), cpuRangeQuery("zone-a"))
	require.NoError(t, err)
	require.Len(t, got, 1)

	calls, queries, ranges := fa.seen()
	require.Equal(t, 1, calls)
	want, ok := RenderNodeUsage(QContainerCPUUsage, 2*time.Minute, LabelKeys{}, cpuRangeQuery("zone-a").Selector, "n1")
	require.True(t, ok)
	assert.Equal(t, want, queries[0])
	assert.Equal(t, testRange, ranges[0], "start, end and step pass through unchanged")
	callsB, _, _ := fb.seen()
	assert.Zero(t, callsB, "the other zone's store is not asked")
}

func TestQueryRange_FailsClosedNamingBackend(t *testing.T) {
	m := &routerMetricsRecorder{}
	fa := &fakeRangeBackend{mat: model.Matrix{stream(map[string]string{"pod": "p"}, 1)}}
	fb := &fakeRangeBackend{err: errors.New("boom")}
	r := routerWithQueriers(t, twoZoneTable(t), map[string]Querier{"zone-a": fa, "zone-b": fb}, m)

	_, err := r.QueryRange(t.Context(), cpuRangeQuery())
	require.Error(t, err)
	assert.Contains(t, err.Error(), `backend "zone-b"`)
	m.mu.Lock()
	defer m.mu.Unlock()
	assert.Equal(t, []string{"zone-b"}, m.backendFails)
}

func TestQueryRange_UnmatchedZoneIsEmptyWithWarn(t *testing.T) {
	buf := testlog.Capture(t)
	fa, fb := &fakeRangeBackend{}, &fakeRangeBackend{}
	r := routerWithQueriers(t, twoZoneTable(t), map[string]Querier{"zone-a": fa, "zone-b": fb}, nil)

	got, err := r.QueryRange(t.Context(), cpuRangeQuery("zone-z"))
	require.NoError(t, err)
	assert.NotNil(t, got)
	assert.Empty(t, got)
	callsA, _, _ := fa.seen()
	callsB, _, _ := fb.seen()
	assert.Zero(t, callsA+callsB)
	out := buf.String()
	assert.Contains(t, out, "level=WARN")
	assert.Contains(t, out, "family=kubelet")
	assert.Contains(t, out, "zone-z")
}

func TestQueryRange_RefusesBeforeAnyUpstreamCall(t *testing.T) {
	fa := &fakeRangeBackend{}
	tbl := singleTable(t, "a", "http://vm-a:8428")
	r := routerWithQueriers(t, tbl, map[string]Querier{"a": fa}, nil)

	for name, mutate := range map[string]func(*RangeQuery){
		"another query": func(q *RangeQuery) { q.Query = QAlerts },
		"empty node":    func(q *RangeQuery) { q.Node = "" },
		"zero window":   func(q *RangeQuery) { q.Window = 0 },
		"zero step":     func(q *RangeQuery) { q.Range.Step = 0 },
		"zero start":    func(q *RangeQuery) { q.Range.Start = time.Time{} },
		"zero end":      func(q *RangeQuery) { q.Range.End = time.Time{} },
		"end not after": func(q *RangeQuery) { q.Range.End = q.Range.Start },
		"sub-second":    func(q *RangeQuery) { q.Range.Step = 500 * time.Millisecond },
		"frac window":   func(q *RangeQuery) { q.Window = 2*time.Minute + 500*time.Millisecond },
	} {
		t.Run(name, func(t *testing.T) {
			q := cpuRangeQuery()
			mutate(&q)
			_, err := r.QueryRange(t.Context(), q)
			require.Error(t, err)
		})
	}
	calls, _, _ := fa.seen()
	assert.Zero(t, calls)
}

// The routed merge: one label set from two backends keeps the
// lexically-smallest backend's stream, distinct streams follow backend order,
// and a duplicate whose points differ is counted in one Debug line.
func TestQueryRange_MergeAcrossBackends(t *testing.T) {
	buf := testlog.CaptureLevel(t, slog.LevelDebug)
	kept := stream(map[string]string{"namespace": "ns", "pod": "p"}, 1, 2)
	fa := &fakeRangeBackend{mat: model.Matrix{kept, stream(map[string]string{"namespace": "ns", "pod": "a"}, 1)}}
	fb := &fakeRangeBackend{mat: model.Matrix{
		stream(map[string]string{"namespace": "ns", "pod": "p", "__name__": "container_cpu_usage_seconds_total"}, 1, 3),
		stream(map[string]string{"namespace": "ns", "pod": "b"}, 1),
	}}
	r := routerWithQueriers(t, twoZoneTable(t), map[string]Querier{"zone-a": fa, "zone-b": fb}, nil)

	got, err := r.QueryRange(t.Context(), cpuRangeQuery())
	require.NoError(t, err)
	require.Len(t, got, 3)
	assert.Same(t, kept, got[0], "zone-a's copy wins whole")
	assert.Equal(t, model.LabelValue("a"), got[1].Metric["pod"])
	assert.Equal(t, model.LabelValue("b"), got[2].Metric["pod"], "distinct streams follow backend order")

	// Every selected backend receives the identical statement and range.
	want, ok := RenderNodeUsage(QContainerCPUUsage, 2*time.Minute, LabelKeys{}, cpuRangeQuery().Selector, "n1")
	require.True(t, ok)
	for name, f := range map[string]*fakeRangeBackend{"zone-a": fa, "zone-b": fb} {
		calls, queries, ranges := f.seen()
		require.Equal(t, 1, calls, name)
		assert.Equal(t, want, queries[0], name)
		assert.Equal(t, testRange, ranges[0], name)
	}
	out := buf.String()
	assert.Contains(t, out, "level=DEBUG")
	assert.Contains(t, out, "disagreed about a series' points")
	assert.Contains(t, out, "conflicts=1")
}

// A range fan-out over several backends marks the caller's span with the
// fan-out width, as an instant fan-out does; a single backend adds nothing.
func TestQueryRange_SpanCarriesBackendFanout(t *testing.T) {
	exp := installTestTracer(t)
	fa, fb := &fakeRangeBackend{}, &fakeRangeBackend{}
	r := routerWithQueriers(t, twoZoneTable(t), map[string]Querier{"zone-a": fa, "zone-b": fb}, nil)

	for name, az := range map[string][]string{"both": nil, "one": {"zone-a"}} {
		ctx, span := tracer.Start(t.Context(), "parent-"+name)
		_, err := r.QueryRange(ctx, cpuRangeQuery(az...))
		require.NoError(t, err)
		span.End()
	}
	fanout := map[string]int64{}
	for _, s := range exp.GetSpans() {
		if n, ok := intSpanAttr(s, "kube_state_graph.backend_fanout"); ok {
			fanout[s.Name] = n
		}
	}
	assert.Equal(t, map[string]int64{"parent-both": 2}, fanout)
}

// Every leg reaches its client under the query's fixed name, never the
// rendered statement (which carries the node and cluster).
func TestQueryRange_ClientSeesTheFixedName(t *testing.T) {
	fa := &fakeRangeBackend{}
	r := routerWithQueriers(t, singleTable(t, "a", "http://vm-a:8428"), map[string]Querier{"a": fa}, nil)
	for _, q := range []Query{QContainerCPUUsage, QNodeRootCPUUsage, QNodeRootNetworkTransmit} {
		req := cpuRangeQuery()
		req.Query = q
		_, err := r.QueryRange(t.Context(), req)
		require.NoError(t, err)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	assert.Equal(t, []string{"container_cpu_usage_seconds_total", "node_root_cpu_usage", "node_root_network_transmit"}, fa.names)
}

// With ksm and kubelet on separate stores, every cAdvisor range query reaches
// the kubelet store only.
func TestQueryRange_FollowsTheKubeletFamily(t *testing.T) {
	tbl, err := NewTable([]Backend{
		be("ksm", "http://vm-ksm:8428", []Family{FamilyKSM, FamilyHarvest, FamilyServiceGraph, FamilyProbe, FamilyAlerts, FamilyAppMeta}),
		be("kubelet", "http://vm-kubelet:8428", []Family{FamilyKubelet}),
	})
	require.NoError(t, err)
	ksm, kubelet := &fakeRangeBackend{}, &fakeRangeBackend{}
	r := routerWithQueriers(t, tbl, map[string]Querier{"ksm": ksm, "kubelet": kubelet}, nil)
	queries := []Query{
		QContainerCPUUsage, QContainerMemoryWorkingSet, QContainerNetworkReceive, QContainerNetworkTransmit,
		QNodeRootCPUUsage, QNodeRootMemoryWorkingSet, QNodeRootNetworkReceive, QNodeRootNetworkTransmit,
	}
	for _, q := range queries {
		req := cpuRangeQuery()
		req.Query = q
		req.Selector = Selector{}
		_, err := r.QueryRange(t.Context(), req)
		require.NoError(t, err, q)
	}
	ksm.mu.Lock()
	defer ksm.mu.Unlock()
	kubelet.mu.Lock()
	defer kubelet.mu.Unlock()
	assert.Zero(t, ksm.calls, "no cAdvisor query reaches the ksm store")
	assert.Equal(t, len(queries), kubelet.calls)
}

func TestQueryRange_ClientWithoutRangeSupport(t *testing.T) {
	tbl := singleTable(t, "a", "http://vm-a:8428")
	r := routerWithQueriers(t, tbl, map[string]Querier{"a": &fakeBackend{}}, nil)

	_, err := r.QueryRange(t.Context(), cpuRangeQuery())
	require.ErrorIs(t, err, ErrRangeUnsupported)
	assert.Contains(t, err.Error(), `backend "a"`)
}

// Two backends naming one store share its guard: the range query is not
// coalesced, so each backend sends its own request and takes its own slot.
func TestQueryRange_TwoBackendsOnOneStoreTakeTwoSlots(t *testing.T) {
	tbl, err := NewTable([]Backend{
		be("zone-a", "http://vm:8428", allFamilies(), "zone-a"),
		be("zone-b", "http://vm:8428", allFamilies(), "zone-b"),
	})
	require.NoError(t, err)
	shared := &fakeRangeBackend{}
	m := newRecordingMetrics()
	r, err := NewRouter(tbl, m, func(Backend) (Querier, error) { return shared, nil })
	require.NoError(t, err)

	_, err = r.QueryRange(t.Context(), cpuRangeQuery())
	require.NoError(t, err)
	calls, _, _ := shared.seen()
	assert.Equal(t, 2, calls)
	m.mu.Lock()
	defer m.mu.Unlock()
	assert.Equal(t, map[string]int{"zone-a": 1, "zone-b": 1}, m.waits, "one slot acquisition per backend")
}

// --- guard -------------------------------------------------------------------

// A range query holds the store's slot and never touches the cache: two
// identical concurrent range queries both reach upstream, and the cache
// counters and gauge stay at zero.
func TestGuard_RangeQueryTakesSlotAndBypassesCache(t *testing.T) {
	block := make(chan struct{})
	inner := &fakeRangeBackend{block: block, mat: model.Matrix{stream(map[string]string{"pod": "p"}, 1)}}
	m := newRecordingMetrics()
	g := Guard(inner, WithGuardMetrics(m), WithMaxConcurrency(1)).(*guard)

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, err := g.queryRange(t.Context(), "", string(QContainerCPUUsage), "q", testRange)
			assert.NoError(t, err)
		})
	}
	require.Eventually(t, func() bool { c, _, _ := inner.seen(); return c == 1 }, time.Second, time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	c, _, _ := inner.seen()
	assert.Equal(t, 1, c, "the second query waits for the only slot")
	close(block)
	wg.Wait()

	c, _, _ = inner.seen()
	assert.Equal(t, 2, c, "identical range queries are not coalesced")
	m.mu.Lock()
	defer m.mu.Unlock()
	assert.Zero(t, m.hits+m.misses+m.coalesced+m.evictions)
	assert.Zero(t, m.series)
	assert.Equal(t, 2, m.waits[""])
	assert.Equal(t, 1, m.maxInflight[""])
}

// A range query leaves the instant cache as if it never ran: the next instant
// query of the same statement misses, and the one after hits.
func TestGuard_InstantCacheUnaffectedByRange(t *testing.T) {
	inner := &fakeRangeBackend{mat: model.Matrix{stream(map[string]string{"pod": "p"}, 1)}}
	m := newRecordingMetrics()
	g := Guard(inner, WithGuardMetrics(m)).(*guard)

	_, err := g.queryRange(t.Context(), "", string(QContainerCPUUsage), "q", testRange)
	require.NoError(t, err)
	for range 2 {
		_, err = g.Instant(t.Context(), string(QContainerCPUUsage), "q", testRange.End)
		require.NoError(t, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	assert.Equal(t, 1, m.misses)
	assert.Equal(t, 1, m.hits)
	inner.mu.Lock()
	defer inner.mu.Unlock()
	assert.Equal(t, 1, inner.instants, "only the first instant query reached upstream")
	assert.Equal(t, 1, inner.calls)
}

func TestGuard_RangeSlotWaitEndsWithContext(t *testing.T) {
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	inner := &fakeRangeBackend{block: block}
	g := Guard(inner, WithMaxConcurrency(1)).(*guard)

	go func() { _, _ = g.queryRange(t.Context(), "", "q", "q", testRange) }()
	require.Eventually(t, func() bool { c, _, _ := inner.seen(); return c == 1 }, time.Second, time.Millisecond)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := g.queryRange(ctx, "", "q", "q", testRange)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestGuard_RangeUnsupportedInner(t *testing.T) {
	g := Guard(&fakeBackend{}).(*guard)
	_, err := g.queryRange(t.Context(), "", "q", "q", testRange)
	require.ErrorIs(t, err, ErrRangeUnsupported)
}

// A range query that gives up waiting for the store's slot says it was a
// range query: the slot wait is shared with the instant path, which keeps
// its own prefix.
func TestGuard_RangeSlotWaitErrorNamesTheRangePath(t *testing.T) {
	block := make(chan struct{})
	inner := &fakeRangeBackend{block: block}
	g := Guard(inner, WithMaxConcurrency(1)).(*guard)

	held := make(chan error, 1)
	go func() {
		_, err := g.queryRange(t.Context(), "", string(QContainerCPUUsage), "q", testRange)
		held <- err
	}()
	require.Eventually(t, func() bool { c, _, _ := inner.seen(); return c == 1 }, time.Second, time.Millisecond)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := g.queryRange(ctx, "", string(QContainerCPUUsage), "q", testRange)
	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "prom range query "+string(QContainerCPUUsage)+": waiting for upstream slot")

	_, err = g.fetch(ctx, "", string(QPodInfo), "q", time.Unix(0, 0))
	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "prom query "+string(QPodInfo)+": waiting for upstream slot")

	close(block)
	require.NoError(t, <-held)
}
