package build

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/cytoscape"
	"github.com/akira-core/kube-state-graph/pkg/graph"
	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// projectedLabels matches a query that asks for its readers' labels only.
var projectedLabels = regexp.MustCompile(`^(?:group|max) by \(([^)]*)\)`)

// projectionEstate is one estate whose projected families carry every label
// kube-state-metrics and a scrape job give them, each unread one with two
// values, so a reader that uses one of them builds a different graph from the
// projected rows. Every row carries `zone-a` / `prod` under the default keys and
// `zone-b` / `stage` under topology_zone / stage; strip removes labels from a
// row (by its index in its family).
func projectionEstate(strip func(row int, m model.Metric)) map[promql.Query]model.Vector {
	fx := map[promql.Query]model.Vector{}
	add := func(q promql.Query, value float64, pairs ...string) {
		m := model.Metric{
			model.MetricNameLabel: model.LabelValue(q),
			"cluster":             "c1", "az": "zone-a", "env": "prod",
			"topology_zone": "zone-b", "stage": "stage-b", "namespace": "shop",
		}
		for i := 0; i+1 < len(pairs); i += 2 {
			m[model.LabelName(pairs[i])] = model.LabelValue(pairs[i+1])
		}
		if strip != nil {
			strip(len(fx[q]), m)
		}
		fx[q] = append(fx[q], &model.Sample{Metric: m, Value: model.SampleValue(value), Timestamp: 1000})
	}
	// twice adds a row as two series that differ in every label no reader uses.
	twice := func(q promql.Query, unread []string, pairs ...string) {
		for i := range 2 {
			row := slices.Clone(pairs)
			for _, l := range append(unread, "instance", "job", "service", "endpoint", "prometheus") {
				row = append(row, l, fmt.Sprintf("%s-%d", l, i))
			}
			add(q, 1, row...)
		}
	}

	podInfo := []string{"host_ip", "created_by_kind", "created_by_name", "priority_class", "host_network"}
	owner := []string{"uid"}
	container := []string{"uid", "image_spec", "image_id", "container_id"}
	pod := func(name, node, ip, kind, controller string) {
		twice(promql.QPodInfo, podInfo, "pod", name, "uid", "uid-"+name, "node", node, "pod_ip", ip)
		// Before the pod was scheduled it had neither node nor address.
		twice(promql.QPodInfo, podInfo, "pod", name, "uid", "uid-"+name)
		twice(promql.QPodOwner, owner, "pod", name, "owner_kind", kind, "owner_name", controller, "owner_is_controller", "true")
		twice(promql.QPodOwner, owner, "pod", name, "owner_kind", "Aaa", "owner_name", "not-a-controller", "owner_is_controller", "false")
	}
	pod("web-1", "worker-1", "10.0.0.1", "ReplicaSet", "web-rs")
	pod("bare-1", "worker-2", "10.0.0.2", "ReplicaSet", "bare-rs")
	pod("nightly-1", "worker-1", "10.0.0.3", "Job", "nightly-29")
	pod("import-1", "worker-2", "10.0.0.4", "Job", "import")
	// A recreated pod: the larger UID is current.
	twice(promql.QPodInfo, podInfo, "pod", "web-1", "uid", "uid-aaa", "node", "worker-9", "pod_ip", "10.0.0.9")

	for _, node := range []string{"worker-1", "worker-2"} {
		add(promql.QNodeInfo, 1, "node", node)
	}
	twice(promql.QReplicaSetOwner, []string{"owner_is_controller"}, "replicaset", "web-rs", "owner_kind", "Deployment", "owner_name", "web")
	twice(promql.QReplicaSetOwner, []string{"owner_is_controller"}, "replicaset", "bare-rs", "owner_kind", "Rollout", "owner_name", "bare")
	twice(promql.QJobOwner, nil, "job_name", "nightly-29", "owner_kind", "CronJob", "owner_name", "nightly", "owner_is_controller", "true")

	for i, app := range []struct {
		label, annotation promql.Query
		nameLabel, name   string
	}{
		{promql.QReplicaSetLabels, promql.QReplicaSetAnnotations, "replicaset", "bare-rs"},
		{promql.QJobLabels, promql.QJobAnnotations, "job_name", "import"},
		{promql.QDeploymentLabels, promql.QDeploymentAnnotations, "deployment", "web"},
		{promql.QCronJobLabels, promql.QCronJobAnnotations, "cronjob", "nightly"},
	} {
		value := fmt.Sprintf("app-%d", i)
		twice(app.label, []string{"label_app", "label_app_kubernetes_io_name"}, app.nameLabel, app.name, promql.InstanceLabel, value)
		twice(app.annotation, []string{"annotation_owner"}, app.nameLabel, app.name, promql.TrackingIDLabel, value+":g/K:shop/x")
	}

	// app:2 replaced app:1, whose second copy carries the greater value of the two.
	for i, row := range []struct {
		image string
		seen  float64
	}{{"app:1", 300}, {"app:2", 100}, {"app:2", 500}} {
		id := fmt.Sprintf("id-%d", i)
		add(promql.QPodContainerInfo, row.seen, "pod", "web-1", "container", "app", "image", row.image,
			"uid", id, "image_spec", id, "image_id", id, "container_id", id)
	}
	twice(promql.QPodContainerInfo, container, "pod", "web-1", "container", "sidecar", "image", "proxy:1")

	add(promql.QServiceInfo, 1, "service", "web", "cluster_ip", "10.96.0.1")
	add(promql.QEndpointSliceLabels, 1, "endpointslice", "web-abc", "label_kubernetes_io_service_name", "web")
	slice := []string{"address", "hostname", "ready", "serving", "terminating", "endpoint_nodename", "endpoint_zone", "addresstype"}
	twice(promql.QEndpointSliceEndpoints, slice, "endpointslice", "web-abc",
		"targetref_kind", "Pod", "targetref_namespace", "shop", "targetref_name", "web-1")
	// Two endpoints that are no pod of the service: another kind, and a
	// namesake in another namespace.
	twice(promql.QEndpointSliceEndpoints, slice, "endpointslice", "web-abc",
		"targetref_kind", "Node", "targetref_namespace", "shop", "targetref_name", "bare-1")
	twice(promql.QEndpointSliceEndpoints, slice, "endpointslice", "web-abc",
		"targetref_kind", "Pod", "targetref_namespace", "other", "targetref_name", "import-1")

	add(promql.QServiceGraphTotal, 1, "client", "nightly", "client_k8s_pod_uid", "uid-nightly-1",
		"server", "http://web.shop.svc.cluster.local:8080")
	return fx
}

