package kubegraph_test

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/cytoscape"
	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/internal/testlog"
	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// endpointParams is one valid request per endpoint over namespaceEstate, drawn
// with at least one node.
func endpointParams() map[kubegraph.Endpoint]url.Values {
	window := func(extra url.Values) url.Values {
		v := url.Values{"start": {"1700000000"}, "end": {"1700003600"}}
		for name, values := range extra {
			v[name] = values
		}
		return v
	}
	return map[kubegraph.Endpoint]url.Values{
		kubegraph.EndpointGraph:        window(url.Values{"prune": {"false"}}),
		kubegraph.EndpointStorageGraph: window(url.Values{"az": {"zone-a"}, "env": {"prod"}, "aggr": {"aggr1"}}),
		kubegraph.EndpointK8sGraph:     window(url.Values{"cluster": {"c1"}, "az": {"zone-a"}, "env": {"prod"}, "node": {"worker-1"}}),
	}
}

func TestBuildResult_BodyIsTheFromValuesBody(t *testing.T) {
	type fromValues = func(*kubegraph.Engine, context.Context, url.Values) (cytoscape.Body, error)
	methods := map[kubegraph.Endpoint]fromValues{
		kubegraph.EndpointGraph:        (*kubegraph.Engine).BuildFromValues,
		kubegraph.EndpointStorageGraph: (*kubegraph.Engine).BuildStorageFromValues,
		kubegraph.EndpointK8sGraph:     (*kubegraph.Engine).BuildK8sFromValues,
	}
	for ep, v := range endpointParams() {
		t.Run(string(ep), func(t *testing.T) {
			eng := kubegraph.New(promqlfake.New(namespaceEstate()), kubegraph.Options{})
			res, err := eng.BuildResult(t.Context(), ep, v)
			require.NoError(t, err)
			require.NotEmpty(t, res.Body.Elements.Nodes, "a vacuous body would prove nothing")
			assert.Nil(t, res.DegradedInputs)

			body, err := methods[ep](eng, t.Context(), v)
			require.NoError(t, err)
			assert.Equal(t, res.Body, body)
		})
	}
}

// Spec: "Window is the aligned one", and the graph is built at that instant.
func TestBuildResult_ReturnsTheAlignedWindow(t *testing.T) {
	start, end := time.Unix(1700000000, 0).UTC(), time.Unix(1700003562, 0).UTC() // end is 12 s past the grid
	for ep, v := range endpointParams() {
		for name, tc := range map[string]struct {
			align time.Duration
			shift time.Duration
		}{
			"default grid":       {align: 0, shift: 12 * time.Second},
			"alignment disabled": {align: -1, shift: 0},
		} {
			t.Run(string(ep)+"/"+name, func(t *testing.T) {
				v.Set("start", start.Format(time.RFC3339))
				v.Set("end", end.Format(time.RFC3339))
				q := &countingQuerier{}
				res, err := kubegraph.New(q, kubegraph.Options{EndAlign: tc.align}).BuildResult(t.Context(), ep, v)
				require.NoError(t, err)
				assert.Equal(t, start.Add(-tc.shift), res.Start)
				assert.Equal(t, end.Add(-tc.shift), res.End)
				_, instants := q.snapshot()
				assert.Equal(t, map[time.Time]bool{res.End: true}, instants)
			})
		}
	}
}

func TestBuildResult_CarriesDegradedInputs(t *testing.T) {
	testlog.Capture(t)
	for ep, v := range endpointParams() {
		t.Run(string(ep), func(t *testing.T) {
			q := promqlfake.New(namespaceEstate())
			q.Fail = func(name, _ string) error {
				if name == string(promql.QAlerts) {
					return errors.New("alert store down")
				}
				return nil
			}
			res, err := kubegraph.New(q, kubegraph.Options{}).BuildResult(t.Context(), ep, v)
			require.NoError(t, err)
			assert.Equal(t, []string{"ALERTS"}, res.DegradedInputs)
			assert.NotEmpty(t, res.Body.Elements.Nodes)
		})
	}
}

// Spec: "Invalid parameters" and "Unknown endpoint", for the call that builds
// and the one that only names the request.
func TestBuildResult_RejectedRequestIssuesNoQuery(t *testing.T) {
	noAZ := endpointParams()[kubegraph.EndpointStorageGraph]
	noAZ.Del("az")
	noCluster := endpointParams()[kubegraph.EndpointK8sGraph]
	noCluster.Del("cluster")
	cases := map[string]struct {
		ep     kubegraph.Endpoint
		v      url.Values
		reason string // empty: not a *ParseError
	}{
		"graph without a window":        {kubegraph.EndpointGraph, url.Values{}, "missing_start"},
		"storage graph without az":      {kubegraph.EndpointStorageGraph, noAZ, "missing_az"},
		"k8s graph without a cluster":   {kubegraph.EndpointK8sGraph, noCluster, "missing_cluster"},
		"an endpoint nobody knows":      {"clusters", endpointParams()[kubegraph.EndpointGraph], ""},
		"the zero endpoint":             {"", endpointParams()[kubegraph.EndpointGraph], ""},
		"a route instead of its suffix": {"/v1/graph", endpointParams()[kubegraph.EndpointGraph], ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			q := promqlfake.New(namespaceEstate())
			eng := kubegraph.New(q, kubegraph.Options{})
			res, buildErr := eng.BuildResult(t.Context(), tc.ep, tc.v)
			key, keyErr := eng.CacheKey(tc.ep, tc.v)

			require.Error(t, buildErr)
			require.Error(t, keyErr)
			assert.Equal(t, buildErr, keyErr)
			assert.Zero(t, res)
			assert.Empty(t, key)
			assert.Empty(t, q.Issued())
			pe, ok := errors.AsType[*kubegraph.ParseError](buildErr)
			require.Equal(t, tc.reason != "", ok)
			if ok {
				assert.Equal(t, tc.reason, pe.Reason)
			}
		})
	}
}

// A result is never handed out for a build whose context ended, also when every
// query was a cache hit.
func TestBuildResult_EndedContextIsAnError(t *testing.T) {
	testlog.Capture(t)
	for ep, v := range endpointParams() {
		t.Run(string(ep), func(t *testing.T) {
			eng := kubegraph.New(promqlfake.New(namespaceEstate()), kubegraph.Options{})
			_, err := eng.BuildResult(t.Context(), ep, v)
			require.NoError(t, err)

			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			res, err := eng.BuildResult(ctx, ep, v)
			require.Error(t, err)
			assert.Equal(t, build.ReasonCanceled, build.AsReason(err))
			assert.Zero(t, res)
		})
	}
}
