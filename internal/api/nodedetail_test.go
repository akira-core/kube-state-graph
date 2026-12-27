package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/internal/auth"
	"github.com/akira-core/kube-state-graph/internal/config"
	"github.com/akira-core/kube-state-graph/pkg/nodedetail"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

func decodeError(t *testing.T, raw []byte) errReason {
	t.Helper()
	var body errReason
	require.NoError(t, json.Unmarshal(raw, &body))
	return body
}

func TestNodeDetail_Success(t *testing.T) {
	u := onePodUpstream()
	rec := serveNodeDetail(t, nodeDetailServer(t, u, nil), nodeDetailQuery(url.Values{"namespace": {"other"}}))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))

	var body nodedetail.Body
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "zone-a-prod-c1", body.Node.Cluster)
	assert.Equal(t, "worker-1", body.Node.Name)
	require.Len(t, body.Pods, 1)
	assert.Equal(t, []string{"uid-web-0"}, body.Pods[0].UIDs)
	require.NotNil(t, body.Pods[0].CPU.Usage)
	assert.InDelta(t, 0.5, *body.Pods[0].CPU.Usage, 1e-9)
	assert.Len(t, u.queries(), 12)
}

func TestNodeDetail_ConfiguredLabelKeysReachEveryQuery(t *testing.T) {
	u := onePodUpstream()
	rec := serveNodeDetail(t, nodeDetailServer(t, u, func(c *config.Config) {
		c.AZLabel, c.EnvLabel = "zone", "tier"
	}), nodeDetailQuery(nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	asked := u.queries()
	require.Len(t, asked, 12)
	for _, q := range asked {
		assert.Contains(t, q.query, `zone="zone-a"`, q.name)
		assert.Contains(t, q.query, `tier="prod"`, q.name)
		assert.NotContains(t, q.query, `env="`, q.name)
	}
}

func TestNodeDetail_Errors(t *testing.T) {
	tooManyPods := func(u *nodeDetailUpstream, n int) {
		for i := range n {
			u.listPod("shop", "p"+strconv.Itoa(i))
		}
	}
	tests := []struct {
		name    string
		params  url.Values
		prepare func(*nodeDetailUpstream)
		config  func(*config.Config)
		status  int
		reason  string
		message string
		// queried is false for an error that must issue nothing upstream.
		queried bool
	}{
		{name: "missing end", params: url.Values{"end": nil, "node": nil}, status: http.StatusBadRequest, reason: "missing_end"},
		{name: "bad start", params: url.Values{"start": {"x"}}, status: http.StatusBadRequest, reason: "invalid_start"},
		{name: "window of 90 seconds", params: url.Values{"end": {"1700000100"}}, status: http.StatusBadRequest, reason: "invalid_range"},
		{name: "missing cluster", params: url.Values{"cluster": nil}, status: http.StatusBadRequest, reason: "missing_cluster"},
		{name: "missing az", params: url.Values{"az": nil}, status: http.StatusBadRequest, reason: "missing_az"},
		{name: "missing env", params: url.Values{"env": nil}, status: http.StatusBadRequest, reason: "missing_env"},
		{name: "missing node", params: url.Values{"node": nil}, status: http.StatusBadRequest, reason: "missing_node"},
		{
			name: "two nodes", params: url.Values{"node": {"worker-1", "worker-2"}},
			status: http.StatusBadRequest, reason: "invalid_scope", message: "node takes one value",
		},
		{name: "unknown cluster", params: url.Values{"cluster": {"unknown"}}, status: http.StatusBadRequest, reason: "invalid_scope"},
		{
			name:    "unobserved node",
			prepare: func(u *nodeDetailUpstream) { u.rows = nil; clear(u.vecs) },
			status:  http.StatusNotFound, reason: "node_not_observed",
			message: `no series names the node over the window (cluster "c1", az "zone-a", env "prod", node "worker-1")`,
			queried: true,
		},
		{
			name: "pods without usage series",
			prepare: func(u *nodeDetailUpstream) {
				delete(u.vecs, promql.QNodeDetailPodCPU)
				delete(u.vecs, promql.QNodeDetailPodMemory)
			},
			status: http.StatusNotFound, reason: "no_usage_series",
			message: `1 pods are listed on node "worker-1" but no cAdvisor CPU or memory series matched them`,
			queried: true,
		},
		{
			name:    "too many pods",
			prepare: func(u *nodeDetailUpstream) { tooManyPods(u, 1001) },
			status:  http.StatusBadRequest, reason: "too_many_series", message: "shorten the window", queried: true,
		},
		{
			name:    "discovery over the label query limit",
			prepare: func(u *nodeDetailUpstream) { tooManyPods(u, promql.DefaultLabelQueryLimit) },
			status:  http.StatusBadRequest, reason: "too_many_series", message: "shorten the window", queried: true,
		},
		{
			name: "required read fails",
			prepare: func(u *nodeDetailUpstream) {
				u.errs[string(promql.QNodeDetailPodCPU)] = errors.New("boom")
			},
			status: http.StatusBadGateway, reason: "upstream",
			message: "upstream query failed: node_detail_pod_cpu", queried: true,
		},
		{
			// A server setting, not the client's fault.
			name:   "label key collides with a query label",
			config: func(c *config.Config) { c.AZLabel = "pod" },
			status: http.StatusInternalServerError, reason: "internal", message: "internal error",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u := onePodUpstream()
			if tc.prepare != nil {
				tc.prepare(u)
			}
			rec := serveNodeDetail(t, nodeDetailServer(t, u, tc.config), nodeDetailQuery(tc.params))
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			body := decodeError(t, rec.Body.Bytes())
			assert.Equal(t, tc.reason, body.Error.Reason)
			assert.Contains(t, body.Error.Message, tc.message)
			assert.Equal(t, tc.queried, len(u.queries()) > 0)
		})
	}
}

// An upstream failure names the query and nothing of the upstream's own text.
func TestNodeDetail_UpstreamErrorDoesNotLeak(t *testing.T) {
	u := onePodUpstream()
	leak := &url.Error{
		Op: "Post", URL: "http://vm.internal:8428/api/v1/query",
		Err: errors.New("dial tcp 10.1.2.3:8428: connection refused"),
	}
	u.errs[string(promql.QNodeDetailPodMemory)] = leak
	rec := serveNodeDetail(t, nodeDetailServer(t, u, nil), nodeDetailQuery(nil))
	require.Equal(t, http.StatusBadGateway, rec.Code)
	for _, secret := range []string{"vm.internal", "8428", "10.1.2.3", "http://", "refused"} {
		assert.NotContains(t, rec.Body.String(), secret)
	}
}

func TestNodeDetail_OptionalReadDegrades(t *testing.T) {
	u := onePodUpstream()
	u.errs[string(promql.QNodeDetailCapacity)] = errors.New("boom")
	rec := serveNodeDetail(t, nodeDetailServer(t, u, nil), nodeDetailQuery(nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"failed_inputs":["capacity"]`)
}

func TestNodeDetail_MaxWindow(t *testing.T) {
	limit := func(c *config.Config) { c.MaxWindow = time.Hour }

	u := onePodUpstream()
	s := nodeDetailServer(t, u, limit)
	rec := serveNodeDetail(t, s, nodeDetailQuery(url.Values{"end": {"1700003611"}}))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "invalid_range", decodeError(t, rec.Body.Bytes()).Error.Reason)

	// Every parameter error wins over the cap.
	rec = serveNodeDetail(t, s, nodeDetailQuery(url.Values{"end": {"1700003611"}, "node": nil}))
	assert.Equal(t, "missing_node", decodeError(t, rec.Body.Bytes()).Error.Reason)
	assert.Empty(t, u.queries())

	rec = serveNodeDetail(t, s, nodeDetailQuery(nil))
	assert.Equal(t, http.StatusOK, rec.Code, "a window equal to the cap is accepted")
}

// The budget is --build-timeout, not --api-timeout, and an optional read that
// is still running when it passes fails the request.
func TestNodeDetail_BuildTimeout(t *testing.T) {
	const budget = 200 * time.Millisecond
	u := onePodUpstream()
	u.hooks[string(promql.QNodeDetailCapacity)] = func(ctx context.Context) (model.Vector, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s := nodeDetailServer(t, u, func(c *config.Config) {
		c.BuildTimeout, c.APITimeout = budget, 10*time.Millisecond
	})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	began := time.Now()
	resp, err := httpGet(t, srv.URL+"/v1/node-detail?"+nodeDetailQuery(nil).Encode())
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.GreaterOrEqual(t, time.Since(began), budget)
	require.Equal(t, http.StatusGatewayTimeout, resp.StatusCode)
	assert.JSONEq(t, `{"apiVersion":"v1","error":{"reason":"timeout","message":"build timeout"}}`, readBody(t, resp.Body))

	assert.Equal(t, `kube_state_graph_build_rejected_total{reason="timeout"} 1`,
		metricValue(t, srv.URL, `kube_state_graph_build_rejected_total{reason="timeout"}`))
	assert.Equal(t, "kube_state_graph_build_duration_seconds_count 0",
		metricValue(t, srv.URL, "kube_state_graph_build_duration_seconds_count"))
}

func TestNodeDetail_ClientLeaves(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	u := onePodUpstream()
	u.hooks[string(promql.QNodeDetailCapacity)] = func(qctx context.Context) (model.Vector, error) {
		cancel()
		<-qctx.Done()
		return nil, qctx.Err()
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/node-detail?"+nodeDetailQuery(nil).Encode(), nil)
	rec := httptest.NewRecorder()
	nodeDetailServer(t, u, nil).Handler().ServeHTTP(rec, req)

	require.Equal(t, statusClientClosedRequest, rec.Code)
	assert.Equal(t, "canceled", decodeError(t, rec.Body.Bytes()).Error.Reason)
}

func TestNodeDetail_AdmissionLimit(t *testing.T) {
	release := make(chan struct{})
	u := onePodUpstream()
	u.hooks[string(promql.QNodeDetailCapacity)] = func(context.Context) (model.Vector, error) {
		<-release
		return nil, nil
	}
	s := nodeDetailServer(t, u, func(c *config.Config) { c.MaxInflightBuilds = 1 })
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	target := srv.URL + "/v1/node-detail?" + nodeDetailQuery(nil).Encode()

	first := make(chan int, 1)
	go func() {
		status := 0
		if resp, err := httpGet(t, target); err == nil {
			status = resp.StatusCode
			_ = resp.Body.Close()
		}
		first <- status
	}()
	require.Eventually(t, metricIs(srv.URL, "kube_state_graph_inflight_builds", "kube_state_graph_inflight_builds 1"),
		5*time.Second, 5*time.Millisecond)

	resp, err := httpGet(t, target)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	assert.Equal(t, "1", resp.Header.Get("Retry-After"))

	close(release)
	assert.Equal(t, http.StatusOK, <-first)
}

func TestNodeDetail_RequiresKey(t *testing.T) {
	u := onePodUpstream()
	keys := auth.NewKeySet()
	keys.LoadCSV("k1")
	s := newServerWithMocksAndKeys(t, u.querier(t), keys, nil)

	rec := serveNodeDetail(t, s, nodeDetailQuery(nil))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, u.queries())
}

// A node detail is not a graph build: the last-build gauges keep the values of
// the last /v1/graph build.
func TestNodeDetail_LeavesLastBuildGaugesAlone(t *testing.T) {
	u := onePodUpstream()
	u.add(promql.QPodInfo, 1, "cluster", "c1", "namespace", "shop", "pod", "web-0", "uid", "u1", "node", "worker-1")
	s := nodeDetailServer(t, u, nil)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	gauges := func() map[string]float64 {
		families, err := s.metrics.Registry.Gather()
		require.NoError(t, err)
		out := map[string]float64{}
		for _, mf := range families {
			switch mf.GetName() {
			case "kube_state_graph_graph_node_count", "kube_state_graph_graph_edge_count", "kube_state_graph_clusters_observed":
				for _, m := range mf.GetMetric() {
					out[fmt.Sprint(mf.GetName(), m.GetLabel())] = m.GetGauge().GetValue()
				}
			}
		}
		return out
	}
	get := func(path string) {
		resp, err := httpGet(t, srv.URL+path)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
	}

	get("/v1/graph?start=1700000010&end=1700003610&prune=false")
	after := maps.Clone(gauges())
	require.NotEmpty(t, after, "the /v1/graph build wrote the gauges")

	get("/v1/node-detail?" + nodeDetailQuery(nil).Encode())
	assert.Equal(t, after, gauges())
}
