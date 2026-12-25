package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
