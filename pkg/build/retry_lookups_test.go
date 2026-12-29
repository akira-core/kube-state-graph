package build_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

type rangeStore interface {
	promql.Querier
	promql.RangeQuerier
}

// stallingStore rejects the first issue of one query with a 429 at once and
// needs 20 seconds for every later one. It answers all others at once.
type stallingStore struct {
	rangeStore
	query  promql.Query
	issued atomic.Int64
}

func (s *stallingStore) stall(ctx context.Context, name string) error {
	if name != string(s.query) {
		return nil
	}
	if s.issued.Add(1) == 1 {
		return fmt.Errorf("prom query %s: %w", name, &v1.Error{Type: v1.ErrClient, Msg: "client error: 429"})
	}
	select {
	case <-time.After(20 * time.Second):
		return nil
	case <-ctx.Done():
		return fmt.Errorf("prom query %s: %w", name, ctx.Err())
	}
}

func (s *stallingStore) Instant(ctx context.Context, name, query string, at time.Time) (model.Vector, error) {
	if err := s.stall(ctx, name); err != nil {
		return nil, err
	}
	return s.rangeStore.Instant(ctx, name, query, at)
}

func (s *stallingStore) QueryRange(ctx context.Context, name, query string, r promql.Range) (model.Matrix, error) {
	if err := s.stall(ctx, name); err != nil {
		return nil, err
	}
	return s.rangeStore.QueryRange(ctx, name, query, r)
}

func routerOver(t *testing.T, store promql.Querier) *promql.Router {
	t.Helper()
	table, err := promql.SingleBackendTable("http://vm:8428", "", "")
	require.NoError(t, err)
	router, err := promql.NewRouter(table, nil, func(promql.Backend) (promql.Querier, error) { return store, nil })
	require.NoError(t, err)
	return router
}

// The retries of a read a node lookup can do without never cost the lookup:
// it answers without that read while its deadline is still ahead. A required
// read gets all the time there is.
func TestNodeLookups_RetriesOfOptionalReadsLeaveTimeForTheAnswer(t *testing.T) {
	usage := func(ctx context.Context, t *testing.T, stalled promql.Query) (build.NodePodUsage, error) {
		rows, fx := routedEstate()
		req := usageRequest()
		req.ResolveApplications, req.ResolvePressure = true, true
		return build.ResolveNodePodUsage(ctx, routerOver(t, &stallingStore{rangeStore: newRoutedUsageClient(rows, fx), query: stalled}), req)
	}
	detail := func(ctx context.Context, t *testing.T, stalled promql.Query) (build.NodeDetail, error) {
		fx := detailApps()
		client := &detailAppsClient{detailClient: detailClient{vecs: fx.vecs}, ksm: promqlfake.New(fx.ksm)}
		req := detailRequest()
		if stalled == promql.QStatefulSetAnnotations {
			req.ApplicationSource = build.ApplicationSourceAnnotation
		}
		return build.ResolveNodeDetail(ctx, routerOver(t, &stallingStore{rangeStore: client, query: stalled}), req)
	}
	failedInputs := func(want string) func(context.Context, *testing.T, promql.Query) error {
		return func(ctx context.Context, t *testing.T, stalled promql.Query) error {
			got, err := detail(ctx, t, stalled)
			assert.Equal(t, []string{want}, got.FailedInputs)
			return err
		}
	}
	for stalled, lookup := range map[promql.Query]func(context.Context, *testing.T, promql.Query) error{
		promql.QPodOwner: func(ctx context.Context, t *testing.T, stalled promql.Query) error {
			got, err := usage(ctx, t, stalled)
			assert.True(t, got.ApplicationsDegraded)
			assert.NotEmpty(t, got.Pods)
			return err
		},
		promql.QNodeUsageCPUPressure: func(ctx context.Context, t *testing.T, stalled promql.Query) error {
			got, err := usage(ctx, t, stalled)
			assert.NotEmpty(t, got.Pods)
			return err
		},
		promql.QNodeDetailCapacity:     failedInputs("capacity"),
		promql.QStatefulSetLabels:      failedInputs("application_labels"),
		promql.QStatefulSetAnnotations: failedInputs("controllers"),
	} {
		t.Run(string(stalled), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				start := time.Now()
				require.NoError(t, lookup(ctx, t, stalled))
				assert.InDelta(t, 5, time.Since(start).Seconds(), 0.1, "a third of the time")
			})
		})
	}
	for _, required := range []promql.Query{promql.QNodeDetailPodCPU, promql.QContainerCPUUsage} {
		t.Run(string(required), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				var err error
				if required == promql.QNodeDetailPodCPU {
					_, err = detail(ctx, t, required)
				} else {
					_, err = usage(ctx, t, required)
				}
				require.NoError(t, err)
			})
		})
	}
}
