package build

import (
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/graph"
	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// ctrlLabel is one kube_<controller>_labels series; an empty value leaves the
// instance label off.
func ctrlLabel(nameLabel, ns, name, instance string) model.Sample {
	m := model.Metric{
		"cluster": "c", "namespace": model.LabelValue(ns),
		model.LabelName(nameLabel): model.LabelValue(name),
	}
	if instance != "" {
		m[promql.InstanceLabel] = model.LabelValue(instance)
	}
	return model.Sample{Metric: m}
}

func TestParseTopology_PodApplicationInstanceLabel(t *testing.T) {
	jobOwnedBy := func(job, cronJob string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "shop", "job_name": model.LabelValue(job),
			"owner_kind": "CronJob", "owner_name": model.LabelValue(cronJob), "owner_is_controller": "true",
		}}
	}
	cases := map[string]struct {
		kind, owner string
		v           topologyVectors
		want        string
	}{
		"label over annotation that sorts first": {"Deployment", "web", topologyVectors{
			DeploymentLabels:      sampleVec(ctrlLabel("deployment", "shop", "web", "web-prod")),
			DeploymentAnnotations: sampleVec(ctrlAnn("deployment", "shop", "web", "alpha:apps/Deployment:shop/web")),
		}, "web-prod"},
		"annotation where the label is empty": {"Deployment", "web", topologyVectors{
			DeploymentLabels:      sampleVec(ctrlLabel("deployment", "shop", "web", "")),
			DeploymentAnnotations: sampleVec(ctrlAnn("deployment", "shop", "web", "storefront:apps/Deployment:shop/web")),
		}, "storefront"},
		"label only": {"StatefulSet", "mongo", topologyVectors{
			StatefulSetLabels: sampleVec(ctrlLabel("statefulset", "shop", "mongo", "mongo")),
		}, "mongo"},
		"smallest of two label values, smallest last": {"Deployment", "web", topologyVectors{
			DeploymentLabels: sampleVec(
				ctrlLabel("deployment", "shop", "web", "zeta"),
				ctrlLabel("deployment", "shop", "web", "beta"),
			),
		}, "beta"},
		"smallest of two label values, smallest first": {"Deployment", "web", topologyVectors{
			DeploymentLabels: sampleVec(
				ctrlLabel("deployment", "shop", "web", "beta"),
				ctrlLabel("deployment", "shop", "web", "zeta"),
			),
		}, "beta"},
		"label value is not parsed": {"Deployment", "web", topologyVectors{
			DeploymentLabels: sampleVec(ctrlLabel("deployment", "shop", "web", "a:b")),
		}, "a:b"},
		"CronJob label through the Job": {"Job", "nightly-1", topologyVectors{
			JobOwner:      sampleVec(jobOwnedBy("nightly-1", "nightly")),
			CronJobLabels: sampleVec(ctrlLabel("cronjob", "shop", "nightly", "reports")),
		}, "reports"},
		"Job annotation over CronJob label": {"Job", "migrate-1", topologyVectors{
			JobOwner:       sampleVec(jobOwnedBy("migrate-1", "nightly")),
			JobAnnotations: sampleVec(ctrlAnn("job_name", "shop", "migrate-1", "migrations:batch/Job:shop/migrate-1")),
			CronJobLabels:  sampleVec(ctrlLabel("cronjob", "shop", "nightly", "reports")),
		}, "migrations"},
		"DaemonSet has no label source": {"DaemonSet", "fluentd", topologyVectors{
			DeploymentLabels:     sampleVec(ctrlLabel("deployment", "shop", "fluentd", "other")),
			DaemonSetAnnotations: sampleVec(ctrlAnn("daemonset", "shop", "fluentd", "logging:apps/DaemonSet:shop/fluentd")),
		}, "logging"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			v := tc.v
			v.Pod = sampleVec(appPod("shop", "p", "u1"))
			v.PodOwner = sampleVec(appOwner("shop", "p", tc.kind, tc.owner))

			tp := parseTopology(v, promql.LabelKeys{})
			require.Len(t, tp.Pods, 1)
			assert.Equal(t, tc.want, tp.Pods[0].Application())
			assert.Equal(t, &graph.Owner{Kind: tc.kind, Name: tc.owner}, tp.Pods[0].Owner(), "the source does not move the owner")
		})
	}
}

// The fixed `label_app_kubernetes_io_instance!=""` selector must drop only what
// the reader already discards, the missing-cluster tally included.
func TestResolveApplications_InstanceLabelPresenceIsOutputPreserving(t *testing.T) {
	setters := map[promql.Query]func(*topologyVectors, model.Vector){
		promql.QDeploymentLabels:  func(v *topologyVectors, vec model.Vector) { v.DeploymentLabels = vec },
		promql.QStatefulSetLabels: func(v *topologyVectors, vec model.Vector) { v.StatefulSetLabels = vec },
		promql.QCronJobLabels:     func(v *topologyVectors, vec model.Vector) { v.CronJobLabels = vec },
	}
	noCluster := func(s model.Sample) model.Sample {
		delete(s.Metric, "cluster")
		return s
	}

	require.Len(t, controllerLabelFamilies, len(setters))
	for _, f := range controllerLabelFamilies {
		t.Run(string(f.query), func(t *testing.T) {
			set, ok := setters[f.query]
			require.True(t, ok, "controllerLabelFamilies gained %s with no setter here", f.query)
			name := string(f.nameLabel)

			admitted := []model.Sample{
				ctrlLabel(name, "shop", "checkout", "checkout"),
				noCluster(ctrlLabel(name, "shop", "orphan", "orphan")),
			}
			excluded := []model.Sample{
				ctrlLabel(name, "shop", "empty", ""),
				noCluster(ctrlLabel(name, "shop", "ghost", "")),
			}

			var full, kept topologyVectors
			set(&full, sampleVec(append(append([]model.Sample{}, admitted...), excluded...)...))
			set(&kept, sampleVec(admitted...))

			mcFull, mcKept := newClusterResolver(promql.LabelKeys{}), newClusterResolver(promql.LabelKeys{})
			gotFull := resolveControllerApplications(full, mcFull)
			gotKept := resolveControllerApplications(kept, mcKept)

			require.Len(t, gotKept, 2)
			assert.Equal(t, gotKept, gotFull)
			assert.Equal(t, mcKept, mcFull, "unlabelled series must not reach mc.bucket")
		})
	}
}

func TestBuildStorage_AnnotationSourceReadsNoControllerLabels(t *testing.T) {
	roots := graph.StorageRoots{Kind: graph.StorageRootNode, Names: []string{"worker-1", "worker-2"}}
	for source, wantRead := range map[ApplicationSource]bool{
		"": true, ApplicationSourceLabel: true, ApplicationSourceAnnotation: false,
	} {
		t.Run(string(source), func(t *testing.T) {
			q := promqlfake.New(planEstate())
			_, err := New(q, Options{ApplicationSource: source}, nil, nil).
				BuildStorage(t.Context(), time.Minute, vlrEnd, promql.Selector{}, roots)
			require.NoError(t, err)
			issued := map[string]bool{}
			for _, is := range q.Issued() {
				issued[is.Name] = true
			}
			require.True(t, issued[string(promql.QStatefulSetAnnotations)], "sanity: the controller wave ran")
			assert.Equal(t, wantRead, issued[string(promql.QStatefulSetLabels)])
			assert.Equal(t, wantRead, issued[string(promql.QDeploymentLabels)])
		})
	}
}
