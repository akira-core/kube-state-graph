package integration

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/akira-core/kube-state-graph/internal/config"
	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/cytoscape"
	"github.com/akira-core/kube-state-graph/pkg/nodedetail"
)

// applicationSourceSuite serves every endpoint that reports a pod's ArgoCD
// Application over one estate in which the controllers' instance label and
// tracking-id annotation disagree. It owns its container so that no other
// suite's controllers meet these.
type applicationSourceSuite struct{ VMSuite }

func TestApplicationSource(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(applicationSourceSuite))
}

const appNode = "lbl-worker"

// appWant is each pod's Application under one source; "" is none.
var appWant = map[build.ApplicationSource]map[string]string{
	build.ApplicationSourceLabel: {
		"web-7d9-x": "web-label", "db-0": "db-label", "nightly-29-x": "nightly-label", "agent-x": "agent-label",
	},
	build.ApplicationSourceAnnotation: {
		"web-7d9-x": "web-ann", "db-0": "", "nightly-29-x": "", "agent-x": "agent-ann",
	},
}

func (s *applicationSourceSuite) SetupSuite() {
	s.VMSuite.SetupSuite()

	var out strings.Builder
	const scope = `az="zone-a",env="prod",cluster="c1"`
	at := func(metric, labels string, value float64, offset time.Duration) {
		fmt.Fprintf(&out, "%s{%s,%s} %g %d\n", metric, scope, labels, value, fixedNow.Add(offset).UnixMilli())
	}
	for o := -15 * time.Minute; o <= 0; o += 30 * time.Second {
		gauge := func(metric, labels string) { at(metric, labels, 1, o) }
		// Counters and working sets, so that the node detail has usage to report.
		seconds := 1000 + (o + 15*time.Minute).Seconds()
		at("container_cpu_usage_seconds_total", `node="`+appNode+`",id="/"`, 2*seconds, o)
		at("container_memory_working_set_bytes", `node="`+appNode+`",id="/"`, 1<<30, o)

		for _, p := range []struct{ pod, kind, owner string }{
			{"web-7d9-x", "ReplicaSet", "web-7d9"},
			{"db-0", "StatefulSet", "db"},
			{"nightly-29-x", "Job", "nightly-29"},
			{"agent-x", "DaemonSet", "agent"},
		} {
			labels := `namespace="lbl",pod="` + p.pod + `"`
			gauge("kube_pod_info", labels+`,uid="uid-`+p.pod+`",node="`+appNode+
				`",created_by_kind="`+p.kind+`",created_by_name="`+p.owner+`"`)
			gauge("kube_pod_owner", labels+`,owner_kind="`+p.kind+`",owner_name="`+p.owner+`",owner_is_controller="true"`)
			usage := `node="` + appNode + `",` + labels + `,container="app",image="i"`
			at("container_cpu_usage_seconds_total", usage, 0.5*seconds, o)
			at("container_memory_working_set_bytes", usage, 1<<20, o)
		}
		gauge("kube_node_info", `node="`+appNode+`"`)
		gauge("kube_replicaset_owner", `namespace="lbl",replicaset="web-7d9",owner_kind="Deployment",owner_name="web",owner_is_controller="true"`)
		gauge("kube_job_owner", `namespace="lbl",job_name="nightly-29",owner_kind="CronJob",owner_name="nightly",owner_is_controller="true"`)

		gauge("kube_deployment_labels", `namespace="lbl",deployment="web",label_app_kubernetes_io_instance="web-label"`)
		gauge("kube_deployment_annotations", `namespace="lbl",deployment="web",annotation_argocd_argoproj_io_tracking_id="web-ann:apps/Deployment:lbl/web"`)
		gauge("kube_statefulset_labels", `namespace="lbl",statefulset="db",label_app_kubernetes_io_instance="db-label"`)
		gauge("kube_cronjob_labels", `namespace="lbl",cronjob="nightly",label_app_kubernetes_io_instance="nightly-label"`)
		gauge("kube_daemonset_annotations", `namespace="lbl",daemonset="agent",annotation_argocd_argoproj_io_tracking_id="agent-ann:apps/DaemonSet:lbl/agent"`)
		gauge("kube_pod_spec_volumes_persistentvolumeclaims_info", `namespace="lbl",pod="db-0",persistentvolumeclaim="data",volume="data"`)
		gauge("kube_persistentvolumeclaim_info", `namespace="lbl",persistentvolumeclaim="data",volumename="pvc-lbl"`)
		gauge("kube_persistentvolumeclaim_labels", `namespace="lbl",persistentvolumeclaim="data",label_app_kubernetes_io_instance="data-label"`)
		gauge("kube_persistentvolumeclaim_annotations", `namespace="lbl",persistentvolumeclaim="data",annotation_argocd_argoproj_io_tracking_id="data-ann:/PersistentVolumeClaim:lbl/data"`)
		gauge("kube_daemonset_labels", `namespace="lbl",daemonset="agent",label_app_kubernetes_io_instance="agent-label"`)
	}
	s.IngestExpFmt(out.String())
	for _, q := range []string{
		`kube_pod_info{pod="agent-x"}`,
		`kube_cronjob_labels{cronjob="nightly"}`,
		`kube_daemonset_labels{daemonset="agent"}`,
		`kube_persistentvolumeclaim_annotations{persistentvolumeclaim="data"}`,
		`container_cpu_usage_seconds_total{pod="agent-x"}`,
		`container_memory_working_set_bytes{id="/",node="` + appNode + `"}`,
	} {
		s.Require().True(s.WaitForSeries(q, fixedNow, 30*time.Second), "VM did not observe %s", q)
	}
}

