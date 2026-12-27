package build

import (
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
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

var labelQueries = []promql.Query{promql.QDeploymentLabels, promql.QStatefulSetLabels, promql.QCronJobLabels}

// labelledWeb is planEstate with Deployment shop/web labelled "web-prod" over
// its "storefront" tracking-id.
func labelledWeb() map[promql.Query]model.Vector {
	fx := planEstate()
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

func TestReadTopology_LabelLegDegradesToTheAnnotation(t *testing.T) {
	nightlyJob := model.Sample{Metric: model.Metric{
		"cluster": "c", "namespace": "shop", "job_name": "nightly-1",
		"owner_kind": "CronJob", "owner_name": "nightly", "owner_is_controller": "true",
	}}
	for label, tc := range map[promql.Query]struct {
		annotation            promql.Query
		nameLabel, controller string
		ownerKind, ownerName  string
	}{
		promql.QDeploymentLabels:  {promql.QDeploymentAnnotations, "deployment", "web", "Deployment", "web"},
		promql.QStatefulSetLabels: {promql.QStatefulSetAnnotations, "statefulset", "db", "StatefulSet", "db"},
		promql.QCronJobLabels:     {promql.QCronJobAnnotations, "cronjob", "nightly", "Job", "nightly-1"},
	} {
		t.Run(string(label), func(t *testing.T) {
			read := func(err error) Topology {
				t.Helper()
				tp, readErr := readTopologyDefaults(t.Context(), legQuerier(t, map[promql.Query]legFixture{
					label:            {sampleVec(ctrlLabel(tc.nameLabel, "shop", tc.controller, "from-label")), err},
					tc.annotation:    {sampleVec(ctrlAnn(tc.nameLabel, "shop", tc.controller, "from-annotation:x")), nil},
					promql.QPodInfo:  {sampleVec(appPod("shop", "p", "u1")), nil},
					promql.QPodOwner: {sampleVec(appOwner("shop", "p", tc.ownerKind, tc.ownerName)), nil},
					promql.QJobOwner: {sampleVec(nightlyJob), nil},
				}))
				require.NoError(t, readErr)
				require.Len(t, tp.Pods, 1)
				return tp
			}

			alive := read(nil)
			require.Equal(t, "from-label", alive.Pods[0].Application(), "positive control")
			assert.Empty(t, alive.DegradedInputs)

			// Rows returned beside the error are discarded.
			failed := read(errors.New("upstream 5xx"))
			assert.Equal(t, "from-annotation", failed.Pods[0].Application())
			assert.Equal(t, []string{string(label)}, failed.DegradedInputs)
			assert.Zero(t, failed.RawSeriesCount[string(label)])
		})
	}
}

func TestReadTopology_LabelLegHonoursCallerCancellation(t *testing.T) {
	for _, leg := range labelQueries {
		t.Run(string(leg), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			q := legQuerier(t, failingLegs(nil, errors.New("context canceled"), leg))

			_, err := readTopologyDefaults(ctx, q)
			require.Error(t, err)
		})
	}
}

func TestReadTopology_AnnotationSource(t *testing.T) {
	matchedVolume := map[promql.Query]model.Vector{
		promql.QPVCInfo:      planEstate()[promql.QPVCInfo],
		promql.QVolumeLabels: planEstate()[promql.QVolumeLabels],
	}
	for name, tc := range map[string]struct {
		fx   map[promql.Query]model.Vector
		want int
	}{
		"no matched volume": {nil, 37},
		"matched volume":    {matchedVolume, 43},
	} {
		t.Run(name, func(t *testing.T) {
			q := promqlfake.New(tc.fx)
			tp, err := ReadTopology(t.Context(), q, time.Minute, vlrEnd,
				Options{ApplicationSource: ApplicationSourceAnnotation}, promql.Selector{})
			require.NoError(t, err)
			assert.Len(t, q.Issued(), tc.want)
			for _, l := range labelQueries {
				assert.Zero(t, issuedNames(q)[string(l)], string(l))
				assert.NotContains(t, tp.RawSeriesCount, string(l))
			}
		})
	}
}

// A store without the label families gives the body of the annotation source.
func TestBuild_StoreWithoutLabelFamilies(t *testing.T) {
	bare := planEstate()
	for _, l := range labelQueries {
		delete(bare, l)
	}
	body := func(fx map[promql.Query]model.Vector, source ApplicationSource) string {
		t.Helper()
		g, err := New(promqlfake.New(fx), Options{ApplicationSource: source}, nil, nil).
			Build(t.Context(), time.Minute, vlrEnd, promql.Selector{})
		require.NoError(t, err)
		assert.Empty(t, g.DegradedInputs)
		return planBodyJSON(t, cytoscape.Serialise(g, graph.Project(g, graph.NewScope(nil, nil, true))))
	}

	want := body(planEstate(), ApplicationSourceAnnotation)
	require.NotEqual(t, want, body(planEstate(), ApplicationSourceLabel), "positive control: the labels change this estate")
	assert.Equal(t, want, body(bare, ApplicationSourceLabel))
}

// The annotation source drops the label legs from a copy of the plan, never
// from the skip map every request shares.
func TestReadTopology_SourcesDoNotAffectEachOther(t *testing.T) {
	shared := maps.Clone(storageSkippedLegs)
	roots := graph.StorageRoots{Kind: graph.StorageRootNode, Names: []string{"worker-1"}}
	plans := []topologyPlan{fullPlan, storagePlan(roots)}

	var wg sync.WaitGroup
	errs := make([]error, 16)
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
			issued := issuedNames(q)[string(promql.QStatefulSetLabels)]
			assert.Equal(t, source == ApplicationSourceLabel, issued > 0, "%s", source)
		})
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, shared, storageSkippedLegs)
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
	t.Run("annotation root is loaded and dropped", func(t *testing.T) {
		scoped, full := build(t, labelledWeb(), Options{}, "storefront")
		assert.JSONEq(t, planBodyJSON(t, full), planBodyJSON(t, scoped))
		assert.Empty(t, webPods(scoped))

		bare := labelledWeb()
		bare[promql.QDeploymentAnnotations] = slices.DeleteFunc(slices.Clone(bare[promql.QDeploymentAnnotations]),
			func(s *model.Sample) bool { return s.Metric["deployment"] == "web" })
		withoutAnnotation, _ := build(t, bare, Options{}, "storefront")
		assert.JSONEq(t, planBodyJSON(t, withoutAnnotation), planBodyJSON(t, scoped))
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
		for _, l := range labelQueries {
			assert.Zero(t, issued[string(l)], string(l))
		}
	})
}

