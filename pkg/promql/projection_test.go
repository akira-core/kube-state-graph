package promql

import (
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var projected = regexp.MustCompile(`^(?:group|max) by \([^)]*\) \((.*)\)$`)

// rangeRead is the range read under a projection, or the query itself when it
// has none, for tests about selectors.
func rangeRead(query string) string {
	if m := projected.FindStringSubmatch(query); m != nil {
		return m[1]
	}
	return query
}

// The label lists and functions a store is asked for, exactly.
func TestRender_ProjectsToReaderLabels(t *testing.T) {
	t.Parallel()
	const tracking, instance = "annotation_argocd_argoproj_io_tracking_id", "label_app_kubernetes_io_instance"
	want := map[Query]string{
		QPodInfo:                `group by (cluster,az,env,namespace,pod,uid,node,pod_ip) (last_over_time(kube_pod_info[1m]))`,
		QPodOwner:               `group by (cluster,az,env,namespace,pod,owner_kind,owner_name,owner_is_controller) (last_over_time(kube_pod_owner[1m]))`,
		QReplicaSetOwner:        `group by (cluster,az,env,namespace,replicaset,owner_kind,owner_name) (last_over_time(kube_replicaset_owner[1m]))`,
		QJobOwner:               `group by (cluster,az,env,namespace,job_name,owner_kind,owner_name,owner_is_controller) (last_over_time(kube_job_owner{owner_kind="CronJob",owner_is_controller="true"}[1m]))`,
		QEndpointSliceEndpoints: `group by (cluster,az,env,namespace,endpointslice,targetref_kind,targetref_namespace,targetref_name) (last_over_time(kube_endpointslice_endpoints[1m]))`,
		QReplicaSetLabels:       `group by (cluster,az,env,namespace,replicaset,` + instance + `) (last_over_time(kube_replicaset_labels{` + instance + `!=""}[1m]))`,
		QJobLabels:              `group by (cluster,az,env,namespace,job_name,` + instance + `) (last_over_time(kube_job_labels{` + instance + `!=""}[1m]))`,
		QReplicaSetAnnotations:  `group by (cluster,az,env,namespace,replicaset,` + tracking + `) (last_over_time(kube_replicaset_annotations{` + tracking + `!=""}[1m]))`,
		QJobAnnotations:         `group by (cluster,az,env,namespace,job_name,` + tracking + `) (last_over_time(kube_job_annotations{` + tracking + `!=""}[1m]))`,
		QPodContainerInfo:       `max by (cluster,az,env,namespace,pod,container,image) (tlast_over_time(kube_pod_container_info[1m]))`,
	}
	got := map[Query]string{}
	for q := range queryDims {
		if s := Render(q, time.Minute, LabelKeys{}, Selector{}); projected.MatchString(s) {
			got[q] = s
		}
	}
	assert.Equal(t, want, got)
	assert.Len(t, readerLabels, len(want), "every table entry is rendered")
}

func TestRender_ProjectionKeepsConfiguredKeys(t *testing.T) {
	t.Parallel()
	sel := Selector{AZ: []string{"a"}, Namespace: []string{"shop"}}
	assert.Equal(t,
		`group by (cluster,topology_zone,stage,namespace,pod,uid,node,pod_ip) (last_over_time(kube_pod_info{topology_zone="a",namespace="shop"}[1m]))`,
		Render(QPodInfo, time.Minute, LabelKeys{AZ: "topology_zone", Env: "stage"}, sel))
	assert.Equal(t,
		`group by (cluster,node,env,namespace,pod,uid,pod_ip) (last_over_time(kube_pod_info{node="a",namespace="shop"}[1m]))`,
		Render(QPodInfo, time.Minute, LabelKeys{AZ: "node"}, sel), "a key that is also a reader label is listed once")
}

// A read restricted to named objects returns whole series.
func TestRenderScoped_DoesNotProject(t *testing.T) {
	t.Parallel()
	for q := range readerLabels {
		if !slices.Contains(ReferenceScopedQueries, q) {
			continue
		}
		got, ok := RenderScoped(q, time.Minute, LabelKeys{}, Selector{}, []string{"a"})
		require.True(t, ok, q)
		assert.Regexp(t, `^last_over_time\(`, got)
	}
}

// Only the container family's value is a last-sample timestamp, so only there
// may a later backend replace the copy of the first.
func TestFanout_ContainerInfoKeepsTheLatestBackendsValue(t *testing.T) {
	t.Parallel()
	labels := map[string]string{"pod": "web-0", "container": "app", "image": "app:2"}
	for q, want := range map[Query]float64{QPodContainerInfo: 200, QPodInfo: 100} {
		stale, fresh := sample(string(q), labels, 100), sample(string(q), labels, 200)
		r := routerWithFakes(t, twoZoneTable(t), map[string]*fakeBackend{
			"zone-a": {vec: model.Vector{stale}}, "zone-b": {vec: model.Vector{fresh}},
		}, nil)
		got, err := r.QuerierFor(Selector{}).Instant(t.Context(), string(q), "q", time.Unix(0, 0))
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.InDelta(t, want, float64(got[0].Value), 0, q)
		assert.InDelta(t, 100.0, float64(stale.Value), 0, "cached samples are shared, so neither copy is written to")
	}
}