func (s *applicationSourceSuite) server(source build.ApplicationSource) *httptest.Server {
	return s.StartAPIServer(func(cfg *config.Config) { cfg.ApplicationSource = string(source) })
}

func (s *applicationSourceSuite) body(target string, into any) {
	s.T().Helper()
	resp := s.httpGet(target)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	s.Require().NoError(err)
	s.Require().Equal(http.StatusOK, resp.StatusCode, string(raw))
	s.Require().NoError(json.Unmarshal(raw, into))
}

// pods maps each pod of a graph body to its Application.
func (s *applicationSourceSuite) pods(target string) map[string]string {
	s.T().Helper()
	return s.applications(target, "pod")
}

func (s *applicationSourceSuite) applications(target, nodeType string) map[string]string {
	s.T().Helper()
	var body cytoscape.Body
	s.body(target, &body)
	out := map[string]string{}
	for _, n := range body.Elements.Nodes {
		if n.Data.Type == nodeType {
			out[n.Data.Name] = n.Data.Application
		}
	}
	return out
}

func (s *applicationSourceSuite) TestEveryEndpoint() {
	for source, want := range appWant {
		s.Run(string(source), func() {
			api := s.server(source)

			s.Equal(want, s.pods(s.graphURL(api.URL, func(q url.Values) { q.Set("prune", "false") })), "graph")
			// A node= root draws no claimless pod, so the pods are named.
			s.Equal(want, s.pods(s.storageGraphURL(api.URL, func(q url.Values) {
				for pod := range want {
					q.Add("pod", "lbl/"+pod)
				}
			})), "storage-graph")
			s.Equal(want, s.pods(s.k8sGraphURL(api.URL, func(q url.Values) { q.Set("node", appNode) })), "k8s-graph")

			var detail nodedetail.Body
			s.body(api.URL+"/v1/node-detail?"+url.Values{
				"cluster": {"c1"}, "az": {"zone-a"}, "env": {"prod"}, "node": {appNode},
				"start": {strconv.FormatInt(fixedNow.Add(-5*time.Minute).Unix(), 10)},
				"end":   {strconv.FormatInt(fixedNow.Unix(), 10)},
			}.Encode(), &detail)
			got := map[string]string{}
			for _, p := range detail.Pods {
				got[p.Name] = p.Application
			}
			s.Equal(want, got, "node-detail")
			s.Empty(detail.FailedInputs)
		})
	}
}

// A claim's own label or annotation decides before its pod's Application, and
// only the selected source's is read.
func (s *applicationSourceSuite) TestClaimApplication() {
	for source, app := range map[build.ApplicationSource]string{
		build.ApplicationSourceLabel: "data-label", build.ApplicationSourceAnnotation: "data-ann",
	} {
		s.Run(string(source), func() {
			api := s.server(source)
			want := map[string]string{"data": app}
			s.Equal(want, s.applications(s.graphURL(api.URL, func(q url.Values) { q.Set("prune", "false") }), "pvc"), "graph")
			s.Equal(want, s.applications(s.k8sGraphURL(api.URL, func(q url.Values) { q.Set("node", appNode) }), "pvc"), "k8s-graph")
		})
	}
}

// An application= root finds its controllers by whichever source decides them,
// and keeps no pod whose Application is another.
func (s *applicationSourceSuite) TestStorageGraphApplicationRoot() {
	for source, roots := range map[build.ApplicationSource]map[string][]string{
		build.ApplicationSourceLabel: {
			"web-label": {"web-7d9-x"}, "db-label": {"db-0"}, "nightly-label": {"nightly-29-x"},
			"agent-label": {"agent-x"}, "web-ann": nil, "agent-ann": nil,
		},
		build.ApplicationSourceAnnotation: {
			"web-ann": {"web-7d9-x"}, "agent-ann": {"agent-x"}, "web-label": nil, "db-label": nil, "agent-label": nil,
		},
	} {
		s.Run(string(source), func() {
			api := s.server(source)
			for app, pods := range roots {
				want := map[string]string{}
				for _, pod := range pods {
					want[pod] = app
				}
				s.Equal(want, s.pods(s.storageGraphURL(api.URL, func(q url.Values) { q.Set("application", app) })), app)
			}
		})
	}
}
