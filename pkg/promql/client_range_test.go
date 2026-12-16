package promql

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// QueryRange makes fakeAPI answer range queries with the same canned value.
func (f fakeAPI) QueryRange(_ context.Context, _ string, _ v1.Range, _ ...v1.Option) (model.Value, v1.Warnings, v1.Infos, error) {
	return f.val, f.warns, nil, f.err
}

func TestClientQueryRange_ReturnsMatrixAndObservesSeries(t *testing.T) {
	m := newRecordingMetrics()
	// Several points per stream, so a point count (12) cannot pass for the
	// series count (3).
	mat := model.Matrix{
		stream(map[string]string{"pod": "a"}, 1, 2, 3, 4),
		stream(map[string]string{"pod": "b"}, 1, 2, 3, 4),
		stream(map[string]string{"pod": "c"}, 1, 2, 3, 4),
	}
	c := &Client{api: fakeAPI{val: mat}, metrics: m}

	got, err := c.QueryRange(t.Context(), string(QContainerCPUUsage), "q", testRange)
	require.NoError(t, err)
	assert.Equal(t, mat, got)
	m.mu.Lock()
	defer m.mu.Unlock()
	assert.Equal(t, map[string]int{string(QContainerCPUUsage): 1}, m.durationNames, "recorded under the fixed query name, never the statement")
	assert.Equal(t, map[string][]int{string(QContainerCPUUsage): {3}}, m.seriesByName, "the series count, not the point count")
	assert.Zero(t, m.failures)
}

func TestClientQueryRange_ResultTypeMismatchFails(t *testing.T) {
	m := newRecordingMetrics()
	c := &Client{api: fakeAPI{val: model.Vector{}}, metrics: m}

	_, err := c.QueryRange(t.Context(), string(QContainerCPUUsage), "q", testRange)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unexpected result type")
	m.mu.Lock()
	defer m.mu.Unlock()
	assert.Equal(t, 1, m.failures)
	assert.Zero(t, m.seriesObservations, "a failed query observes no series count")
}

func TestClientQueryRange_UpstreamErrorCounted(t *testing.T) {
	m := newRecordingMetrics()
	c := &Client{api: fakeAPI{err: errors.New("boom")}, metrics: m}

	_, err := c.QueryRange(t.Context(), string(QContainerCPUUsage), "q", testRange)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "prom range query "+string(QContainerCPUUsage))
	m.mu.Lock()
	defer m.mu.Unlock()
	assert.Equal(t, map[string]int{string(QContainerCPUUsage): 1}, m.failureNames)
	assert.Empty(t, m.seriesByName, "a failed query observes no series count")
}

func TestClientQueryRange_WarningsLogged(t *testing.T) {
	buf := captureClientLogs(t)
	c := &Client{api: fakeAPI{val: model.Matrix{}, warns: v1.Warnings{"partial response"}}}

	_, err := c.QueryRange(t.Context(), string(QContainerCPUUsage), "q", testRange)
	require.NoError(t, err)
	out := buf.String()
	assert.Contains(t, out, "upstream query returned warnings")
	assert.Contains(t, out, "query_name="+string(QContainerCPUUsage))
}

// rangeCapture is a minimal query_range endpoint recording each request's form.
type rangeCapture struct {
	mu    sync.Mutex
	paths []string
	forms []map[string][]string
}

func (c *rangeCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	c.mu.Lock()
	c.paths = append(c.paths, r.URL.Path)
	c.forms = append(c.forms, r.Form)
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"pod":"p"},"values":[[1700000000,"1"]]}]}}`))
}

// The range client sends start, end and step verbatim and derives the upstream
// timeout from the context deadline exactly like the instant client.
func TestClientQueryRange_SendsRangeAndTimeout(t *testing.T) {
	capture := &rangeCapture{}
	srv := httptest.NewServer(capture)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, nil)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 9700*time.Millisecond)
	defer cancel()
	got, err := c.QueryRange(ctx, string(QContainerCPUUsage), "q", testRange)
	require.NoError(t, err)
	require.Len(t, got, 1)

	_, err = c.QueryRange(context.Background(), string(QContainerCPUUsage), "q", testRange)
	require.NoError(t, err)

	capture.mu.Lock()
	defer capture.mu.Unlock()
	require.Len(t, capture.forms, 2)
	assert.Equal(t, "/api/v1/query_range", capture.paths[0])
	form := capture.forms[0]
	assertUnixParam(t, form["start"], testRange.Start)
	assertUnixParam(t, form["end"], testRange.End)
	assert.Equal(t, []string{"60"}, form["step"])
	require.Len(t, form["timeout"], 1)
	timeout, err := time.ParseDuration(form["timeout"][0])
	require.NoError(t, err)
	// A real clock runs between WithTimeout and the send, so the wire value is
	// a band; TestEvaluationTimeout pins 9.7s -> 9s exactly for both paths,
	// which share queryOptions.
	assert.Equal(t, timeout.Truncate(time.Second), timeout, "whole seconds only")
	assert.GreaterOrEqual(t, timeout, 8*time.Second)
	assert.LessOrEqual(t, timeout, 9*time.Second)
	assert.NotContains(t, capture.forms[1], "timeout", "no deadline, no timeout parameter")
}

func assertUnixParam(t *testing.T, got []string, want time.Time) {
	t.Helper()
	require.Len(t, got, 1)
	v, err := strconv.ParseFloat(got[0], 64)
	require.NoError(t, err)
	assert.InDelta(t, float64(want.Unix()), v, 0)
}

func TestClientQueryRange_OversizedResponseFails(t *testing.T) {
	body := `{"status":"success","data":{"resultType":"matrix","result":[` +
		strings.Repeat(`{"metric":{"pod":"p"},"values":[[1,"1"]]},`, 100) +
		`{"metric":{"pod":"q"},"values":[[1,"1"]]}]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	small, err := New(srv.URL, nil, WithMaxResponseBytes(256))
	require.NoError(t, err)
	_, err = small.QueryRange(t.Context(), string(QContainerCPUUsage), "q", testRange)
	require.ErrorIs(t, err, ErrResponseTooLarge)
}

// The range client's prometheus.query span names the backend and carries the
// series count of the matrix, as the instant client's does.
func TestClientQueryRange_SpanCarriesSeriesCountAndBackend(t *testing.T) {
	exp := installTestTracer(t)
	srv := httptest.NewServer(&rangeCapture{})
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, nil, WithBackendName("zone-b"))
	require.NoError(t, err)

	got, err := c.QueryRange(t.Context(), string(QContainerCPUUsage), "q", testRange)
	require.NoError(t, err)
	require.Len(t, got, 1)

	var query *tracetest.SpanStub
	for _, s := range exp.GetSpans() {
		if s.Name == "prometheus.query" {
			query = &s
		}
	}
	require.NotNil(t, query, "the range query emits a prometheus.query span")
	backend, ok := spanAttr(t, *query, "kube_state_graph.backend")
	require.True(t, ok)
	assert.Equal(t, "zone-b", backend)
	count, ok := intSpanAttr(*query, "kube_state_graph.result_series_count")
	require.True(t, ok, "the span carries the series count")
	assert.Equal(t, int64(1), count)
}

func intSpanAttr(s tracetest.SpanStub, key string) (int64, bool) {
	for _, kv := range s.Attributes {
		if string(kv.Key) == key {
			return kv.Value.AsInt64(), true
		}
	}
	return 0, false
}
