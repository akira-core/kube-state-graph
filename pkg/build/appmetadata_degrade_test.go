package build

import (
	"context"
	"errors"
	"strings"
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

const appMetaDegradeWarn = "optional topology query failed; continuing with empty vector"

// appMetaHook runs hook in place of every application-metadata query and
// records that one was issued; every other query goes to inner.
type appMetaHook struct {
	inner   promql.Querier
	hook    func(ctx context.Context) error
	reached atomic.Bool
}

func (h *appMetaHook) Instant(ctx context.Context, name, query string, end time.Time) (model.Vector, error) {
	if name == string(promql.QAppMetadata) {
		h.reached.Store(true)
		if err := h.hook(ctx); err != nil {
			return nil, err
		}
	}
	return h.inner.Instant(ctx, name, query, end)
}

// degradeEndpoint is one of the three reads that carry the application-metadata
// metric, with the fixtures it needs and one required sibling query that runs
// beside the metric read.
type degradeEndpoint struct {
	name    string
	sibling promql.Query
	fx      func() map[promql.Query]model.Vector
	build   func(t *testing.T, ctx context.Context, q promql.Querier, opts Options) (*graph.Graph, error)
}

func degradeEndpoints() []degradeEndpoint {
	withRow := func() map[promql.Query]model.Vector {
		fx := planEstate()
		fx[promql.QAppMetadata] = model.Vector{appMetaRow("shop", "orders-0", "shop-v2", "team-a", "alice")}
		return fx
	}
	return []degradeEndpoint{
		{
			name: "graph", sibling: promql.QPodInfo, fx: withRow,
			build: func(_ *testing.T, ctx context.Context, q promql.Querier, opts Options) (*graph.Graph, error) {
				return New(q, opts, nil, nil).Build(ctx, time.Minute, vlrEnd, promql.Selector{})
			},
		},
		{
			name: "storage", sibling: promql.QNodeInfo, fx: appMetaClaimEstate,
			build: func(t *testing.T, ctx context.Context, q promql.Querier, opts Options) (*graph.Graph, error) {
				return New(q, opts, nil, nil).BuildStorage(ctx, time.Minute, vlrEnd, vlrSel, appMetaClaimScope(t).Roots)
			},
		},
		{
			name: "k8s", sibling: promql.QKubeletVolumeUsedBytes, fx: withRow,
			build: func(t *testing.T, ctx context.Context, q promql.Querier, opts Options) (*graph.Graph, error) {
				return New(q, opts, nil, nil).BuildK8s(ctx, time.Minute, vlrEnd, vlrSel,
					k8sRootsOf(t, graph.StorageRootPod, "shop/orders-0", "shop/web-0"))
			},
		},
	}
}

func failAppMetadata(msg string) func(name, _ string) error {
	return func(name, _ string) error {
		if name == string(promql.QAppMetadata) {
			return errors.New(msg)
		}
		return nil
	}
}

// Spec: the degrade Warn names the family and nothing of the upstream error:
// neither the backend URL nor the configured metric name.
func TestAppMetadataDegrade_WarnCarriesNoUpstreamDetail(t *testing.T) {
	src := defaultAppMetadata()
	for _, ep := range degradeEndpoints() {
		t.Run(ep.name, func(t *testing.T) {
			buf := testlog.Capture(t)
			q := promqlfake.New(ep.fx())
			q.Fail = failAppMetadata(`Post "http://vm.internal:8428/api/v1/query": bad_data ` + src.Metric)
			g, err := ep.build(t, t.Context(), q, Options{AppMetadata: &src})
			require.NoError(t, err)
			require.NotEmpty(t, g.NodesByID)
			assert.Nil(t, g.NamespaceMetadata)
			assert.Nil(t, g.ApplicationMetadata)

			out := buf.String()
			assert.Equal(t, 1, strings.Count(out, appMetaDegradeWarn))
			assert.Contains(t, out, "query=app_metadata")
			assert.NotContains(t, out, "vm.internal")
			assert.NotContains(t, out, src.Metric)
			assert.NotContains(t, out, "error=")
		})
	}
}

// Spec: a caller cancel and an expired build context stay 499 / 504 and are
// never logged as a degrade.
func TestAppMetadataDegrade_DoneContextKeepsItsReason(t *testing.T) {
	src := defaultAppMetadata()
	for _, ep := range degradeEndpoints() {
		t.Run(ep.name+"/canceled", func(t *testing.T) {
			buf := testlog.Capture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := &appMetaHook{inner: promqlfake.New(ep.fx()), hook: func(c context.Context) error {
				cancel()
				<-c.Done()
				return c.Err()
			}}
			_, err := ep.build(t, ctx, h, Options{AppMetadata: &src})
			require.Error(t, err)
			require.True(t, h.reached.Load(), "the metric read was in flight")
			assert.Equal(t, ReasonCanceled, AsReason(err))
			assert.NotContains(t, buf.String(), appMetaDegradeWarn)
		})
		t.Run(ep.name+"/timeout", func(t *testing.T) {
			buf := testlog.Capture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			h := &appMetaHook{inner: promqlfake.New(ep.fx()), hook: func(c context.Context) error {
				<-c.Done()
				return c.Err()
			}}
			_, err := ep.build(t, ctx, h, Options{AppMetadata: &src})
			require.Error(t, err)
			require.True(t, h.reached.Load(), "the metric read was in flight")
			assert.Equal(t, ReasonTimeout, AsReason(err))
			assert.NotContains(t, buf.String(), appMetaDegradeWarn)
		})
	}
}

// Spec: a failing required sibling fails the build with its own reason; the
// metric read it cancelled is not a degrade.
func TestAppMetadataDegrade_RequiredSiblingKeepsItsReason(t *testing.T) {
	src := defaultAppMetadata()
	for _, ep := range degradeEndpoints() {
		t.Run(ep.name, func(t *testing.T) {
			buf := testlog.Capture(t)
			inner := promqlfake.New(ep.fx())
			h := &appMetaHook{inner: inner, hook: func(c context.Context) error {
				<-c.Done()
				return c.Err()
			}}
			// The sibling fails only once the metric read is in flight, so the
			// cancellation it causes always lands on a read that is running.
			inner.Fail = func(name, _ string) error {
				if name != string(ep.sibling) {
					return nil
				}
				deadline := time.Now().Add(5 * time.Second)
				for !h.reached.Load() && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				return errors.New("sibling down")
			}
			_, err := ep.build(t, t.Context(), h, Options{AppMetadata: &src})
			require.Error(t, err)
			require.True(t, h.reached.Load(), "the metric read was in flight")
			be, ok := errors.AsType[*Error](err)
			require.True(t, ok)
			assert.Equal(t, ReasonUpstream, be.Reason)
			assert.Equal(t, string(ep.sibling), be.Query)
			assert.NotContains(t, buf.String(), appMetaDegradeWarn)
		})
	}
}

// Spec: only a *QueryError degrades; a converted panic stays fatal.
func TestAppMetadataDegrade_PanicStaysFatal(t *testing.T) {
	src := defaultAppMetadata()
	for _, ep := range degradeEndpoints() {
		t.Run(ep.name, func(t *testing.T) {
			buf := testlog.Capture(t)
			h := &appMetaHook{inner: promqlfake.New(ep.fx()), hook: func(context.Context) error {
				panic("boom")
			}}
			_, err := ep.build(t, t.Context(), h, Options{AppMetadata: &src})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "panic in app_metadata query")
			assert.NotContains(t, buf.String(), appMetaDegradeWarn)
		})
	}
}

