package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/internal/config"
	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
)

// Spec: "Same body as the endpoint". The in-process call and the HTTP route,
// both at their default alignment, give byte-identical bodies, so a body cached
// by an embedder is one the server could have served.
func TestBuildResult_MatchesTheHTTPBody(t *testing.T) {
	const window = "start=1700000012&end=1700003612&az=zone-a&env=prod"
	fixtures := k8sFixtures()
	fixtures["volume_labels{"] = vec(map[string]string{
		"volume": "trident_pvc_1", "cluster": "ontap", "node": "n1", "aggr": "aggr1", "svm": "svm0",
	})
	for ep, query := range map[kubegraph.Endpoint]string{
		kubegraph.EndpointGraph:        window + "&prune=false",
		kubegraph.EndpointStorageGraph: window + "&aggr=aggr1",
		kubegraph.EndpointK8sGraph:     window + "&cluster=c1&node=worker-1",
	} {
		t.Run(string(ep), func(t *testing.T) {
			q := newMockQuerier(t, fixtures)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/"+string(ep)+"?"+query, nil)
			rec := httptest.NewRecorder()
			newServerWithMocks(t, q, nil).Handler().ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code)

			res, err := kubegraph.New(q, kubegraph.Options{}).BuildResult(t.Context(), ep, req.URL.Query())
			require.NoError(t, err)
			require.NotEmpty(t, res.Body.Elements.Nodes, "a vacuous body would prove nothing")
			body, err := json.Marshal(res.Body)
			require.NoError(t, err)
			assert.Equal(t, rec.Body.String(), string(body))
		})
	}
}

// The node detail route and the engine method, both at their default alignment,
// ask the same queries at the same instant and give byte-identical bodies, under
// either Application source.
func TestNodeDetail_MatchesTheHTTPBody(t *testing.T) {
	// Off the grid, so both must align the window the same way.
	params := nodeDetailQuery(url.Values{"start": {"1700000012"}, "end": {"1700003612"}})

	for _, tc := range []struct {
		source  build.ApplicationSource
		queries int
		app     string
	}{
		// Thirteen reads of figures, pods and missing steps, and the controller reads by name:
		// two of owners and four of the selected source.
		{build.ApplicationSourceLabel, 19, "batch-jobs"},
		{build.ApplicationSourceAnnotation, 19, "batch"},
	} {
		t.Run(string(tc.source), func(t *testing.T) {
			route := contendedNodeUpstream()
			server := nodeDetailServer(t, route, func(c *config.Config) { c.ApplicationSource = string(tc.source) })
			rec := serveNodeDetail(t, server, params)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			engine := contendedNodeUpstream()
			opts := kubegraph.Options{ApplicationSource: tc.source}
			res, err := kubegraph.NewRouted(newRouterOver(t, engine.querier(t)), opts).NodeDetailFromValues(t.Context(), params)
			require.NoError(t, err)
			require.NotEmpty(t, res.Pods, "a vacuous body would prove nothing")
			assert.Equal(t, tc.app, res.Pods[0].Application)
			body, err := json.Marshal(res)
			require.NoError(t, err)
			assert.Equal(t, rec.Body.String(), string(body))
			assert.Len(t, route.queries(), tc.queries)
			assert.ElementsMatch(t, engine.queries(), route.queries())
		})
	}
}
