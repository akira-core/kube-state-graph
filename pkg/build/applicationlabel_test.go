package build

import (
	"context"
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

// sourceSlots are the vectors of one source, keyed by the kind they describe.
type sourceSlots struct {
	identity          string
	label, annotation func(*topologyVectors) *model.Vector
}

var slotsByKind = map[string]sourceSlots{
	"Deployment": {"deployment",
		func(v *topologyVectors) *model.Vector { return &v.DeploymentLabels },
		func(v *topologyVectors) *model.Vector { return &v.DeploymentAnnotations }},
	"StatefulSet": {"statefulset",
		func(v *topologyVectors) *model.Vector { return &v.StatefulSetLabels },
		func(v *topologyVectors) *model.Vector { return &v.StatefulSetAnnotations }},
	"DaemonSet": {"daemonset",
		func(v *topologyVectors) *model.Vector { return &v.DaemonSetLabels },
		func(v *topologyVectors) *model.Vector { return &v.DaemonSetAnnotations }},
	"ReplicaSet": {"replicaset",
		func(v *topologyVectors) *model.Vector { return &v.ReplicaSetLabels },
		func(v *topologyVectors) *model.Vector { return &v.ReplicaSetAnnotations }},
	"Job": {"job_name",
		func(v *topologyVectors) *model.Vector { return &v.JobLabels },
		func(v *topologyVectors) *model.Vector { return &v.JobAnnotations }},
	"CronJob": {"cronjob",
		func(v *topologyVectors) *model.Vector { return &v.CronJobLabels },
		func(v *topologyVectors) *model.Vector { return &v.CronJobAnnotations }},
	"Service": {"service",
		func(v *topologyVectors) *model.Vector { return &v.ServiceLabels },
		func(v *topologyVectors) *model.Vector { return &v.ServiceAnnotations }},
	"PersistentVolumeClaim": {"persistentvolumeclaim",
		func(v *topologyVectors) *model.Vector { return &v.PVCLabels },
		func(v *topologyVectors) *model.Vector { return &v.PVCAnnotations }},
}

// parsedApplication parses v and returns the Application of the object the kind
// and name identify: a pod of that controller, the Service, or the claim.
func parsedApplication(t *testing.T, v topologyVectors, kind, name string) string {
	t.Helper()
	switch kind {
	case "Service":
		return parseTopology(v, promql.LabelKeys{}).ServiceApplications[serviceKey{"c", "shop", name}]
	case "PersistentVolumeClaim":
		v.PVC = sampleVec(model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "shop", "pod": "bare", "persistentvolumeclaim": model.LabelValue(name),
		}})
		v.Pod = sampleVec(appPod("shop", "bare", "u1"))
		tp := parseTopology(v, promql.LabelKeys{})
		require.Len(t, tp.PVCs, 1)
		return tp.PVCs[0].Application()
	default:
		v.Pod = sampleVec(appPod("shop", "p", "u1"))
		v.PodOwner = sampleVec(appOwner("shop", "p", kind, name))
		tp := parseTopology(v, promql.LabelKeys{})
		require.Len(t, tp.Pods, 1)
		assert.Equal(t, &graph.Owner{Kind: kind, Name: name}, tp.Pods[0].Owner(), "the source does not move the owner")
		return tp.Pods[0].Application()
	}
}

// Each source alone decides, for every kind, and nothing falls back to the other.
func TestParseTopology_SelectedSourceAloneDecides(t *testing.T) {
	require.Len(t, slotsByKind, 8)
	for kind, slots := range slotsByKind {
		t.Run(kind, func(t *testing.T) {
			label := sampleVec(ctrlLabel(slots.identity, "shop", "web", "from-label"))
			annotation := sampleVec(ctrlAnn(slots.identity, "shop", "web", "from-annotation:x/y:shop/web"))
			app := func(source ApplicationSource, label, annotation model.Vector) string {
				v := topologyVectors{ApplicationSource: source}
				*slots.label(&v), *slots.annotation(&v) = label, annotation
				return parsedApplication(t, v, kind, "web")
			}
			for _, source := range []ApplicationSource{"", ApplicationSourceLabel} {
				assert.Equal(t, "from-label", app(source, label, annotation))
				assert.Empty(t, app(source, nil, annotation), "no fallback to the annotation")
				assert.Empty(t, app(source, sampleVec(ctrlLabel(slots.identity, "shop", "web", "")), annotation), "an empty label is no label")
			}
			assert.Equal(t, "from-annotation", app(ApplicationSourceAnnotation, label, annotation))
			assert.Empty(t, app(ApplicationSourceAnnotation, label, nil), "no fallback to the label")
		})
	}
}

