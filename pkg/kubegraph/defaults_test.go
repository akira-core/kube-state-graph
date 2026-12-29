package kubegraph_test

import (
	"context"
	"fmt"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// countingQuerier counts upstream calls and records every evaluation instant.
// The outside-retention up{} probe is counted separately: it evaluates at the
// wall clock, not the request's end, and always bypasses the cache.
type countingQuerier struct {
	mu     sync.Mutex
	calls  int
	probes int
	ts     map[time.Time]bool
}

func (c *countingQuerier) Instant(_ context.Context, name, _ string, ts time.Time) (model.Vector, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if name == string(promql.QUpProbe) {
		c.probes++
		return model.Vector{}, nil
	}
	c.calls++
	if c.ts == nil {
		c.ts = map[time.Time]bool{}
	}
	c.ts[ts.UTC()] = true
	return model.Vector{}, nil
}

func (c *countingQuerier) snapshot() (int, map[time.Time]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls, c.ts
}

var unalignedWindow = url.Values{
	"start": {"2026-05-02T12:04:17Z"},
	"end":   {"2026-05-02T12:19:47Z"},
}

func TestEngine_EndAlignDefaultsOn(t *testing.T) {
	cases := []struct {
		name  string
		align time.Duration
		want  string
	}{
		{"zero uses the default grid", 0, "2026-05-02T12:19:30Z"},
		{"negative disables alignment", -1, "2026-05-02T12:19:47Z"},
		{"positive sets the grid", time.Minute, "2026-05-02T12:19:00Z"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := &countingQuerier{}
			eng := kubegraph.New(q, kubegraph.Options{APITimeout: time.Second, EndAlign: tc.align})
			_, err := eng.BuildFromValues(t.Context(), unalignedWindow)
			require.NoError(t, err)
			_, err = eng.BuildStorageFromValues(t.Context(), url.Values{
				"start": unalignedWindow["start"], "end": unalignedWindow["end"],
				"az": {"zone-a"}, "env": {"prod"}, "aggr": {"aggr1"},
			})
			require.NoError(t, err)

			want, _ := time.Parse(time.RFC3339, tc.want)
			_, seen := q.snapshot()
			assert.Equal(t, map[time.Time]bool{want: true}, seen,
				"every upstream query of both endpoints evaluates at the aligned end")
		})
	}
}

// A plain Querier handed to New is guarded by default: a second identical
// build is answered from the cache.
func TestEngine_PlainQuerierCachedByDefault(t *testing.T) {
	q := &countingQuerier{}
	eng := kubegraph.New(q, kubegraph.Options{APITimeout: time.Second})
	_, err := eng.BuildFromValues(t.Context(), unalignedWindow)
	require.NoError(t, err)
	first, _ := q.snapshot()
	require.Positive(t, first)

	_, err = eng.BuildFromValues(t.Context(), unalignedWindow)
	require.NoError(t, err)
	second, _ := q.snapshot()
	assert.Equal(t, first, second, "identical build served from the query cache")
}

func TestEngine_PlainQuerierCacheOptOut(t *testing.T) {
	q := &countingQuerier{}
	eng := kubegraph.New(q, kubegraph.Options{APITimeout: time.Second, QueryCacheMaxSeries: -1})
	_, err := eng.BuildFromValues(t.Context(), unalignedWindow)
	require.NoError(t, err)
	first, _ := q.snapshot()
	_, err = eng.BuildFromValues(t.Context(), unalignedWindow)
	require.NoError(t, err)
	second, _ := q.snapshot()
	assert.Equal(t, 2*first, second)
}

// A lifetime follows the same rule as the budget: zero is the default, negative
// is off.
func TestEngine_QueryCacheTTL(t *testing.T) {
	for name, tc := range map[string]struct {
		ttl      time.Duration
		requeryN int // how many times each query reaches upstream over two builds
	}{
		"zero uses the default lifetime": {0, 1},
		"negative disables the cache":    {-1, 2},
		"positive sets the lifetime":     {time.Nanosecond, 2},
	} {
		t.Run(name, func(t *testing.T) {
			q := &countingQuerier{}
			eng := kubegraph.New(q, kubegraph.Options{QueryCacheTTL: tc.ttl})
			_, err := eng.BuildFromValues(t.Context(), unalignedWindow)
			require.NoError(t, err)
			first, _ := q.snapshot()
			require.Positive(t, first)
			_, err = eng.BuildFromValues(t.Context(), unalignedWindow)
			require.NoError(t, err)
			second, instants := q.snapshot()
			assert.Equal(t, tc.requeryN*first, second)
			assert.Equal(t, map[time.Time]bool{time.Date(2026, 5, 2, 12, 19, 30, 0, time.UTC): true}, instants,
				"the lifetime does not touch the alignment")
		})
	}
}

// peakQuerier records the largest number of calls in flight at once. It leaves
// the count(up) probe out: that query never waits for a slot, so it may run
// beside a full limit.
type peakQuerier struct{ inflight, peak atomic.Int64 }

