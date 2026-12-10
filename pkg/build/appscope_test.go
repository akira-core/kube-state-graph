package build

import (
	"context"
	"errors"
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

const trackingLabel = "annotation_argocd_argoproj_io_tracking_id"

func recoverNames(t *testing.T, f promql.Querier, opts Options, sel promql.Selector, roots []string) ([]string, *topologyVectors, error) {
	t.Helper()
	v := &topologyVectors{}
	var mu sync.Mutex
	keys, err := readScopedApplications(t.Context(), f, time.Minute, time.Unix(1, 0).UTC(), opts, sel, roots, v, &mu)
	names := make([]string, 0, len(keys))
	for _, k := range keys {
		names = append(names, k.pod)
	}
	return names, v, err
}

// Spec: "Only the recovered pods' bindings are read" and "A claim annotated
// with the Application is tracked without its pods".
func TestApplicationSeed_TracksRecoveredPodsAndAnnotatedClaims(t *testing.T) {
	const tracking = trackingLabel
	f := promqlfake.New(map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", tracking, "checkout:apps/Deployment:shop/web"),
		},
		promql.QReplicaSetOwner: {
			planKSM("namespace", "shop", "replicaset", "web-1", "owner_kind", "Deployment", "owner_name", "web"),
		},
		promql.QPodOwner: {
			planKSM("namespace", "shop", "pod", "orders-0", "owner_kind", "ReplicaSet", "owner_name", "web-1", "owner_is_controller", "true"),
		},
		promql.QPVCAnnotations: {
			planKSM("namespace", "shop", "persistentvolumeclaim", "ledger-data", tracking, "billing:apps/PersistentVolumeClaim:shop/ledger-data"),
		},
		promql.QPVCBindings: {
			planKSM("namespace", "shop", "pod", "orders-0", "persistentvolumeclaim", "orders-data"),
			planKSM("namespace", "shop", "pod", "report-0", "persistentvolumeclaim", "orders-data"),
			planKSM("namespace", "shop", "pod", "catalog-0", "persistentvolumeclaim", "catalog-data"),
			planKSM("namespace", "shop", "pod", "ledger-0", "persistentvolumeclaim", "ledger-data"),
		},
	})
	scope, err := graph.NewStorageScope(nil, nil, graph.StorageRootApplication, []string{"checkout"})
	require.NoError(t, err)
	_, err = New(f, Options{}, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
	require.NoError(t, err)

	var byPod string
	for _, query := range f.QueriesFor(promql.QPVCBindings) {
		if strings.Contains(query, `pod=`) {
			byPod = query
		}
		assert.NotContains(t, query, "catalog-0")
		assert.NotContains(t, query, "ledger-0")
		assert.NotContains(t, query, "catalog-data")
		assert.NotContains(t, query, "ledger-data")
	}
	assert.Contains(t, byPod, `pod="orders-0"`)
	assert.Contains(t, strings.Join(f.QueriesFor(promql.QPodInfo), "\n"), "orders-0")
	assert.Contains(t, strings.Join(f.QueriesFor(promql.QPodInfo), "\n"), "report-0", "the other mounter of the recovered pod's claim")
	assert.NotContains(t, strings.Join(f.QueriesFor(promql.QPodInfo), "\n"), "catalog-0")
}

