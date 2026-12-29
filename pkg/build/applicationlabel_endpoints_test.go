package build

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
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

// labelledWeb is planEstate with Deployment shop/web labelled "web-prod", where
// its tracking-id says "storefront".
func labelledWeb() map[promql.Query]model.Vector {
	fx := planEstate()
	fx[promql.QDeploymentLabels] = slices.DeleteFunc(slices.Clone(fx[promql.QDeploymentLabels]),
		func(s *model.Sample) bool { return s.Metric["deployment"] == "web" })
	appendRows(fx, promql.QDeploymentLabels,
		planKSM("namespace", "shop", "deployment", "web", promql.InstanceLabel, "web-prod"))
	return fx
}

func issuedNames(q *promqlfake.Querier) map[string]int {
	out := map[string]int{}
	for _, is := range q.Issued() {
		out[is.Name]++
	}
	return out
}

func TestReadTopology_LabelLegHonoursCallerCancellation(t *testing.T) {
	for _, leg := range appQueries(ApplicationSourceLabel) {
		t.Run(string(leg), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			q := legQuerier(t, failingLegs(nil, errors.New("context canceled"), leg))

			_, err := readTopologyDefaults(ctx, ApplicationSourceLabel, q)
			require.Error(t, err)
		})
	}
}

// Only the selected source is counted: the other one's families are absent from
// the tally, not zero.
func TestReadTopology_OtherSourceIsAbsentFromTheTally(t *testing.T) {
	forEachSource(t, func(t *testing.T, source ApplicationSource) {
		tp, err := ReadTopology(t.Context(), promqlfake.New(planEstate()), time.Minute, vlrEnd,
			Options{ApplicationSource: source}, promql.Selector{})
		require.NoError(t, err)
		for _, q := range appQueries(source) {
			assert.Contains(t, tp.RawSeriesCount, string(q))
		}
		for _, q := range appQueries(source.other()) {
			assert.NotContains(t, tp.RawSeriesCount, string(q))
		}
	})
}

// A store without one source's families gives a body with no Application under
// that source, however much the other source says.
func TestBuild_StoreWithoutTheSourcesFamilies(t *testing.T) {
	forEachSource(t, func(t *testing.T, source ApplicationSource) {
		body := func(fx map[promql.Query]model.Vector) string {
			t.Helper()
			g, err := New(promqlfake.New(fx), Options{ApplicationSource: source}, nil, nil).
				Build(t.Context(), time.Minute, vlrEnd, promql.Selector{})
			require.NoError(t, err)
			assert.Empty(t, g.DegradedInputs)
			return planBodyJSON(t, cytoscape.Serialise(g, graph.Project(g, graph.NewScope(nil, nil, true))))
		}
		bare := planEstate()
		for _, q := range appQueries(source) {
			delete(bare, q)
		}
		require.Contains(t, body(planEstate()), `"application"`, "positive control")
		assert.NotContains(t, body(bare), `"application"`)
	})
}

// A source drops the other one's legs from a copy of the plan, never from the
// skip map every request shares.
func TestReadTopology_SourcesDoNotAffectEachOther(t *testing.T) {
	shared := maps.Clone(storageSkippedLegs)
	roots := graph.StorageRoots{Kind: graph.StorageRootNode, Names: []string{"worker-1"}}
	sharedK8s := maps.Clone(k8sSkippedLegs)
	plans := []topologyPlan{fullPlan, storagePlan(roots), k8sPlan(roots)}

	var wg sync.WaitGroup
	errs := make([]error, 24)
	for i := range errs {
		source := ApplicationSourceLabel
		if i%2 == 0 {
			source = ApplicationSourceAnnotation
		}
		plan := plans[(i/2)%len(plans)]
		wg.Go(func() {
			q := promqlfake.New(planEstate())
			_, err := readTopology(t.Context(), q, time.Minute, vlrEnd,
				Options{ApplicationSource: source}, promql.Selector{}, plan)
			errs[i] = err
			issued := issuedNames(q)
			assert.Positive(t, issued[string(appQuery(source, "StatefulSet"))], "%s", source)
			assert.Zero(t, issued[string(appQuery(source.other(), "StatefulSet"))], "%s", source)
		})
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, shared, storageSkippedLegs)
	assert.Equal(t, sharedK8s, k8sSkippedLegs)
	assert.Nil(t, fullPlan.skip)
}