func (p *peakQuerier) Instant(_ context.Context, name, _ string, _ time.Time) (model.Vector, error) {
	if name == string(promql.QUpProbe) {
		return model.Vector{}, nil
	}
	n := p.inflight.Add(1)
	defer p.inflight.Add(-1)
	for peak := p.peak.Load(); n > peak && !p.peak.CompareAndSwap(peak, n); peak = p.peak.Load() {
	}
	time.Sleep(time.Millisecond) // long enough for an unbounded fan-out to overlap
	return model.Vector{}, nil
}

// Turning the cache off by its lifetime leaves the concurrency limit on.
func TestEngine_NegativeQueryCacheTTLKeepsTheLimit(t *testing.T) {
	q := &peakQuerier{}
	eng := kubegraph.New(q, kubegraph.Options{QueryCacheTTL: -1, MaxConcurrency: 2})
	_, err := eng.BuildStorageFromValues(t.Context(), url.Values{
		"start": unalignedWindow["start"], "end": unalignedWindow["end"],
		"az": {"zone-a"}, "env": {"prod"}, "aggr": {"aggr1"},
	})
	require.NoError(t, err)
	_, err = eng.BuildFromValues(t.Context(), unalignedWindow)
	require.NoError(t, err)
	assert.LessOrEqual(t, q.peak.Load(), int64(2))
}

// Probe always reaches upstream, never the cache.
func TestEngine_ProbeNeverCached(t *testing.T) {
	q := &countingQuerier{}
	eng := kubegraph.New(q, kubegraph.Options{})
	require.NoError(t, eng.Probe(t.Context()))
	require.NoError(t, eng.Probe(t.Context()))
	q.mu.Lock()
	defer q.mu.Unlock()
	assert.Equal(t, 2, q.probes)
}

// A Router passed to New is used as-is, so its zone routing still reaches the
// builder, and it carries its own default guard.
func TestEngine_RouterKeepsRoutingAndDefaults(t *testing.T) {
	zoneA, zoneB := &countingQuerier{}, &countingQuerier{}
	fams := []promql.Family{promql.FamilyKSM, promql.FamilyKubelet, promql.FamilyServiceGraph, promql.FamilyProbe, promql.FamilyHarvest}
	table, err := promql.NewTable([]promql.Backend{
		promql.NewBackend("zone-a", "http://vm-a:8428", fams, []string{"zone-a"}, "", ""),
		promql.NewBackend("zone-b", "http://vm-b:8428", fams, []string{"zone-b"}, "", ""),
	})
	require.NoError(t, err)
	byName := map[string]promql.Querier{"zone-a": zoneA, "zone-b": zoneB}
	router, err := promql.NewRouter(table, nil, func(b promql.Backend) (promql.Querier, error) {
		return byName[b.Name()], nil
	})
	require.NoError(t, err)

	eng := kubegraph.New(router, kubegraph.Options{APITimeout: time.Second})
	vals := url.Values{"start": unalignedWindow["start"], "end": unalignedWindow["end"], "az": {"zone-a"}}
	_, err = eng.BuildFromValues(t.Context(), vals)
	require.NoError(t, err)
	a1, _ := zoneA.snapshot()
	b1, _ := zoneB.snapshot()
	assert.Positive(t, a1)
	assert.Less(t, b1, a1, "zone-scoped families never reached zone-b")

	_, err = eng.BuildFromValues(t.Context(), vals)
	require.NoError(t, err)
	a2, _ := zoneA.snapshot()
	assert.Equal(t, a1, a2, "the router's default cache answered the repeat")
}

// rejectingQuerier answers the first n reads of kube_pod_info with a 429.
type rejectingQuerier struct {
	left atomic.Int64
}

func (q *rejectingQuerier) Instant(_ context.Context, name, _ string, _ time.Time) (model.Vector, error) {
	if name == string(promql.QPodInfo) && q.left.Add(-1) >= 0 {
		return nil, fmt.Errorf("prom query %s: %w", name, &v1.Error{Type: v1.ErrClient, Msg: "client error: 429"})
	}
	return model.Vector{}, nil
}

func TestEngine_MaxRetries(t *testing.T) {
	for name, tc := range map[string]struct {
		option     int
		rejections int64
		wantErr    bool
	}{
		"zero uses the default":         {0, promql.DefaultMaxRetries, false},
		"the default is a bound":        {0, promql.DefaultMaxRetries + 1, true},
		"negative disables the retries": {-1, 1, true},
		"positive sets the bound":       {4, 4, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := &rejectingQuerier{}
				q.left.Store(tc.rejections)
				eng := kubegraph.New(q, kubegraph.Options{MaxRetries: tc.option})
				_, err := eng.BuildFromValues(t.Context(), unalignedWindow)
				assert.Equal(t, tc.wantErr, err != nil, "%v", err)
			})
		})
	}
}