func TestParseTopology_InstanceLabelValue(t *testing.T) {
	for name, tc := range map[string]struct {
		values []string
		want   string
	}{
		"smallest of two, smallest last":  {[]string{"zeta", "beta"}, "beta"},
		"smallest of two, smallest first": {[]string{"beta", "zeta"}, "beta"},
		"not parsed":                      {[]string{"a:b"}, "a:b"},
	} {
		t.Run(name, func(t *testing.T) {
			for kind, slots := range slotsByKind {
				var rows []model.Sample
				for _, value := range tc.values {
					rows = append(rows, ctrlLabel(slots.identity, "shop", "web", value))
				}
				var v topologyVectors
				*slots.label(&v) = sampleVec(rows...)
				assert.Equal(t, tc.want, parsedApplication(t, v, kind, "web"), kind)
			}
		})
	}
}

// The Job → CronJob hop reads the selected source on both ends, and runs only
// when the Job has nothing in it.
func TestParseTopology_JobHopPerSource(t *testing.T) {
	v := func(source ApplicationSource) topologyVectors {
		return topologyVectors{
			ApplicationSource: source,
			JobOwner: sampleVec(model.Sample{Metric: model.Metric{
				"cluster": "c", "namespace": "shop", "job_name": "nightly-1",
				"owner_kind": "CronJob", "owner_name": "nightly", "owner_is_controller": "true",
			}}),
			CronJobLabels:      sampleVec(ctrlLabel("cronjob", "shop", "nightly", "cron-label")),
			CronJobAnnotations: sampleVec(ctrlAnn("cronjob", "shop", "nightly", "cron-annotation:x")),
		}
	}
	jobLabel := sampleVec(ctrlLabel("job_name", "shop", "nightly-1", "job-label"))
	jobAnnotation := sampleVec(ctrlAnn("job_name", "shop", "nightly-1", "job-annotation:x"))

	label := v(ApplicationSourceLabel)
	label.JobAnnotations = jobAnnotation
	assert.Equal(t, "cron-label", parsedApplication(t, label, "Job", "nightly-1"), "the Job's annotation is not its own value under label")
	label.JobLabels = jobLabel
	assert.Equal(t, "job-label", parsedApplication(t, label, "Job", "nightly-1"))

	annotation := v(ApplicationSourceAnnotation)
	annotation.JobLabels = jobLabel
	assert.Equal(t, "cron-annotation", parsedApplication(t, annotation, "Job", "nightly-1"))
	annotation.JobAnnotations = jobAnnotation
	assert.Equal(t, "job-annotation", parsedApplication(t, annotation, "Job", "nightly-1"))

	// A lost Job family cannot show that the Job has nothing of its own, and
	// the other source's Job family has no say.
	for source, lost := range map[ApplicationSource]promql.Query{
		ApplicationSourceLabel: promql.QJobLabels, ApplicationSourceAnnotation: promql.QJobAnnotations,
	} {
		degraded := v(source)
		degraded.Degraded = map[promql.Query]bool{lost: true}
		assert.Empty(t, parsedApplication(t, degraded, "Job", "nightly-1"), "%s", source)
	}
	other := v(ApplicationSourceLabel)
	other.Degraded = map[promql.Query]bool{promql.QJobAnnotations: true}
	assert.Equal(t, "cron-label", parsedApplication(t, other, "Job", "nightly-1"))
}

// Under the label source a claim with only a tracking-id has nothing of its own
// and inherits; with a label it does not.
func TestParseTopology_ClaimInheritancePerSource(t *testing.T) {
	v := topologyVectors{
		Pod:      sampleVec(appPod("shop", "p", "u1")),
		PodOwner: sampleVec(appOwner("shop", "p", "StatefulSet", "db")),
		PVC: sampleVec(model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "shop", "pod": "p", "persistentvolumeclaim": "data",
		}}),
		StatefulSetLabels: sampleVec(ctrlLabel("statefulset", "shop", "db", "db-app")),
		PVCAnnotations:    sampleVec(ctrlAnn("persistentvolumeclaim", "shop", "data", "claim-annotation:x")),
	}
	tp := parseTopology(v, promql.LabelKeys{})
	require.Len(t, tp.PVCs, 1)
	assert.Equal(t, "db-app", tp.PVCs[0].Application())

	v.PVCLabels = sampleVec(ctrlLabel("persistentvolumeclaim", "shop", "data", "claim-label"))
	tp = parseTopology(v, promql.LabelKeys{})
	assert.Equal(t, "claim-label", tp.PVCs[0].Application())
}

// A pod that lost its Application to a failed Job family is no candidate for
// inheritance: the claim takes another mounter's.
func TestParseTopology_ClaimInheritsFromTheMountersLeft(t *testing.T) {
	forEachSource(t, testParseTopology_ClaimInheritsFromTheMountersLeft)
}