// projectedBody is the unpruned body of one /v1/graph build over q.
func projectedBody(t *testing.T, q promql.Querier, opts Options) string {
	t.Helper()
	g, err := New(q, opts, nil, nil).Build(t.Context(), time.Hour, time.Unix(1_000, 0), promql.Selector{})
	require.NoError(t, err)
	raw, err := json.Marshal(cytoscape.Serialise(g, graph.Project(g, graph.NewScope(nil, nil, true))))
	require.NoError(t, err)
	return string(raw)
}

// The projection drops labels, never facts: over an estate whose rows carry
// labels no reader uses, a build from the projected answers equals a build from
// the whole series. A reader that starts to use a label its entry in
// promql.readerLabels lacks fails here.
func TestBuild_ProjectedReadsBuildTheSameGraph(t *testing.T) {
	t.Parallel()
	without := func(labels ...model.LabelName) func(int, model.Metric) {
		// Every third row, so one object's rows disagree and one raw cluster
		// name has rows with and without the pair.
		return func(row int, m model.Metric) {
			if row%3 == 0 {
				for _, l := range labels {
					delete(m, l)
				}
			}
		}
	}
	estates := map[string]func(int, model.Metric){
		"whole":              nil,
		"missing cluster":    without("cluster"),
		"missing az":         without("az", "topology_zone"),
		"missing env":        without("env", "stage"),
		"missing pair":       without("az", "env", "topology_zone", "stage"),
		"no identity at all": without("cluster", "az", "env", "topology_zone", "stage"),
		"no pair anywhere": func(_ int, m model.Metric) {
			delete(m, "az")
			delete(m, "env")
		},
		"two zones": func(row int, m model.Metric) {
			if row%2 == 0 {
				m["az"], m["topology_zone"] = "zone-z", "zone-z"
			}
		},
		"empty labels": func(_ int, m model.Metric) {
			for _, l := range []model.LabelName{"owner_is_controller", "targetref_kind", "targetref_namespace", "image", "node"} {
				if _, ok := m[l]; !ok {
					m[l] = ""
				}
			}
		},
	}
	keys := map[string]promql.LabelKeys{
		"default keys":                    {},
		"configured keys":                 {AZ: "topology_zone", Env: "stage"},
		"a key that is a projected label": {AZ: "namespace", Env: "stage"},
		"a key that is a reader label":    {AZ: "pod", Env: "node"},
	}
	for estate, strip := range estates {
		for name, k := range keys {
			t.Run(estate+"/"+name, func(t *testing.T) {
				t.Parallel()
				forEachSource(t, func(t *testing.T, source ApplicationSource) {
					opts := Options{LabelKeys: k, ApplicationSource: source}
					whole := promqlfake.New(projectionEstate(strip))
					whole.WholeSeries = true
					assert.JSONEq(t, projectedBody(t, whole, opts), projectedBody(t, promqlfake.New(projectionEstate(strip)), opts))
				})
			})
		}
	}
}

