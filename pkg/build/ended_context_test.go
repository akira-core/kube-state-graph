package build

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/graph"
	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/internal/testlog"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// Spec: "Deadline passes during route resolution". The resolver outlives the
// build and still answers without an error, which is what a swallowed store
// error looks like from here. Both ways the prescan drives a resolver.
func TestBuild_ContextEndedDuringRouteResolution(t *testing.T) {
	cases := map[string]struct {
		timeout time.Duration
		end     func(ctx context.Context, cancel context.CancelFunc)
		want    Reason
	}{
		"the deadline passes": {
			timeout: 200 * time.Millisecond,
			end:     func(ctx context.Context, _ context.CancelFunc) { <-ctx.Done() },
			want:    ReasonTimeout,
		},
		"the caller leaves": {
			timeout: time.Minute,
			end:     func(_ context.Context, cancel context.CancelFunc) { cancel() },
			want:    ReasonCanceled,
		},
	}
	for name, tc := range cases {
		for _, path := range []string{"per key", "batch"} {
			t.Run(path+"/"+name, func(t *testing.T) {
				testlog.Capture(t)
				ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
				defer cancel()
				var asked atomic.Int64
				fn := func(RouteRequest) (RouteDestination, RouteOutcome, error) {
					asked.Add(1)
					tc.end(ctx, cancel)
					return RouteDestination{}, RouteNoGateway, nil
				}
				var resolver RouteResolver = &fakeRouteResolver{fn: fn}
				if path == "batch" {
					resolver = &batchScopedResolver{scope: &fakeBatchScope{fakeRouteResolver: fakeRouteResolver{fn: fn}}}
				}

				g, err := New(promqlfake.New(routedPeers(1)), Options{RouteResolver: resolver}, nil, nil).
					Build(ctx, time.Minute, vlrEnd, promql.Selector{})

				require.Error(t, err)
				assert.Nil(t, g)
				assert.Equal(t, tc.want, AsReason(err))
				assert.EqualValues(t, 1, asked.Load(), "resolution was reached")
			})
		}
	}
}

// endAfter answers like the wrapped fake and ends the build's context as soon
// as one family has been answered. The queries themselves never fail: a query
// that observes the ended context already fails the build.
type endAfter struct {
	promql.Querier

	family promql.Query
	end    func()
}

func (q endAfter) Instant(ctx context.Context, name, query string, ts time.Time) (model.Vector, error) {
	out, err := q.Querier.Instant(ctx, name, query, ts)
	if name == string(q.family) {
		q.end()
	}
	return out, err
}

// Spec: "Deadline passes between two rounds of a storage build". A scoped wave
// that finds the context ended issues nothing and returns no error, which
// would leave a smaller graph that looks complete. Whether a wave is still
// waiting when the context ends is up to the scheduler, so each family is tried
// repeatedly.
func TestBuildStorage_ContextEndedBetweenWaves(t *testing.T) {
	for _, family := range []promql.Query{
		promql.QVolumeLabels, promql.QPVCInfo, promql.QPVCBindings, promql.QPodInfo,
	} {
		t.Run(string(family), func(t *testing.T) {
			testlog.Capture(t)
			for range 20 {
				ctx, cancel := context.WithCancel(t.Context())
				q := endAfter{Querier: promqlfake.New(planEstate()), family: family, end: cancel}
				g, err := New(q, Options{}, nil, nil).BuildStorage(ctx, time.Minute, vlrEnd, vlrSel,
					vlrScope(t, graph.StorageRootAggr, []string{"aggr1"}).Roots)
				cancel()
				require.Error(t, err)
				require.Nil(t, g)
				require.Equal(t, ReasonCanceled, AsReason(err))
			}
		})
	}
}

// The same scenario with a deadline: the answer arrives after it has passed.
func TestBuildStorage_DeadlinePassedBetweenWaves(t *testing.T) {
	for _, family := range []promql.Query{
		promql.QVolumeLabels, promql.QPVCInfo, promql.QPVCBindings, promql.QPodInfo,
	} {
		t.Run(string(family), func(t *testing.T) {
			testlog.Capture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			q := endAfter{Querier: promqlfake.New(planEstate()), family: family, end: func() { <-ctx.Done() }}
			g, err := New(q, Options{}, nil, nil).BuildStorage(ctx, time.Minute, vlrEnd, vlrSel,
				vlrScope(t, graph.StorageRootAggr, []string{"aggr1"}).Roots)
			require.Error(t, err)
			assert.Nil(t, g)
			assert.Equal(t, ReasonTimeout, AsReason(err))
		})
	}
}

// Spec: "Every query answered from the cache". A cache hit never looks
// at the context, so a build every query of which is a hit reaches the end.
func TestBuildRooted_ContextEndedOverAWarmCache(t *testing.T) {
	builds := map[string]func(b *Builder, ctx context.Context) (*graph.Graph, error){
		"storage": func(b *Builder, ctx context.Context) (*graph.Graph, error) {
			return b.BuildStorage(ctx, time.Minute, vlrEnd, vlrSel,
				graph.StorageRoots{Kind: graph.StorageRootAggr, Names: []string{"aggr1"}})
		},
		"k8s": func(b *Builder, ctx context.Context) (*graph.Graph, error) {
			return b.BuildK8s(ctx, time.Minute, vlrEnd, vlrSel,
				graph.StorageRoots{Kind: graph.StorageRootNode, Names: []string{"worker-1"}})
		},
	}
	for endpoint, build := range builds {
		t.Run(endpoint, func(t *testing.T) {
			testlog.Capture(t)
			store := promqlfake.New(planEstate())
			b := New(promql.Guard(store), Options{}, nil, nil)
			_, err := build(b, t.Context())
			require.NoError(t, err)
			issued := len(store.Issued())

			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			g, err := build(b, ctx)
			require.Error(t, err)
			assert.Nil(t, g)
			assert.Equal(t, ReasonCanceled, AsReason(err))
			assert.Len(t, store.Issued(), issued, "every query was a cache hit")
		})
	}
}