// A Deployment whose label and annotation differ, under both application roots,
// against the full read.
func TestBuildStorage_ApplicationRootsWhenLabelAndAnnotationDiffer(t *testing.T) {
	end := vlrEnd
	build := func(t *testing.T, fx map[promql.Query]model.Vector, opts Options, root string) (scoped, full cytoscape.Body) {
		t.Helper()
		scope := vlrScope(t, graph.StorageRootApplication, []string{root})
		g, err := New(promqlfake.New(fx), opts, nil, nil).BuildStorage(t.Context(), time.Minute, end, vlrSel, scope.Roots)
		require.NoError(t, err)
		ref, err := New(promqlfake.New(fx), opts, nil, nil).buildStorage(t.Context(), time.Minute, end, vlrSel, fullPlan)
		require.NoError(t, err)
		scoped = cytoscape.Serialise(g, graph.ProjectStorage(g, scope))
		full = cytoscape.Serialise(ref, graph.ProjectStorage(ref, scope))
		stripContainers(&full)
		return scoped, full
	}
	webPods := func(body cytoscape.Body) map[string]string {
		out := map[string]string{}
		for _, n := range body.Elements.Nodes {
			if n.Data.ID == k8sCluster+"/uid-w0" {
				out[n.Data.ID] = n.Data.Application
			}
		}
		return out
	}

	t.Run("label root", func(t *testing.T) {
		scoped, full := build(t, labelledWeb(), Options{}, "web-prod")
		assert.JSONEq(t, planBodyJSON(t, full), planBodyJSON(t, scoped))
		assert.Equal(t, map[string]string{k8sCluster + "/uid-w0": "web-prod"}, webPods(scoped))
	})
	t.Run("the annotation names no root", func(t *testing.T) {
		scoped, full := build(t, labelledWeb(), Options{}, "storefront")
		assert.JSONEq(t, planBodyJSON(t, full), planBodyJSON(t, scoped))
		assert.Empty(t, webPods(scoped))

		// The same body as an estate whose Deployment web has no tracking-id,
		// and no recovery query about it.
		unannotated := labelledWeb()
		unannotated[promql.QDeploymentAnnotations] = slices.DeleteFunc(slices.Clone(unannotated[promql.QDeploymentAnnotations]),
			func(s *model.Sample) bool { return s.Metric["deployment"] == "web" })
		bare, _ := build(t, unannotated, Options{}, "storefront")
		assert.Equal(t, planBodyJSON(t, bare), planBodyJSON(t, scoped))
		q := promqlfake.New(labelledWeb())
		_, err := New(q, Options{}, nil, nil).BuildStorage(t.Context(), time.Minute, end, vlrSel,
			vlrScope(t, graph.StorageRootApplication, []string{"storefront"}).Roots)
		require.NoError(t, err)
		for _, is := range q.QueriesFor(promql.QReplicaSetOwner) {
			assert.NotContains(t, is, `owner_name="web"`)
		}
	})
	t.Run("annotation source", func(t *testing.T) {
		opts := Options{ApplicationSource: ApplicationSourceAnnotation}
		scoped, full := build(t, labelledWeb(), opts, "storefront")
		assert.JSONEq(t, planBodyJSON(t, full), planBodyJSON(t, scoped))
		assert.Equal(t, map[string]string{k8sCluster + "/uid-w0": "storefront"}, webPods(scoped))

		none, _ := build(t, labelledWeb(), opts, "web-prod")
		assert.Empty(t, none.Elements.Nodes)

		// The projection drops a pod the recovery should not have found, so only
		// the issued queries show that the recovery left the labels alone.
		q := promqlfake.New(labelledWeb())
		_, err := New(q, opts, nil, nil).BuildStorage(t.Context(), time.Minute, end, vlrSel,
			vlrScope(t, graph.StorageRootApplication, []string{"storefront"}).Roots)
		require.NoError(t, err)
		issued := issuedNames(q)
		require.NotZero(t, issued[string(promql.QDeploymentAnnotations)], "sanity: the recovery ran")
		for _, l := range appQueries(ApplicationSourceLabel) {
			assert.Zero(t, issued[string(l)], string(l))
		}
	})
}

