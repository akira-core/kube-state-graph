package promql

import (
	"context"
	"errors"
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
	mu      sync.Mutex
	mat     model.Matrix
	err     error
	block   chan struct{} // when set, each call waits for it or ctx
	calls   int
	queries []string
	ranges  []Range
}

func (f *fakeRangeBackend) Instant(context.Context, string, string, time.Time) (model.Vector, error) {
	return model.Vector{}, nil
}

func (f *fakeRangeBackend) QueryRange(ctx context.Context, _, query string, r Range) (model.Matrix, error) {
	f.mu.Lock()
	f.calls++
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

// --- AlignRange ------------------------------------------------------------

func TestAlignRange(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, "2026-01-02T"+s+"Z")
		require.NoError(t, err)
		return v
	}
	s, e := AlignRange(at("11:00:10"), at("12:00:50"), time.Minute)
	assert.Equal(t, at("11:00:00"), s)
	assert.Equal(t, at("12:00:00"), e, "floored, not rounded")

	s, e = AlignRange(at("11:00:10"), at("11:00:50"), time.Minute)
	assert.Equal(t, at("11:00:00"), s)
	assert.Equal(t, at("11:00:00"), e, "a collapsed pair is returned, not rejected")

	s, e = AlignRange(at("11:00:10"), at("11:00:50"), 500*time.Millisecond)
	assert.Equal(t, at("11:00:10"), s, "a sub-second step leaves the inputs unchanged")
	assert.Equal(t, at("11:00:50"), e)

	s, _ = AlignRange(time.Unix(100, 0), time.Unix(200, 0), 7*time.Second)
	assert.Equal(t, time.Unix(98, 0), s, "the grid is anchored at the Unix epoch")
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
	g := Guard(inner, WithGuardMetrics(m), WithMaxConcurrency(1)).(RangeQuerier)

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, err := g.QueryRange(t.Context(), string(QContainerCPUUsage), "q", testRange)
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

func TestGuard_RangeSlotWaitEndsWithContext(t *testing.T) {
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	inner := &fakeRangeBackend{block: block}
	g := Guard(inner, WithMaxConcurrency(1)).(RangeQuerier)

	go func() { _, _ = g.QueryRange(t.Context(), "q", "q", testRange) }()
	require.Eventually(t, func() bool { c, _, _ := inner.seen(); return c == 1 }, time.Second, time.Millisecond)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := g.QueryRange(ctx, "q", "q", testRange)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestGuard_RangeUnsupportedInner(t *testing.T) {
	g := Guard(&fakeBackend{}).(RangeQuerier)
	_, err := g.QueryRange(t.Context(), "q", "q", testRange)
	require.ErrorIs(t, err, ErrRangeUnsupported)
}