// Spec: "A claim annotated with the Application is tracked without its pods".
func TestApplicationSeed_AnnotatedClaimLoadsItsMounter(t *testing.T) {
	const tracking = trackingLabel
	f := promqlfake.New(map[promql.Query]model.Vector{
		promql.QPVCAnnotations: {
			planKSM("namespace", "shop", "persistentvolumeclaim", "ledger-data", tracking, "billing:apps/PersistentVolumeClaim:shop/ledger-data"),
		},
		promql.QPVCBindings: {
			planKSM("namespace", "shop", "pod", "ledger-0", "persistentvolumeclaim", "ledger-data"),
		},
		promql.QPodInfo: {
			planKSM("namespace", "shop", "pod", "ledger-0", "uid", "uid-l", "node", "worker-1"),
		},
	})
	scope, err := graph.NewStorageScope(nil, nil, graph.StorageRootApplication, []string{"billing"})
	require.NoError(t, err)
	_, err = New(f, Options{}, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
	require.NoError(t, err)

	anns := f.QueriesFor(promql.QPVCAnnotations)
	require.Len(t, anns, 2, "tracking-id recovery, then the claim-name read")
	assert.Contains(t, anns[0], `annotation_argocd_argoproj_io_tracking_id=~"(?:billing)(?::.*)?"`)
	assert.Contains(t, anns[1], `namespace="shop",persistentvolumeclaim="ledger-data"`)
	for _, query := range f.QueriesFor(promql.QPodOwner) {
		assert.NotContains(t, query, `owner_kind=`, "no controller carries billing, so stage 3 does not run")
	}
	joined := strings.Join(f.QueriesFor(promql.QPVCBindings), "\n")
	assert.Contains(t, joined, `namespace="shop",persistentvolumeclaim="ledger-data"`)
	assert.Contains(t, strings.Join(f.QueriesFor(promql.QPodInfo), "\n"), "ledger-0")
}

func TestTallySeries_AddsExtraSeries(t *testing.T) {
	v := &topologyVectors{
		DeploymentAnnotations: model.Vector{&model.Sample{}, &model.Sample{}, &model.Sample{}},
		ScopeIssued:           map[promql.Query]bool{promql.QDeploymentAnnotations: true},
		ExtraSeriesCount:      map[promql.Query]int{promql.QDeploymentAnnotations: 2},
	}
	assert.Equal(t, 5, tallySeries(nil, topologyPlan{}, v)["kube_deployment_annotations"])

	extraOnly := &topologyVectors{ExtraSeriesCount: map[promql.Query]int{promql.QDeploymentAnnotations: 2}}
	got := tallySeries(nil, topologyPlan{}, extraOnly)
	assert.Equal(t, 2, got["kube_deployment_annotations"])

	assert.NotContains(t, tallySeries(nil, topologyPlan{}, &topologyVectors{}), "kube_deployment_annotations")
}

func TestReadScopedApplications_DeploymentManagedClaimlessPod(t *testing.T) {
	f := promqlfake.New(map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", trackingLabel, "checkout:apps/Deployment:shop/web"),
		},
		promql.QReplicaSetOwner: {
			planKSM("namespace", "shop", "replicaset", "web-7d9f", "owner_kind", "Deployment", "owner_name", "web"),
		},
		promql.QPodOwner: {
			planKSM("namespace", "shop", "pod", "web-7d9f-abc", "owner_kind", "ReplicaSet", "owner_name", "web-7d9f", "owner_is_controller", "true"),
		},
	})
	names, _, err := recoverNames(t, f, Options{}, storageSel, []string{"checkout"})
	require.NoError(t, err)
	assert.Equal(t, []string{"web-7d9f-abc"}, names)

	for _, q := range []promql.Query{
		promql.QDeploymentAnnotations, promql.QStatefulSetAnnotations, promql.QDaemonSetAnnotations,
		promql.QCronJobAnnotations, promql.QReplicaSetAnnotations, promql.QJobAnnotations,
	} {
		assert.Equal(t, [][]string{{"checkout"}}, f.ScopeValues(q, promql.TrackingIDLabel), string(q))
		got := f.QueriesFor(q)
		require.Len(t, got, 1, string(q))
		assert.Contains(t, got[0], trackingLabel+`!=""`)
		assert.Contains(t, got[0], `az="zone-a"`)
		assert.Contains(t, got[0], `env="prod"`)
	}
	assert.Equal(t, [][]string{{"Deployment"}}, f.ScopeValues(promql.QReplicaSetOwner, "owner_kind"))
	assert.Equal(t, [][]string{{"web"}}, f.ScopeValues(promql.QReplicaSetOwner, "owner_name"))
	assert.Contains(t, f.ScopeValues(promql.QPodOwner, "owner_kind"), []string{"ReplicaSet"})
	assert.Contains(t, f.ScopeValues(promql.QPodOwner, "owner_kind"), []string{"Deployment"}, "a pod directly owned by the Deployment is a candidate too")
	assert.Contains(t, f.ScopeValues(promql.QPodOwner, "owner_name"), []string{"web-7d9f"})
	for _, vals := range f.ScopeValues(promql.QPodOwner, "owner_is_controller") {
		assert.Equal(t, []string{"true"}, vals)
	}
	assert.Empty(t, f.QueriesFor(promql.QJobOwner))
}

