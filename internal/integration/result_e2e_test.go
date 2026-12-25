package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// TestBuildResultIsStorable builds one estate twice per endpoint against a real
// store, each time on an engine with no query-result cache, so both builds read
// upstream. What an embedder keys and stores has to hold there: one key, one
// byte sequence, nothing degraded, and the bytes the server sends.
//
// The estate lives a day before fixedNow: the suite shares one store, and its
// unfiltered builds would otherwise draw these connected pods too.
func (s *GraphSuite) TestBuildResultIsStorable() {
	disc := s.T().Name()
	at := fixedNow.Add(-24 * time.Hour)
	t0, t1 := at.Add(-4*time.Minute).UnixMilli(), at.UnixMilli()
	s.IngestExpFmt(fmt.Sprintf(`
kube_pod_info{cluster="rs1",namespace="rsshop",pod="rs-web-0",uid="uid-rs-web-0",node="rs-worker-1",az="zone-rs",env="prod",test=%[1]q} 1 %[2]d
kube_pod_info{cluster="rs1",namespace="rsshop",pod="rs-api-0",uid="uid-rs-api-0",node="rs-worker-1",az="zone-rs",env="prod",test=%[1]q} 1 %[2]d
kube_node_info{cluster="rs1",node="rs-worker-1",az="zone-rs",env="prod",test=%[1]q} 1 %[2]d
kube_persistentvolumeclaim_info{cluster="rs1",namespace="rsshop",persistentvolumeclaim="rs-data",storageclass="netapp-nas",volumename="pvc-rs-data",az="zone-rs",env="prod",test=%[1]q} 1 %[2]d
kube_pod_spec_volumes_persistentvolumeclaims_info{cluster="rs1",namespace="rsshop",pod="rs-web-0",persistentvolumeclaim="rs-data",volume="data",az="zone-rs",env="prod",test=%[1]q} 1 %[2]d
volume_labels{az="zone-rs",env="prod",cluster="ontap-rs",node="rs-ctl-01",aggr="rs-aggr1",svm="rs_svm",volume="trident_pvc_rs_data",test=%[1]q} 1 %[2]d
qos_read_ops{az="zone-rs",env="prod",cluster="ontap-rs",svm="rs_svm",volume="trident_pvc_rs_data",test=%[1]q} 300 %[2]d
traces_service_graph_request_total{client="rs-web-0",server="rs-api-0",client_k8s_pod_uid="uid-rs-web-0",server_k8s_pod_uid="uid-rs-api-0",connection_type="virtual_node",cluster="rs1",az="zone-rs",env="prod",test=%[1]q} 0 %[3]d
traces_service_graph_request_total{client="rs-web-0",server="rs-api-0",client_k8s_pod_uid="uid-rs-web-0",server_k8s_pod_uid="uid-rs-api-0",connection_type="virtual_node",cluster="rs1",az="zone-rs",env="prod",test=%[1]q} 100 %[2]d
ALERTS{alertname="RsPodWarning",alertstate="firing",severity="warning",cluster="rs1",namespace="rsshop",pod="rs-web-0",az="zone-rs",env="prod",test=%[1]q} 1 %[2]d
`, disc, t1, t0))
	s.Require().True(
		s.WaitForSeries(`volume_labels{volume="trident_pvc_rs_data",test=`+strconv.Quote(disc)+`}`, at, 30*time.Second),
		"VM did not observe the result estate")

	srv := s.StartAPIServer(nil)
	scope := func(q url.Values) {
		q.Set("start", strconv.FormatInt(at.Add(-5*time.Minute).Unix(), 10))
		q.Set("end", strconv.FormatInt(at.Unix(), 10))
		q.Set("az", "zone-rs")
		q.Set("env", "prod")
	}
	for ep, target := range map[kubegraph.Endpoint]string{
		kubegraph.EndpointGraph:        s.graphURL(srv.URL, scope),
		kubegraph.EndpointStorageGraph: s.storageGraphURL(srv.URL, func(q url.Values) { scope(q); q.Set("aggr", "rs-aggr1") }),
		kubegraph.EndpointK8sGraph:     s.k8sGraphURL(srv.URL, func(q url.Values) { scope(q); q.Set("cluster", "rs1"); q.Set("node", "rs-worker-1") }),
	} {
		s.Run(string(ep), func() {
			u, err := url.Parse(target)
			s.Require().NoError(err)
			build := func() (string, string) {
				client, err := promql.New(s.VMURL(), nil)
				s.Require().NoError(err)
				eng := kubegraph.New(client, kubegraph.Options{QueryCacheMaxSeries: -1})
				key, err := eng.CacheKey(ep, u.Query())
				s.Require().NoError(err)
				res, err := eng.BuildResult(s.T().Context(), ep, u.Query())
				s.Require().NoError(err)
				s.Empty(res.DegradedInputs)
				s.NotEmpty(res.Body.Elements.Edges, "a vacuous body would prove nothing")
				body, err := json.Marshal(res.Body)
				s.Require().NoError(err)
				return key, string(body)
			}
			key1, body1 := build()
			key2, body2 := build()
			s.Equal(key1, key2)
			s.Equal(body1, body2)

			resp := s.httpGet(target)
			defer func() { _ = resp.Body.Close() }()
			s.Require().Equal(http.StatusOK, resp.StatusCode)
			served, err := io.ReadAll(resp.Body)
			s.Require().NoError(err)
			s.Equal(string(served), body1)
		})
	}
}