// unlisted answers query as if its projection did not list label.
type unlisted struct {
	promql.Querier
	name, label string
}

func (w unlisted) Instant(ctx context.Context, name, query string, ts time.Time) (model.Vector, error) {
	if name == w.name {
		m := projectedLabels.FindStringSubmatchIndex(query)
		kept := slices.DeleteFunc(strings.Split(query[m[2]:m[3]], ","), func(l string) bool { return l == w.label })
		query = query[:m[2]] + strings.Join(kept, ",") + query[m[3]:]
	}
	return w.Querier.Instant(ctx, name, query, ts)
}

// Every projected label is one the build uses, which also shows that the
// estate above exercises each: leaving one out builds another graph.
func TestBuild_EveryProjectedLabelIsRead(t *testing.T) {
	t.Parallel()
	forEachSource(t, func(t *testing.T, source ApplicationSource) {
		opts := Options{ApplicationSource: source}
		// A second c1 elsewhere, so a row without its pair names no single
		// cluster and cannot adopt the identity of its namesakes.
		estate := projectionEstate(nil)
		estate[promql.QNodeInfo] = append(estate[promql.QNodeInfo], &model.Sample{
			Metric: model.Metric{"cluster": "c1", "az": "zone-z", "env": "test", "node": "worker-z"}, Value: 1,
		})
		base := promqlfake.New(estate)
		want := projectedBody(t, base, opts)

		projected := map[string][]string{}
		for _, issued := range base.Issued() {
			if m := projectedLabels.FindStringSubmatch(issued.Query); m != nil {
				projected[issued.Name] = strings.Split(m[1], ",")
			}
		}
		assert.Len(t, projected, 8, "six families and the source's ReplicaSet and Job ones")
		for _, name := range slices.Sorted(maps.Keys(projected)) {
			for _, label := range projected[name] {
				q := unlisted{promqlfake.New(estate), name, label}
				if projectedBody(t, q, opts) == want {
					t.Errorf("%s builds the same graph without %s", name, label)
				}
			}
		}
	})
}