func TestReadScopedApplications_CronJobManagedPod(t *testing.T) {
	f := promqlfake.New(map[promql.Query]model.Vector{
		promql.QCronJobAnnotations: {
			planKSM("namespace", "batch", "cronjob", "nightly", trackingLabel, "reports:batch/CronJob:batch/nightly"),
		},
		promql.QJobOwner: {
			planKSM("namespace", "batch", "job_name", "nightly-28901", "owner_kind", "CronJob", "owner_name", "nightly", "owner_is_controller", "true"),
		},
		promql.QPodOwner: {
			planKSM("namespace", "batch", "pod", "nightly-28901-x", "owner_kind", "Job", "owner_name", "nightly-28901", "owner_is_controller", "true"),
		},
		promql.QPodInfo: {
			planKSM("namespace", "batch", "pod", "nightly-28901-x", "uid", "uid-nightly", "node", "worker-1"),
		},
	})
	names, _, err := recoverNames(t, f, Options{}, promql.Selector{}, []string{"reports"})
	require.NoError(t, err)
	assert.Equal(t, []string{"nightly-28901-x"}, names)

	jobQ := f.QueriesFor(promql.QJobOwner)
	require.NotEmpty(t, jobQ)
	assert.Contains(t, jobQ[0], `owner_kind="CronJob"`)
	assert.Contains(t, jobQ[0], `owner_is_controller="true"`)
	assert.Contains(t, jobQ[0], `owner_name="nightly"`)
	assert.Contains(t, f.ScopeValues(promql.QPodOwner, "owner_kind"), []string{"Job"})
	assert.Contains(t, f.ScopeValues(promql.QPodOwner, "owner_kind"), []string{"CronJob"}, "a pod directly owned by the CronJob is a candidate too")
	assert.Contains(t, f.ScopeValues(promql.QPodOwner, "owner_name"), []string{"nightly-28901"})

	scope := graph.StorageScope{Roots: graph.StorageRoots{Kind: graph.StorageRootApplication, Names: []string{"reports"}}}
	g, err := New(f, Options{}, nil, nil).BuildStorage(t.Context(), time.Minute, time.Unix(1, 0).UTC(), promql.Selector{}, scope.Roots)
	require.NoError(t, err)
	body := cytoscape.Serialise(g, graph.ProjectStorage(g, scope))
	var pod *cytoscape.NodeData
	for i := range body.Elements.Nodes {
		if body.Elements.Nodes[i].Data.ID == "unknown/uid-nightly" || strings.HasSuffix(body.Elements.Nodes[i].Data.ID, "/uid-nightly") {
			pod = &body.Elements.Nodes[i].Data
		}
	}
	require.NotNil(t, pod, "the claimless CronJob pod is drawn")
	assert.Equal(t, "reports", pod.Application)
	require.NotNil(t, pod.Owner)
	assert.Equal(t, "Job", pod.Owner.Kind)
	assert.Equal(t, "nightly-28901", pod.Owner.Name)
	for _, e := range body.Elements.Edges {
		assert.NotEqual(t, pod.ID, e.Data.Source)
		assert.NotEqual(t, pod.ID, e.Data.Target)
	}
}

func TestReadScopedApplications_NoControllerMatches(t *testing.T) {
	f := promqlfake.New(map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", trackingLabel, "other:apps/Deployment:shop/web"),
		},
	})
	names, _, err := recoverNames(t, f, Options{}, promql.Selector{}, []string{"typo"})
	require.NoError(t, err)
	assert.Empty(t, names)
	for _, q := range []promql.Query{
		promql.QDeploymentAnnotations, promql.QStatefulSetAnnotations, promql.QDaemonSetAnnotations,
		promql.QCronJobAnnotations, promql.QReplicaSetAnnotations, promql.QJobAnnotations,
	} {
		assert.Len(t, f.QueriesFor(q), 1, string(q))
	}
	assert.Empty(t, f.QueriesFor(promql.QReplicaSetOwner))
	assert.Empty(t, f.QueriesFor(promql.QJobOwner))
	assert.Empty(t, f.QueriesFor(promql.QPodOwner))
	assert.Empty(t, f.QueriesFor(promql.QPVCBindings), "nothing recovered and no annotated claim: no binding query")
	require.Len(t, f.QueriesFor(promql.QPVCAnnotations), 1)
	assert.Contains(t, f.QueriesFor(promql.QPVCAnnotations)[0], trackingLabel+`=~`)
}

