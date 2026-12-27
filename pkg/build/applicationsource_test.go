package build_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/graph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// queryCounter is every upstream seam a build or lookup reads through; it only
// counts the queries it receives.
type queryCounter struct{ n atomic.Int64 }

func (q *queryCounter) Instant(context.Context, string, string, time.Time) (model.Vector, error) {
	q.n.Add(1)
	return nil, nil
}

func (q *queryCounter) QueryLabels(context.Context, promql.LabelQuery) ([]map[string]string, error) {
	q.n.Add(1)
	return nil, nil
}

func (q *queryCounter) QueryRange(context.Context, promql.RangeQuery) (model.Matrix, error) {
	q.n.Add(1)
	return nil, nil
}

func (q *queryCounter) QueryNodeDetail(context.Context, promql.NodeDetailQuery) (model.Vector, error) {
	q.n.Add(1)
	return nil, nil
}

func TestApplicationSource_Valid(t *testing.T) {
	for _, s := range []build.ApplicationSource{"", build.ApplicationSourceLabel, build.ApplicationSourceAnnotation} {
		assert.True(t, s.Valid(), "%q", s)
	}
	for _, s := range []build.ApplicationSource{"both", "Label", " annotation"} {
		assert.False(t, s.Valid(), "%q", s)
	}
}

func TestApplicationSource_UnknownIsRejectedBeforeAnyQuery(t *testing.T) {
	const bad build.ApplicationSource = "both"
	end := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	opts := build.Options{ApplicationSource: bad}
	roots := graph.StorageRoots{Kind: graph.StorageRootNode, Names: []string{"n1"}}
	sel := promql.Selector{AZ: []string{"a"}, Env: []string{"prod"}}

	builds := map[string]func(context.Context, *queryCounter) error{
		"unfiltered build": func(ctx context.Context, q *queryCounter) error {
			_, err := build.New(q, opts, nil, nil).Build(ctx, time.Hour, end, promql.Selector{})
			return err
		},
		"filtered build": func(ctx context.Context, q *queryCounter) error {
			_, err := build.New(q, opts, nil, nil).Build(ctx, time.Hour, end, sel)
			return err
		},
		"topology read": func(ctx context.Context, q *queryCounter) error {
			_, err := build.ReadTopology(ctx, q, time.Hour, end, opts, promql.Selector{})
			return err
		},
		"storage build": func(ctx context.Context, q *queryCounter) error {
			_, err := build.New(q, opts, nil, nil).BuildStorage(ctx, time.Hour, end, sel, roots)
			return err
		},
		"k8s build": func(ctx context.Context, q *queryCounter) error {
			_, err := build.New(q, opts, nil, nil).BuildK8s(ctx, time.Hour, end, sel, roots)
			return err
		},
	}
	for name, run := range builds {
		t.Run(name, func(t *testing.T) {
			q := &queryCounter{}
			err := run(t.Context(), q)
			be, ok := errorAsBuild(err)
			require.True(t, ok, "want a typed build error, got %v", err)
			assert.Equal(t, build.ReasonInvalidScope, be.Reason)
			assert.Contains(t, err.Error(), `"both"`)
			assert.Zero(t, q.n.Load())
		})
	}

	lookups := map[string]struct {
		sentinel error
		run      func(context.Context, *queryCounter) error
	}{
		"pod application": {nil, func(ctx context.Context, q *queryCounter) error {
			_, err := build.ResolvePodApplication(ctx, q, build.PodApplicationRequest{
				Cluster: "c1", Namespace: "shop", Pod: "web-0", At: end, Window: time.Hour,
				ApplicationSource: bad,
			})
			return err
		}},
		"pod applications": {build.ErrInvalidPodApplicationsRequest, func(ctx context.Context, q *queryCounter) error {
			_, err := build.ResolvePodApplications(ctx, q, build.PodApplicationsRequest{
				Cluster: "c1", AZ: "a", Env: "prod", At: end, Window: time.Hour,
				Pods:              []promql.NamePair{{Namespace: "shop", Name: "web-0"}},
				ApplicationSource: bad,
			})
			return err
		}},
		"node pod usage": {build.ErrInvalidNodePodUsageRequest, func(ctx context.Context, q *queryCounter) error {
			req := usageRequest()
			req.ApplicationSource = bad
			_, err := build.ResolveNodePodUsage(ctx, q, req)
			return err
		}},
		"node detail": {build.ErrInvalidNodeDetailRequest, func(ctx context.Context, q *queryCounter) error {
			req := detailRequest()
			req.ApplicationSource = bad
			_, err := build.ResolveNodeDetail(ctx, q, req)
			return err
		}},
	}
	for name, tc := range lookups {
		t.Run(name, func(t *testing.T) {
			q := &queryCounter{}
			err := tc.run(t.Context(), q)
			require.ErrorContains(t, err, `"both"`)
			if tc.sentinel != nil {
				require.ErrorIs(t, err, tc.sentinel)
			}
			assert.Zero(t, q.n.Load())
		})
	}
}

func errorAsBuild(err error) (*build.Error, bool) {
	return errors.AsType[*build.Error](err)
}
