package kubegraph_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// nodeDetailBackend answers by query name with one pod and its CPU sum, and
// records every query with its evaluation instant.
type nodeDetailBackend struct {
	mu     sync.Mutex
	issued []string
}

func (b *nodeDetailBackend) Instant(_ context.Context, name, query string, at time.Time) (model.Vector, error) {
	b.mu.Lock()
	b.issued = append(b.issued, at.UTC().Format(time.RFC3339Nano)+" "+query)
	b.mu.Unlock()

	sample := func(value model.SampleValue, labels model.Metric) *model.Sample {
		return &model.Sample{Metric: labels, Value: value}
	}
	switch name {
	case promql.QueryNameLabelQuery:
		return model.Vector{sample(1, model.Metric{"namespace": "shop", "pod": "web-0", "uid": "u1"})}, nil
	case string(promql.QNodeDetailPodCPU):
		return model.Vector{
			sample(30, model.Metric{"namespace": "shop", "pod": "web-0"}),
			sample(60, model.Metric{promql.SignalLabel: promql.SignalSteps}),
		}, nil
	case string(promql.QNodeDetailNodeUsage):
		return model.Vector{
			sample(60, model.Metric{promql.SignalLabel: promql.SignalSteps}),
			sample(120, model.Metric{promql.SignalLabel: model.LabelValue(promql.ResourceCPU)}),
		}, nil
	}
	return model.Vector{}, nil
}

func (b *nodeDetailBackend) queries() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := slices.Clone(b.issued)
	slices.Sort(out)
	return out
}

// routedNodeDetailEngine is an engine over b with no result cache, so every
// call reaches the backend.
func routedNodeDetailEngine(t *testing.T, b promql.Querier, opts kubegraph.Options) *kubegraph.Engine {
	t.Helper()
	table, err := promql.SingleBackendTable("http://vm:8428", "", "")
	require.NoError(t, err)
	router, err := promql.NewRouter(table, nil,
		func(promql.Backend) (promql.Querier, error) { return b, nil }, promql.WithQueryCache(0, 0))
	require.NoError(t, err)
	return kubegraph.NewRouted(router, opts)
}

func TestNodeDetailFromValues_Routed(t *testing.T) {
	backend := &nodeDetailBackend{}
	body, err := routedNodeDetailEngine(t, backend, kubegraph.Options{}).
		NodeDetailFromValues(t.Context(), nodeDetailParams(nil))
	require.NoError(t, err)

	assert.Equal(t, "zone-a-prod-c1", body.Node.Cluster)
	assert.Equal(t, "worker-1", body.Node.Name)
	require.Len(t, body.Pods, 1)
	assert.Equal(t, []string{"u1"}, body.Pods[0].UIDs)
	require.NotNil(t, body.Pods[0].CPU.Usage)
	assert.InDelta(t, 0.5, *body.Pods[0].CPU.Usage, 1e-9)
	assert.Len(t, backend.queries(), 12)
}

func TestNodeDetailFromValues_PlainQuerierIssuesNothing(t *testing.T) {
	upstream := promqlfake.New(nil)
	eng := kubegraph.New(upstream, kubegraph.Options{})

	_, err := eng.NodeDetailFromValues(t.Context(), nodeDetailParams(nil))
	require.ErrorIs(t, err, kubegraph.ErrNodeDetailNeedsRouter)

	// An invalid parameter still gives the route's reason.
	_, err = eng.NodeDetailFromValues(t.Context(), nodeDetailParams(map[string][]string{"node": nil}))
	var pe *kubegraph.ParseError
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, "missing_node", pe.Reason)

	assert.Empty(t, upstream.Issued())
}

func TestNodeDetailFromValues_LookupErrorsPassThrough(t *testing.T) {
	_, err := routedNodeDetailEngine(t, promqlfake.New(nil), kubegraph.Options{}).
		NodeDetailFromValues(t.Context(), nodeDetailParams(nil))

	require.ErrorIs(t, err, build.ErrNodeNotObserved)
	assert.Equal(t, build.ReasonNodeNotObserved, build.AsReason(err))
}

func TestNodeDetailFromValues_CustomLabelKeys(t *testing.T) {
	backend := &nodeDetailBackend{}
	eng := routedNodeDetailEngine(t, backend, kubegraph.Options{
		LabelKeys: promql.LabelKeys{AZ: "zone_label", Env: "stage_label"},
	})
	_, err := eng.NodeDetailFromValues(t.Context(), nodeDetailParams(nil))
	require.NoError(t, err)

	queries := backend.queries()
	require.Len(t, queries, 12)
	for _, q := range queries {
		assert.Contains(t, q, `zone_label="zone-a"`)
		assert.Contains(t, q, `stage_label="prod"`)
	}
}

// Two windows of one length ending in the same grid step are the same queries
// at the same instant.
func TestNodeDetailFromValues_EndAlignment(t *testing.T) {
	ask := func(start, end string) []string {
		backend := &nodeDetailBackend{}
		_, err := routedNodeDetailEngine(t, backend, kubegraph.Options{}).NodeDetailFromValues(t.Context(),
			nodeDetailParams(map[string][]string{"start": {start}, "end": {end}}))
		require.NoError(t, err)
		return backend.queries()
	}
	// 1700003610 is on the 30s grid.
	first := ask("1700000011", "1700003611")

	assert.Equal(t, first, ask("1700000039", "1700003639"))
	assert.NotEqual(t, first, ask("1700000040", "1700003640"))
}