// Spec: "No controller or claim carries the Application", with the metric
// configured: the metric plays no part in the recovery, so no application-metadata
// query is issued and nothing downstream is read.
func TestReadScopedApplications_NoControllerMatchesIssuesNoMetricRead(t *testing.T) {
	fx := map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", trackingLabel, "other:apps/Deployment:shop/web"),
		},
		promql.QAppMetadata: {appMetaRow("shop", "web-0", "typo", "team-a", "alice")},
	}
	f := promqlfake.New(fx)
	names, _, err := recoverNames(t, f, appMetadataOpts(), promql.Selector{}, []string{"typo"})
	require.NoError(t, err)
	assert.Empty(t, names)
	assert.Empty(t, f.QueriesFor(promql.QAppMetadata), "no application-metadata query restricted on the app label")
	assert.Empty(t, f.QueriesFor(promql.QReplicaSetOwner))
	assert.Empty(t, f.QueriesFor(promql.QJobOwner))
	assert.Empty(t, f.QueriesFor(promql.QPodOwner))
	assert.Empty(t, f.QueriesFor(promql.QPVCBindings))
	assert.Empty(t, f.QueriesFor(promql.QPodInfo))

	scope := vlrScope(t, graph.StorageRootApplication, []string{"typo"})
	q := promqlfake.New(fx)
	g, err := New(q, appMetadataOpts(), nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
	require.NoError(t, err)
	assert.Empty(t, q.QueriesFor(promql.QAppMetadata))
	assert.Empty(t, cytoscape.Serialise(g, graph.ProjectStorage(g, scope)).Elements.Nodes, "the body is empty")
}

func TestReadScopedApplications_NamespaceFilterNarrows(t *testing.T) {
	f := promqlfake.New(map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", trackingLabel, "checkout:apps/Deployment:shop/web"),
			planKSM("namespace", "platform", "deployment", "web", trackingLabel, "checkout:apps/Deployment:platform/web"),
		},
		promql.QReplicaSetOwner: {
			planKSM("namespace", "shop", "replicaset", "web-shop", "owner_kind", "Deployment", "owner_name", "web"),
			planKSM("namespace", "platform", "replicaset", "web-plat", "owner_kind", "Deployment", "owner_name", "web"),
		},
		promql.QPodOwner: {
			planKSM("namespace", "shop", "pod", "shop-pod", "owner_kind", "ReplicaSet", "owner_name", "web-shop", "owner_is_controller", "true"),
			planKSM("namespace", "platform", "pod", "plat-pod", "owner_kind", "ReplicaSet", "owner_name", "web-plat", "owner_is_controller", "true"),
		},
	})
	sel := promql.Selector{Namespace: []string{"shop"}}
	names, _, err := recoverNames(t, f, Options{}, sel, []string{"checkout"})
	require.NoError(t, err)
	assert.Equal(t, []string{"shop-pod"}, names)
	for _, is := range f.Issued() {
		assert.Contains(t, is.Query, `namespace="shop"`, is.Name)
	}
}

// Spec: "A stage-1 annotation chunk failure fails the build" — the recovery
// runs only on /v1/storage-graph, which fails closed on the two families
// /v1/graph degrades.
func TestReadScopedApplications_DegradingFamilyFailsClosed(t *testing.T) {
	f := promqlfake.New(map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", trackingLabel, "checkout:apps/Deployment:shop/web"),
		},
		promql.QJobAnnotations: {
			planKSM("namespace", "shop", "job_name", "batch-1", trackingLabel, "checkout:batch/Job:shop/batch-1"),
		},
	})
	f.Fail = func(name, _ string) error {
		if name == string(promql.QJobAnnotations) {
			return errors.New("upstream 5xx")
		}
		return nil
	}
	_, _, err := recoverNames(t, f, Options{}, promql.Selector{}, []string{"checkout"})
	require.Error(t, err)
	qe, ok := errors.AsType[*QueryError](err)
	require.True(t, ok)
	assert.Equal(t, string(promql.QJobAnnotations), qe.Query)
}

func TestReadScopedApplications_RequiredStageFails(t *testing.T) {
	f := promqlfake.New(map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", trackingLabel, "checkout:apps/Deployment:shop/web"),
		},
		promql.QReplicaSetOwner: {
			planKSM("namespace", "shop", "replicaset", "web-7d9f", "owner_kind", "Deployment", "owner_name", "web"),
		},
	})
	f.Fail = func(name, _ string) error {
		if name == string(promql.QPodOwner) {
			return errors.New("upstream 5xx")
		}
		return nil
	}
	_, _, err := recoverNames(t, f, Options{}, promql.Selector{}, []string{"checkout"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "upstream 5xx")
}