// Spec: one failing chunk discards the rows of the chunks that succeeded.
func TestBuildStorage_AppMetadataOneFailingChunkDiscardsEveryRow(t *testing.T) {
	src := defaultAppMetadata()
	q := promqlfake.New(appMetaClaimEstate())
	q.Fail = func(name, query string) error {
		if name == string(promql.QAppMetadata) && strings.Contains(query, `"archive"`) {
			return errors.New("chunk down")
		}
		return nil
	}
	g, err := New(q, Options{AppMetadata: &src, QoSScopeBatchBytes: 1}, nil, nil).BuildStorage(
		t.Context(), time.Minute, vlrEnd, vlrSel, appMetaClaimScope(t).Roots)
	require.NoError(t, err)
	require.Len(t, q.QueriesFor(promql.QAppMetadata), 2, "both chunks were issued")
	assert.Nil(t, g.NamespaceMetadata, "no partial group fields")
	assert.Nil(t, g.ApplicationMetadata)
}

// Spec: a failing backend of a two-backend appmeta table degrades.
func TestBuild_AppMetadataFailingBackendDegrades(t *testing.T) {
	src := defaultAppMetadata()
	row := appMetaSample(map[string]string{"cluster": "c", "namespace": "shop", "owner": "team-a"}, 1)
	good := newRoutedFake(map[promql.Query]model.Vector{promql.QAppMetadata: {row}})
	down := promqlfake.New(nil)
	down.Fail = failAppMetadata("backend b down")

	tbl, err := promql.NewTable([]promql.Backend{
		promql.NewBackend("a", "http://vm-a:8428", allFamilies(), nil, "", ""),
		promql.NewBackend("b", "http://vm-b:8428", allFamilies(), nil, "", ""),
	})
	require.NoError(t, err)
	r, err := promql.NewRouter(tbl, nil, func(b promql.Backend) (promql.Querier, error) {
		if b.Name() == "a" {
			return good, nil
		}
		return down, nil
	})
	require.NoError(t, err)

	_, err = New(r, Options{AppMetadata: &src}, nil, nil).
		Build(t.Context(), time.Minute, vlrEnd, promql.Selector{})
	assert.NoError(t, err)
}

// Spec (design D6): a degraded scoped read is absent from RawSeriesCount (it
// never reached the tally), while /v1/graph's first-wave leg is present and 0.
func TestAppMetadataDegrade_RawSeriesCount(t *testing.T) {
	src := defaultAppMetadata()
	opts := Options{AppMetadata: &src}.withAppMetadataDefaults()

	t.Run("graph tallies present-and-zero", func(t *testing.T) {
		q := promqlfake.New(planEstate())
		q.Fail = failAppMetadata("down")
		tp, err := readTopology(t.Context(), q, time.Minute, vlrEnd, opts, promql.Selector{}, fullPlan)
		require.NoError(t, err)
		require.Contains(t, tp.RawSeriesCount, string(promql.QAppMetadata))
		assert.Equal(t, 0, tp.RawSeriesCount[string(promql.QAppMetadata)])
	})

	t.Run("storage leaves it absent", func(t *testing.T) {
		q := promqlfake.New(appMetaClaimEstate())
		q.Fail = failAppMetadata("down")
		plan := storagePlan(appMetaClaimScope(t).Roots)
		tp, err := readTopology(t.Context(), q, time.Minute, vlrEnd, opts, vlrSel, plan)
		require.NoError(t, err)
		require.NotEmpty(t, q.QueriesFor(promql.QAppMetadata))
		assert.NotContains(t, tp.RawSeriesCount, string(promql.QAppMetadata))
	})
}