// The two sources name different controllers for one root: only the selected
// one's is recovered.
func TestReadScopedApplications_OnlyTheSelectedSourceNamesControllers(t *testing.T) {
	fx := map[promql.Query]model.Vector{
		promql.QStatefulSetAnnotations: {
			planKSM("namespace", "shop", "statefulset", "annotated", trackingLabel, "checkout:apps/StatefulSet:shop/annotated"),
		},
		promql.QStatefulSetLabels: {
			planKSM("namespace", "shop", "statefulset", "labelled", promql.InstanceLabel, "checkout"),
		},
		promql.QPVCAnnotations: {
			planKSM("namespace", "shop", "persistentvolumeclaim", "annotated-data", trackingLabel, "checkout:/PersistentVolumeClaim:shop/annotated-data"),
		},
		promql.QPVCLabels: {
			planKSM("namespace", "shop", "persistentvolumeclaim", "labelled-data", promql.InstanceLabel, "checkout"),
		},
		promql.QPodOwner: {
			planKSM("namespace", "shop", "pod", "a-0", "owner_kind", "StatefulSet", "owner_name", "annotated", "owner_is_controller", "true"),
			planKSM("namespace", "shop", "pod", "l-0", "owner_kind", "StatefulSet", "owner_name", "labelled", "owner_is_controller", "true"),
		},
	}
	for source, want := range map[ApplicationSource]struct{ pod, claim string }{
		ApplicationSourceLabel:      {"l-0", "labelled-data"},
		ApplicationSourceAnnotation: {"a-0", "annotated-data"},
	} {
		q := promqlfake.New(fx)
		names, v, err := recoverNames(t, q, Options{ApplicationSource: source}, promql.Selector{}, []string{"checkout"})
		require.NoError(t, err)
		assert.Equal(t, []string{want.pod}, names, "%s", source)
		claims := *source.families().claim.slot(v)
		require.Len(t, claims, 1, "%s", source)
		assert.Equal(t, want.claim, string(claims[0].Metric[promql.ClaimLabel]), "%s", source)
		for _, other := range appQueries(source.other()) {
			assert.Empty(t, q.QueriesFor(other), string(other))
		}
	}
}

func TestBuildStorage_LabelChunkFailureFailsBuild(t *testing.T) {
	roots := map[string]graph.StorageRoots{
		"recovery":        {Kind: graph.StorageRootApplication, Names: []string{"redis-label"}},
		"controller wave": {Kind: graph.StorageRootNode, Names: []string{"worker-1"}},
	}
	for name, r := range roots {
		t.Run(name, func(t *testing.T) {
			f := promqlfake.New(planEstate())
			f.Fail = func(name, _ string) error {
				if name == string(promql.QStatefulSetLabels) {
					return errors.New("upstream 5xx")
				}
				return nil
			}
			_, err := New(f, Options{}, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, r)
			require.Error(t, err)
			qe, ok := errors.AsType[*QueryError](err)
			require.True(t, ok)
			assert.Equal(t, string(promql.QStatefulSetLabels), qe.Query)
		})
	}
}

func TestBuildK8s_LabelAndAnnotationDiffer(t *testing.T) {
	roots := vlrScope(t, graph.StorageRootPod, []string{"shop/web-0"})
	g := requireK8sOutputPreserved(t, labelledWeb(), Options{}, vlrSel, roots)
	assert.Equal(t, "web-prod", g.NodesByID[graph.PodID(k8sCluster, "uid-w0")].Application())

	opts := Options{ApplicationSource: ApplicationSourceAnnotation}
	g, q := buildK8sOver(t, labelledWeb(), opts, roots.Roots)
	assert.Equal(t, "storefront", g.NodesByID[graph.PodID(k8sCluster, "uid-w0")].Application())
	for _, l := range appQueries(ApplicationSourceLabel) {
		assert.Zero(t, issuedNames(q)[string(l)], string(l))
	}
}

func TestBuildK8s_LabelFailureFailsBuild(t *testing.T) {
	f := promqlfake.New(planEstate())
	f.Fail = func(name, _ string) error {
		if name == string(promql.QStatefulSetLabels) {
			return errors.New("upstream 5xx")
		}
		return nil
	}
	_, err := New(f, Options{}, nil, nil).BuildK8s(t.Context(), time.Minute, vlrEnd, vlrSel,
		k8sRootsOf(t, graph.StorageRootPod, "shop/orders-0"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), string(promql.QStatefulSetLabels))
}