func TestReadScopedApplications_StagesAreOrdered(t *testing.T) {
	f := promqlfake.New(map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", trackingLabel, "checkout:apps/Deployment:shop/web"),
		},
		promql.QCronJobAnnotations: {
			planKSM("namespace", "shop", "cronjob", "nightly", trackingLabel, "checkout:batch/CronJob:shop/nightly"),
		},
		promql.QReplicaSetOwner: {
			planKSM("namespace", "shop", "replicaset", "web-7d9f", "owner_kind", "Deployment", "owner_name", "web"),
		},
		promql.QJobOwner: {
			planKSM("namespace", "shop", "job_name", "nightly-1", "owner_kind", "CronJob", "owner_name", "nightly", "owner_is_controller", "true"),
		},
		promql.QPodOwner: {
			planKSM("namespace", "shop", "pod", "web-pod", "owner_kind", "ReplicaSet", "owner_name", "web-7d9f", "owner_is_controller", "true"),
			planKSM("namespace", "shop", "pod", "job-pod", "owner_kind", "Job", "owner_name", "nightly-1", "owner_is_controller", "true"),
		},
	})
	_, _, err := recoverNames(t, f, Options{}, promql.Selector{}, []string{"checkout"})
	require.NoError(t, err)

	stage1 := map[string]bool{
		string(promql.QDeploymentAnnotations): true, string(promql.QStatefulSetAnnotations): true,
		string(promql.QDaemonSetAnnotations): true, string(promql.QCronJobAnnotations): true,
		string(promql.QReplicaSetAnnotations): true, string(promql.QJobAnnotations): true,
	}
	last1, first2, last2, first3 := -1, -1, -1, -1
	for i, is := range f.Issued() {
		switch {
		case stage1[is.Name]:
			last1 = i
		case is.Name == string(promql.QReplicaSetOwner) || is.Name == string(promql.QJobOwner):
			if first2 < 0 {
				first2 = i
			}
			last2 = i
		case is.Name == string(promql.QPodOwner):
			if first3 < 0 {
				first3 = i
			}
		}
	}
	require.GreaterOrEqual(t, last1, 0)
	require.GreaterOrEqual(t, first2, 0)
	require.GreaterOrEqual(t, first3, 0)
	assert.Greater(t, first2, last1, "stage 2 waits for stage 1")
	assert.Greater(t, first3, last2, "stage 3 waits for stage 2")
}

func TestReadScopedApplications_ValueOrderIsIrrelevant(t *testing.T) {
	render := func(roots []string) []string {
		f := promqlfake.New(nil)
		_, _, err := recoverNames(t, f, Options{}, promql.Selector{}, roots)
		require.NoError(t, err)
		issued := f.Issued()
		out := make([]string, 0, len(issued))
		for _, is := range issued {
			out = append(out, is.Name+" "+is.Query)
		}
		return out
	}
	assert.ElementsMatch(t, render([]string{"b", "a"}), render([]string{"a", "b", "a"}))
}

func TestReadScopedApplications_OverCapRejected(t *testing.T) {
	apps := make([]string, maxApplicationRootChunks+1)
	for i := range apps {
		apps[i] = "app" + strings.Repeat("x", 3) + itoa(i)
	}
	q := promqlfake.New(nil)
	_, _, err := recoverNames(t, q, Options{QoSScopeBatchBytes: 1}, promql.Selector{}, apps)
	require.Equal(t, ReasonInvalidScope, AsReason(err))
	assert.Empty(t, q.Issued(), "the cap is rejected before any query")

	scope, err := graph.NewStorageScope(nil, nil, graph.StorageRootApplication, apps)
	require.NoError(t, err)
	buildQ := promqlfake.New(nil)
	_, err = New(buildQ, Options{QoSScopeBatchBytes: 1}, nil, nil).BuildStorage(
		t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
	require.Equal(t, ReasonInvalidScope, AsReason(err))
	assert.Empty(t, buildQ.Issued())
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [16]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func TestReadScopedPods_WaitsOnRecoveryAndPVCAnnotations(t *testing.T) {
	f := promqlfake.New(map[promql.Query]model.Vector{
		promql.QPodInfo: {planKSM("namespace", "shop", "pod", "orders-0", "uid", "uid-o")},
	})
	bindingsDone := make(chan struct{})
	close(bindingsDone)
	appDone := make(chan struct{})
	pvcDone := make(chan struct{})
	var recovered []podSeriesKey
	errCh := make(chan error, 1)
	go func() {
		v := &topologyVectors{PVC: model.Vector{podBinding("orders-0")}}
		var mu sync.Mutex
		errCh <- readScopedPods(context.Background(), f, time.Minute, time.Unix(1, 0).UTC(), Options{}, promql.Selector{},
			nil, []string{"checkout"}, v, &mu, bindingsDone, appDone, pvcDone, &recovered)
	}()

	assert.Never(t, func() bool { return len(f.QueriesFor(promql.QPodInfo)) > 0 }, 80*time.Millisecond, 10*time.Millisecond,
		"the pod read waits for the recovery")
	recovered = []podSeriesKey{{cluster: "c1", namespace: "shop", pod: "orders-0"}}
	close(appDone)
	assert.Never(t, func() bool { return len(f.QueriesFor(promql.QPodInfo)) > 0 }, 80*time.Millisecond, 10*time.Millisecond,
		"the pod read also waits for pvc annotations")
	close(pvcDone)
	require.NoError(t, <-errCh)
	assert.NotEmpty(t, f.QueriesFor(promql.QPodInfo))
}

func TestReadScopedPods_UnrelatedBindingPodsNotRead(t *testing.T) {
	f := promqlfake.New(map[promql.Query]model.Vector{
		promql.QPodInfo: {
			planKSM("namespace", "shop", "pod", "orders-0", "uid", "uid-o"),
			planKSM("namespace", "shop", "pod", "catalog-0", "uid", "uid-c"),
			planKSM("namespace", "shop", "pod", "ledger-0", "uid", "uid-l"),
		},
	})
	// The seed has already kept only the recovered pod's bindings. readScopedPods
	// loads every pod those bindings name, plus the recovered names.
	v := &topologyVectors{PVC: model.Vector{
		planKSM("namespace", "shop", "pod", "orders-0", "persistentvolumeclaim", "orders-data"),
	}}
	done := make(chan struct{})
	close(done)
	recovered := []podSeriesKey{{cluster: "c1", namespace: "shop", pod: "orders-0"}}
	var mu sync.Mutex
	err := readScopedPods(t.Context(), f, time.Minute, time.Unix(1, 0).UTC(), Options{}, storageSel,
		nil, []string{"checkout"}, v, &mu, done, done, done, &recovered)
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"orders-0"}}, f.ScopeValues(promql.QPodInfo, "pod"))
	assert.Equal(t, [][]string{{"orders-0"}}, f.ScopeValues(promql.QPodOwner, "pod"))
}