func testParseTopology_ClaimInheritsFromTheMountersLeft(t *testing.T, source ApplicationSource) {
	mounts := func(pod string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "shop", "pod": model.LabelValue(pod), "persistentvolumeclaim": "data",
		}}
	}
	fams := source.families()
	v := topologyVectors{
		ApplicationSource: source,
		Pod:               sampleVec(appPod("shop", "job-0", "u1"), appPod("shop", "db-0", "u2")),
		PodOwner:          sampleVec(appOwner("shop", "job-0", "Job", "job"), appOwner("shop", "db-0", "StatefulSet", "db")),
		PVC:               sampleVec(mounts("job-0"), mounts("db-0")),
	}
	jobs, ok := fams.controller("Job")
	require.True(t, ok)
	statefulSets, ok := fams.controller("StatefulSet")
	require.True(t, ok)
	*jobs.slot(&v) = sampleVec(ctrlApp(source, "job_name", "shop", "job", "a"))
	*statefulSets.slot(&v) = sampleVec(ctrlApp(source, "statefulset", "shop", "db", "b"))
	tp := parseTopology(v, promql.LabelKeys{})
	require.Len(t, tp.PVCs, 1)
	assert.Equal(t, "a", tp.PVCs[0].Application())

	*jobs.slot(&v) = nil
	v.Degraded = map[promql.Query]bool{fams.jobQuery(): true}
	tp = parseTopology(v, promql.LabelKeys{})
	assert.Equal(t, "b", tp.PVCs[0].Application())
}

// The fixed `label_app_kubernetes_io_instance!=""` selector must drop only what
// the reader already discards, the missing-cluster tally included.
func TestResolveApplications_InstanceLabelPresenceIsOutputPreserving(t *testing.T) {
	noCluster := func(s model.Sample) model.Sample {
		delete(s.Metric, "cluster")
		return s
	}

	const src = ApplicationSourceLabel
	require.Len(t, src.families().all(), 8)
	for _, f := range src.families().all() {
		t.Run(string(f.query), func(t *testing.T) {
			set := func(v *topologyVectors, vec model.Vector) { *f.slot(v) = vec }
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
			type index struct {
				controllers map[controllerKey]string
				services    map[serviceKey]string
				claims      map[pvcKey]string
			}
			resolve := func(v topologyVectors, mc *clusterResolver) index {
				return index{
					resolveControllerApplications(src, v, mc),
					resolveServiceApplications(src, v, mc),
					resolvePVCApplications(src, v, mc),
				}
			}
			gotFull, gotKept := resolve(full, mcFull), resolve(kept, mcKept)

			require.Equal(t, 2, len(gotKept.controllers)+len(gotKept.services)+len(gotKept.claims))
			assert.Equal(t, gotKept, gotFull)
			assert.Equal(t, mcKept, mcFull, "unlabelled series must not reach mc.bucket")
		})
	}
}

// Every endpoint and lookup reads one source's families and none of the other's.
func TestSourcesAreExclusiveUpstream(t *testing.T) {
	nodes := graph.StorageRoots{Kind: graph.StorageRootNode, Names: []string{"worker-1", "worker-2"}}
	reads := map[string]func(context.Context, *promqlfake.Querier, Options) error{
		"graph": func(ctx context.Context, q *promqlfake.Querier, o Options) error {
			_, err := New(q, o, nil, nil).Build(ctx, time.Minute, vlrEnd, promql.Selector{})
			return err
		},
		"storage": func(ctx context.Context, q *promqlfake.Querier, o Options) error {
			_, err := New(q, o, nil, nil).BuildStorage(ctx, time.Minute, vlrEnd, promql.Selector{}, nodes)
			return err
		},
		"storage hub": func(ctx context.Context, q *promqlfake.Querier, o Options) error {
			_, err := New(q, o, nil, nil).BuildStorage(ctx, time.Minute, vlrEnd, vlrSel, vlrScope(t, graph.StorageRootAggr, []string{"aggr1"}).Roots)
			return err
		},
		"storage claim": func(ctx context.Context, q *promqlfake.Querier, o Options) error {
			_, err := New(q, o, nil, nil).BuildStorage(ctx, time.Minute, vlrEnd, vlrSel, vlrScope(t, graph.StorageRootPVC, []string{"shop/orders-data"}).Roots)
			return err
		},
		"storage application": func(ctx context.Context, q *promqlfake.Querier, o Options) error {
			_, err := New(q, o, nil, nil).BuildStorage(ctx, time.Minute, vlrEnd, vlrSel, vlrScope(t, graph.StorageRootApplication, []string{"beta", "redis-label"}).Roots)
			return err
		},
		"k8s": func(ctx context.Context, q *promqlfake.Querier, o Options) error {
			_, err := New(q, o, nil, nil).BuildK8s(ctx, time.Minute, vlrEnd, promql.Selector{}, nodes)
			return err
		},
	}
	for name, read := range reads {
		for _, source := range []ApplicationSource{"", ApplicationSourceLabel, ApplicationSourceAnnotation} {
			t.Run(name+"/"+string(source), func(t *testing.T) {
				q := promqlfake.New(planEstate())
				require.NoError(t, read(t.Context(), q, Options{ApplicationSource: source}))
				issued := issuedNames(q)
				var own int
				for _, f := range source.families().all() {
					own += issued[string(f.query)]
				}
				assert.Positive(t, own, "sanity: the selected source was read")
				for _, f := range source.other().families().all() {
					assert.Zero(t, issued[string(f.query)], string(f.query))
				}
			})
		}
	}
}