// Both sources name controllers of one kind for one root set: neither list may
// replace the other.
func TestReadScopedApplications_UnitesLabelAndAnnotationNames(t *testing.T) {
	f := promqlfake.New(map[promql.Query]model.Vector{
		promql.QStatefulSetAnnotations: {
			planKSM("namespace", "shop", "statefulset", "annotated", trackingLabel, "checkout:apps/StatefulSet:shop/annotated"),
		},
		promql.QStatefulSetLabels: {
			planKSM("namespace", "shop", "statefulset", "labelled", promql.InstanceLabel, "checkout"),
		},
		promql.QPodOwner: {
			planKSM("namespace", "shop", "pod", "a-0", "owner_kind", "StatefulSet", "owner_name", "annotated", "owner_is_controller", "true"),
			planKSM("namespace", "shop", "pod", "l-0", "owner_kind", "StatefulSet", "owner_name", "labelled", "owner_is_controller", "true"),
		},
	})
	names, _, err := recoverNames(t, f, Options{}, promql.Selector{}, []string{"checkout"})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"a-0", "l-0"}, names)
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

// Under the annotation source the storage fan-out is the one in the golden with
// the label lines left out, over an estate whose two sources disagree. The
// application section is the one exception: its names, so its later stages,
// differ between the sources.
func TestBuildStorage_FanOutUnderAnnotationSource(t *testing.T) {
	want, err := os.ReadFile(storageFanOutGolden)
	require.NoError(t, err)
	var kept []string
	skipping := false
	for _, line := range strings.Split(string(want), "\n") {
		if strings.HasPrefix(line, "## ") {
			skipping = strings.HasPrefix(line, "## application root")
		}
		name, _, _ := strings.Cut(line, "|")
		if !skipping && !slices.Contains(labelQueries, promql.Query(name)) {
			kept = append(kept, line)
		}
	}
	// The skipped section is last, so only the trailing blank lines differ.
	assert.Equal(t, strings.TrimRight(strings.Join(kept, "\n"), "\n"),
		strings.TrimRight(storageFanOut(t, Options{ApplicationSource: ApplicationSourceAnnotation}, false), "\n"))
}

func TestBuildK8s_LabelAndAnnotationDiffer(t *testing.T) {
	roots := vlrScope(t, graph.StorageRootPod, []string{"shop/web-0"})
	g := requireK8sOutputPreserved(t, labelledWeb(), Options{}, vlrSel, roots)
	assert.Equal(t, "web-prod", g.NodesByID[graph.PodID(k8sCluster, "uid-w0")].Application())

	opts := Options{ApplicationSource: ApplicationSourceAnnotation}
	g, q := buildK8sOver(t, labelledWeb(), opts, roots.Roots)
	assert.Equal(t, "storefront", g.NodesByID[graph.PodID(k8sCluster, "uid-w0")].Application())
	for _, l := range labelQueries {
		assert.Zero(t, issuedNames(q)[string(l)], string(l))
	}
}

// The label twin of a controller read rides its annotation's round, the read
// ahead and the later miss read included.
func TestBuildK8s_LabelsAreReadWithTheAnnotations(t *testing.T) {
	deployment := deploymentEstate()
	appendRows(deployment, promql.QDeploymentLabels,
		planKSM("namespace", "shop", "deployment", "orders", promql.InstanceLabel, "orders-prod"))
	handMade := cronJobEstate("manual-run")
	appendRows(handMade, promql.QCronJobLabels,
		planKSM("namespace", "shop", "cronjob", "nightly", promql.InstanceLabel, "reports-prod"))

	for name, tc := range map[string]struct {
		fx                map[promql.Query]model.Vector
		pod, want         string
		label, annotation promql.Query
		rounds            int
	}{
		"Deployment read ahead":   {deployment, "orders-abc", "orders-prod", promql.QDeploymentLabels, promql.QDeploymentAnnotations, 2},
		"CronJob after the guess": {handMade, "run-x", "reports-prod", promql.QCronJobLabels, promql.QCronJobAnnotations, 3},
	} {
		t.Run(name, func(t *testing.T) {
			b := runLockstep(t, tc.fx, Options{}, k8sRootsOf(t, graph.StorageRootPod, "shop/"+tc.pod))
			assert.Len(t, b.Rounds, tc.rounds, "rounds: %v", b.Rounds)
			assert.Equal(t, roundsOf(b, tc.annotation), roundsOf(b, tc.label), "rounds: %v", b.Rounds)
			assert.Equal(t, tc.want, podOf(t, b.Graph, tc.pod).Application())
		})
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