// canaryAppEstate is a Rollout pod the controller-annotation chain cannot
// name: no tracking-id carries canary-app. The metric row is the only thing
// that names it, and the metric supplies no pod.
func canaryAppEstate() map[promql.Query]model.Vector {
	fx := map[promql.Query]model.Vector{
		promql.QAppMetadata: {
			appMetaRow("shop", "canary-0", "canary-app", "team-c", "carol"),
		},
		promql.QPodInfo: {
			planKSM("namespace", "shop", "pod", "canary-0", "uid", "uid-canary", "node", "worker-1"),
		},
		promql.QPodOwner: {
			planKSM("namespace", "shop", "pod", "canary-0", "owner_kind", "Rollout", "owner_name", "canary", "owner_is_controller", "true"),
		},
		promql.QPVCBindings: {
			planKSM("namespace", "shop", "pod", "canary-0", "persistentvolumeclaim", "canary-data"),
		},
		promql.QPVCInfo: {
			claimInfoRow("shop", "canary-data", "pvc-canary"),
		},
		promql.QNodeInfo: {planKSM("node", "worker-1")},
	}
	for q, rows := range vlrHarvest([]vlrVol{
		{"pvc_canary", "ontap-prod", "ontap-prod-01", "aggr1", "svm_shop", 10},
	}) {
		fx[q] = rows
	}
	return fx
}

func appMetadataOpts() Options {
	src := defaultAppMetadata()
	return Options{AppMetadata: &src}
}

