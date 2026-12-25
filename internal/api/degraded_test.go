package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/internal/config"
	"github.com/akira-core/kube-state-graph/pkg/promql"
	promqlmocks "github.com/akira-core/kube-state-graph/pkg/promql/mocks"
)

// graphOver answers GET /v1/graph (inventory view, so one lone pod is drawn)
// from a store holding one pod, with answer deciding every other query.
func graphOver(t *testing.T, override func(*config.Config), answer func(ctx context.Context, name string) (model.Vector, error)) (*httptest.ResponseRecorder, *Server) {
	t.Helper()
	q := promqlmocks.NewMockQuerier(t)
	q.EXPECT().Instant(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(ctx context.Context, name, _ string, _ time.Time) (model.Vector, error) {
			if name == string(promql.QPodInfo) {
				return vec(map[string]string{"cluster": "c1", "namespace": "shop", "pod": "web-0", "uid": "u0"}), nil
			}
			return answer(ctx, name)
		}).Maybe()
	s := newServerWithMocks(t, q, override)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/v1/graph?start=1700000000&end=1700003600&prune=false", nil))
	return rec, s
}

// Spec: "Body of a degraded build". The body of a degraded
// build is byte-equal to the one a store without those rows gives, and no
// header tells them apart. The goldens serialise hand-built graphs, so they
// could not show a leak.
func TestGraph_DegradedInputsAreNotServed(t *testing.T) {
	const query = string(promql.QPodContainerInfo)
	complete, _ := graphOver(t, nil, func(context.Context, string) (model.Vector, error) {
		return model.Vector{}, nil
	})
	failed := false
	degraded, _ := graphOver(t, nil, func(_ context.Context, name string) (model.Vector, error) {
		if name == query {
			failed = true
			return nil, errors.New("upstream 5xx")
		}
		return model.Vector{}, nil
	})

	require.True(t, failed)
	require.Equal(t, http.StatusOK, degraded.Code)
	require.Contains(t, degraded.Body.String(), "web-0")
	assert.Equal(t, complete.Body.String(), degraded.Body.String())

	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(degraded.Body.Bytes(), &body))
	assert.Equal(t, []string{"apiVersion", "clusters", "elements"}, slices.Sorted(maps.Keys(body)))
	for name, values := range degraded.Header() {
		for _, value := range append(values, name) {
			assert.NotContains(t, value, query)
		}
	}
}

// Spec: "HTTP responses are unchanged". The store answers a query without an
// error after the deadline, so no failed query ends the build. The handler
// checks the deadline too, so this pins the response and that the two checks
// count one rejected build, not which of them fired; pkg/build tests its own.
func TestGraph_BuildThatOutlivesItsDeadlineIsATimeout(t *testing.T) {
	rec, s := graphOver(t, func(c *config.Config) { c.BuildTimeout = 50 * time.Millisecond },
		func(ctx context.Context, name string) (model.Vector, error) {
			if name == string(promql.QNodeInfo) {
				<-ctx.Done()
			}
			return model.Vector{}, nil
		})

	assert.Equal(t, http.StatusGatewayTimeout, rec.Code)
	assert.JSONEq(t, `{"apiVersion":"v1","error":{"reason":"timeout","message":"build timeout"}}`, rec.Body.String())
	assert.Contains(t, scrapeMetrics(t, s.metrics), `kube_state_graph_build_rejected_total{reason="timeout"} 1`)
}