// Spec: "A static `pod` value is ignored" for the storage seed — a pod named
// only by a metric row is neither seeded nor drawn.
func TestApplicationSeed_MetricOnlyRolloutPod(t *testing.T) {
	opts := appMetadataOpts()
	scope := vlrScope(t, graph.StorageRootApplication, []string{"canary-app"})
	q := promqlfake.New(canaryAppEstate())
	g, err := New(q, opts, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
	require.NoError(t, err)

	for _, query := range q.QueriesFor(promql.QAppMetadata) {
		assert.NotContains(t, query, opts.AppMetadata.App+"=", "no query restricted on the configured app label")
	}
	assert.Empty(t, q.QueriesFor(promql.QPVCBindings), "canary-data is not tracked")
	assert.Empty(t, q.QueriesFor(promql.QPodInfo), "canary-0 is not tracked")
	assert.Empty(t, q.QueriesFor(promql.QPodOwner))
	body := cytoscape.Serialise(g, graph.ProjectStorage(g, scope))
	assert.Empty(t, body.Elements.Nodes, "a pod only the metric names is not drawn")
	assert.Empty(t, body.Elements.Edges)
}

// shapeOf reduces a body to what the controller chain decides: node ids,
// types, applications and parents, and edge endpoints. The six group fields
// the metric supplies are left out.
func shapeOf(body cytoscape.Body) []string {
	out := make([]string, 0, len(body.Elements.Nodes)+len(body.Elements.Edges))
	for _, n := range body.Elements.Nodes {
		out = append(out, "n "+n.Data.ID+" "+n.Data.Type+" app="+n.Data.Application+" parent="+n.Data.Parent)
	}
	for _, e := range body.Elements.Edges {
		out = append(out, "e "+e.Data.Type+" "+e.Data.Source+" "+e.Data.Target)
	}
	return out
}

// Spec: "A seeded pod whose resolved Application differs is dropped" — the
// metric's app label plays no part: the controller chain loads the pod and
// resolves its Application, and the body equals the metric-unset body.
func TestApplicationSeed_MetricRowWithAnotherAppChangesNothing(t *testing.T) {
	fx := map[promql.Query]model.Vector{
		promql.QPodInfo: {planKSM("namespace", "shop", "pod", "web-0", "uid", "uid-w0", "node", "worker-1")},
		promql.QPodOwner: {
			planKSM("namespace", "shop", "pod", "web-0", "owner_kind", "StatefulSet", "owner_name", "web", "owner_is_controller", "true"),
		},
		promql.QStatefulSetAnnotations: {
			planKSM("namespace", "shop", "statefulset", "web", trackingLabel, "x:apps/StatefulSet:shop/web"),
		},
		promql.QAppMetadata: {
			appMetaSample(map[string]string{
				"az": "zone-a", "env": "prod", "cluster": "c1",
				"namespace": "shop", "pod": "web-0",
				"argocd_app": "w", "owner": "team-a", "user": "alice",
			}, 100),
		},
	}
	scope := vlrScope(t, graph.StorageRootApplication, []string{"x"})
	build := func(opts Options) (cytoscape.Body, *promqlfake.Querier) {
		t.Helper()
		q := promqlfake.New(fx)
		g, err := New(q, opts, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
		require.NoError(t, err)
		return cytoscape.Serialise(g, graph.ProjectStorage(g, scope)), q
	}
	withMetric, q := build(appMetadataOpts())
	unset, _ := build(Options{})
	assert.Equal(t, shapeOf(unset), shapeOf(withMetric))

	const pod = "zone-a-prod-c1/uid-w0"
	var found bool
	for _, n := range withMetric.Elements.Nodes {
		if n.Data.ID == pod {
			found = true
			assert.Equal(t, "x", n.Data.Application, "the pod resolves its controller's Application and is drawn as a root")
		}
	}
	assert.True(t, found, "the recovery loads web-0")
	assert.Contains(t, strings.Join(q.QueriesFor(promql.QPodInfo), "\n"), "web-0")
}

// Spec: "The application-metadata seed runs beside stage 1" — the metric is
// read only by namespace, after pods and claims load, and feeds neither
// tracked set.
func TestApplicationSeed_MetricIsReadOnlyByNamespaceAfterPodsLoad(t *testing.T) {
	fx := unservedEstate()
	fx[promql.QAppMetadata] = model.Vector{appMetaRow("shop", "web-7d9f-abc", "checkout", "team-a", "alice")}
	scope := vlrScope(t, graph.StorageRootApplication, []string{"checkout"})
	opts := appMetadataOpts()

	q := promqlfake.New(fx)
	g, err := New(q, opts, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
	require.NoError(t, err)
	withMetric := cytoscape.Serialise(g, graph.ProjectStorage(g, scope))

	issued := q.Issued()
	firstPod, firstMeta := -1, -1
	for i, is := range issued {
		switch is.Name {
		case string(promql.QPodInfo):
			if firstPod < 0 {
				firstPod = i
			}
		case string(promql.QAppMetadata):
			if firstMeta < 0 {
				firstMeta = i
			}
			assert.NotContains(t, is.Query, opts.AppMetadata.App+"=", "never restricted on the app label")
			assert.Contains(t, is.Query, opts.AppMetadata.Namespace+"=", "namespace-restricted")
		}
	}
	require.GreaterOrEqual(t, firstMeta, 0, "the namespace read runs")
	require.GreaterOrEqual(t, firstPod, 0)
	assert.Greater(t, firstMeta, firstPod, "no application-metadata query runs before pods load")

	unsetG, err := New(promqlfake.New(fx), Options{}, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
	require.NoError(t, err)
	assert.Equal(t, shapeOf(cytoscape.Serialise(unsetG, graph.ProjectStorage(unsetG, scope))), shapeOf(withMetric))
}

// unservedEstate is a Deployment-managed pod the tracking-id recovery names
// for `checkout`.
func unservedEstate() map[promql.Query]model.Vector {
	return map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", trackingLabel, "checkout:apps/Deployment:shop/web"),
		},
		promql.QReplicaSetOwner: {
			planKSM("namespace", "shop", "replicaset", "web-7d9f", "owner_kind", "Deployment", "owner_name", "web"),
		},
		promql.QPodOwner: {
			planKSM("namespace", "shop", "pod", "web-7d9f-abc", "owner_kind", "ReplicaSet", "owner_name", "web-7d9f", "owner_is_controller", "true"),
		},
		promql.QPodInfo: {
			planKSM("namespace", "shop", "pod", "web-7d9f-abc", "uid", "uid-web", "node", "worker-1"),
		},
	}
}

// Spec: "Unserved metric issues no seed".
func TestApplicationSeed_UnservedIssuesNoSeed(t *testing.T) {
	fx := unservedEstate()
	fx[promql.QAppMetadata] = model.Vector{appMetaRow("shop", "web-7d9f-abc", "checkout", "team-c", "carol")}
	scope := vlrScope(t, graph.StorageRootApplication, []string{"checkout"})
	draw := func(q promql.Querier, opts Options) cytoscape.Body {
		t.Helper()
		g, err := New(q, opts, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
		require.NoError(t, err)
		return cytoscape.Serialise(g, graph.ProjectStorage(g, scope))
	}
	unsetQ := promqlfake.New(fx)
	unsetBody := draw(unsetQ, Options{})
	inner := promqlfake.New(fx)
	unservedBody := draw(appMetaUnserved{inner}, appMetadataOpts())
	assert.JSONEq(t, planBodyJSON(t, unsetBody), planBodyJSON(t, unservedBody))
	assert.Empty(t, unsetQ.QueriesFor(promql.QAppMetadata))
	assert.Empty(t, inner.QueriesFor(promql.QAppMetadata))
	assert.Contains(t, planBodyJSON(t, unservedBody), "uid-web")
}

// Spec: "An over-large Application set is rejected" — the tracking-id cap is
// the only root cap. A set past what the removed metric seed's wider wrapper
// allowed, but within the tracking-id cap, is admitted.
func TestApplicationSeed_RootSetWithinTheTrackingCapIsAdmitted(t *testing.T) {
	const budget = 38
	apps := make([]string, maxApplicationRootChunks+1)
	for i := range apps {
		apps[i] = string(rune('a' + i))
	}
	tracking := len(applicationRootChunks(apps, budget))
	require.LessOrEqual(t, tracking, maxApplicationRootChunks, "tracking chunks %d", tracking)

	opts := appMetadataOpts()
	opts.QoSScopeBatchBytes = budget
	scope := vlrScope(t, graph.StorageRootApplication, apps)
	q := promqlfake.New(nil)
	_, err := New(q, opts, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
	require.NoError(t, err)
	assert.NotEmpty(t, q.QueriesFor(promql.QDeploymentAnnotations), "annotation recovery runs")
	assert.Empty(t, q.QueriesFor(promql.QAppMetadata))
}

// Spec: "A request with another root kind issues no recovery" — the namespace
// read may still run; the app-label seed must not.
func TestApplicationSeed_OtherRootKindsIssueNoAppRestriction(t *testing.T) {
	opts := appMetadataOpts()
	t.Run("pvc", func(t *testing.T) {
		q := promqlfake.New(appMetaClaimEstate())
		_, err := New(q, opts, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, appMetaClaimScope(t).Roots)
		require.NoError(t, err)
		got := q.QueriesFor(promql.QAppMetadata)
		require.NotEmpty(t, got, "the namespace read still runs")
		for _, query := range got {
			assert.NotContains(t, query, "argocd_app=")
		}
	})
	t.Run("aggr", func(t *testing.T) {
		fx := claimSeedEstate()
		fx[promql.QAppMetadata] = model.Vector{appMetaRow("shop", "orders-0", "shop-v2", "team-a", "alice")}
		q := promqlfake.New(fx)
		_, err := New(q, opts, nil, nil).BuildStorage(
			t.Context(), time.Minute, vlrEnd, vlrSel, vlrScope(t, graph.StorageRootAggr, []string{"aggr1"}).Roots)
		require.NoError(t, err)
		got := q.QueriesFor(promql.QAppMetadata)
		require.NotEmpty(t, got, "the namespace read still runs")
		for _, query := range got {
			assert.NotContains(t, query, "argocd_app=")
		}
	})
}
