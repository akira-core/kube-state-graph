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
	forEachSource(t, testApplicationSeed_TracksRecoveredPodsAndAnnotatedClaims)
}

func testApplicationSeed_TracksRecoveredPodsAndAnnotatedClaims(t *testing.T, source ApplicationSource) {
	const tracking = trackingLabel
	f := promqlfake.New(bothApps(map[promql.Query]model.Vector{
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
	}))
	scope, err := graph.NewStorageScope(nil, nil, graph.StorageRootApplication, []string{"checkout"})
	require.NoError(t, err)
	_, err = New(f, Options{ApplicationSource: source}, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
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
	forEachSource(t, testApplicationSeed_AnnotatedClaimLoadsItsMounter)
}

func testApplicationSeed_AnnotatedClaimLoadsItsMounter(t *testing.T, source ApplicationSource) {
	const tracking = trackingLabel
	f := promqlfake.New(bothApps(map[promql.Query]model.Vector{
		promql.QPVCAnnotations: {
			planKSM("namespace", "shop", "persistentvolumeclaim", "ledger-data", tracking, "billing:apps/PersistentVolumeClaim:shop/ledger-data"),
		},
		promql.QPVCBindings: {
			planKSM("namespace", "shop", "pod", "ledger-0", "persistentvolumeclaim", "ledger-data"),
		},
		promql.QPodInfo: {
			planKSM("namespace", "shop", "pod", "ledger-0", "uid", "uid-l", "node", "worker-1"),
		},
	}))
	scope, err := graph.NewStorageScope(nil, nil, graph.StorageRootApplication, []string{"billing"})
	require.NoError(t, err)
	_, err = New(f, Options{ApplicationSource: source}, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
	require.NoError(t, err)

	anns := f.QueriesFor(appQuery(source, "PersistentVolumeClaim"))
	require.Len(t, anns, 2, "the recovery by root, then the claim-name read")
	assert.Contains(t, anns[0], map[ApplicationSource]string{
		ApplicationSourceLabel:      `label_app_kubernetes_io_instance="billing"`,
		ApplicationSourceAnnotation: `annotation_argocd_argoproj_io_tracking_id=~"(?:billing)(?::.*)?"`,
	}[source])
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
	forEachSource(t, testReadScopedApplications_DeploymentManagedClaimlessPod)
}

func testReadScopedApplications_DeploymentManagedClaimlessPod(t *testing.T, source ApplicationSource) {
	f := promqlfake.New(bothApps(map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", trackingLabel, "checkout:apps/Deployment:shop/web"),
		},
		promql.QReplicaSetOwner: {
			planKSM("namespace", "shop", "replicaset", "web-7d9f", "owner_kind", "Deployment", "owner_name", "web"),
		},
		promql.QPodOwner: {
			planKSM("namespace", "shop", "pod", "web-7d9f-abc", "owner_kind", "ReplicaSet", "owner_name", "web-7d9f", "owner_is_controller", "true"),
		},
	}))
	names, _, err := recoverNames(t, f, Options{ApplicationSource: source}, storageSel, []string{"checkout"})
	require.NoError(t, err)
	assert.Equal(t, []string{"web-7d9f-abc"}, names)

	for _, q := range []promql.Query{
		appQuery(source, "Deployment"), appQuery(source, "StatefulSet"), appQuery(source, "DaemonSet"),
		appQuery(source, "CronJob"), appQuery(source, "ReplicaSet"), appQuery(source, "Job"),
	} {
		assert.Equal(t, [][]string{{"checkout"}}, f.ScopeValues(q, string(source.families().valueLabel)), string(q))
		got := f.QueriesFor(q)
		require.Len(t, got, 1, string(q))
		assert.Contains(t, got[0], presence(source))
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
	forEachSource(t, testReadScopedApplications_CronJobManagedPod)
}

func testReadScopedApplications_CronJobManagedPod(t *testing.T, source ApplicationSource) {
	f := promqlfake.New(bothApps(map[promql.Query]model.Vector{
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
	}))
	names, _, err := recoverNames(t, f, Options{ApplicationSource: source}, promql.Selector{}, []string{"reports"})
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
	g, err := New(f, Options{ApplicationSource: source}, nil, nil).BuildStorage(t.Context(), time.Minute, time.Unix(1, 0).UTC(), promql.Selector{}, scope.Roots)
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
	forEachSource(t, testReadScopedApplications_NoControllerMatches)
}

func testReadScopedApplications_NoControllerMatches(t *testing.T, source ApplicationSource) {
	f := promqlfake.New(bothApps(map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", trackingLabel, "other:apps/Deployment:shop/web"),
		},
	}))
	names, _, err := recoverNames(t, f, Options{ApplicationSource: source}, promql.Selector{}, []string{"typo"})
	require.NoError(t, err)
	assert.Empty(t, names)
	for _, q := range []promql.Query{
		appQuery(source, "Deployment"), appQuery(source, "StatefulSet"), appQuery(source, "DaemonSet"),
		appQuery(source, "CronJob"), appQuery(source, "ReplicaSet"), appQuery(source, "Job"),
	} {
		assert.Len(t, f.QueriesFor(q), 1, string(q))
	}
	assert.Empty(t, f.QueriesFor(promql.QReplicaSetOwner))
	assert.Empty(t, f.QueriesFor(promql.QJobOwner))
	assert.Empty(t, f.QueriesFor(promql.QPodOwner))
	assert.Empty(t, f.QueriesFor(promql.QPVCBindings), "nothing recovered and no annotated claim: no binding query")
	require.Len(t, f.QueriesFor(appQuery(source, "PersistentVolumeClaim")), 1)
	assert.Equal(t, [][]string{{"typo"}}, f.ScopeValues(appQuery(source, "PersistentVolumeClaim"), string(source.families().valueLabel)))
}

// Spec: "No controller or claim carries the Application": the recovery finds no
// name, so no binding or pod query follows and the body is empty.
func TestReadScopedApplications_NoControllerMatchesDrawsNothing(t *testing.T) {
	forEachSource(t, testReadScopedApplications_NoControllerMatchesDrawsNothing)
}

func testReadScopedApplications_NoControllerMatchesDrawsNothing(t *testing.T, source ApplicationSource) {
	scope := vlrScope(t, graph.StorageRootApplication, []string{"typo"})
	q := promqlfake.New(bothApps(map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", trackingLabel, "other:apps/Deployment:shop/web"),
		},
	}))
	g, err := New(q, Options{ApplicationSource: source}, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
	require.NoError(t, err)
	assert.Empty(t, q.QueriesFor(promql.QPVCBindings))
	assert.Empty(t, q.QueriesFor(promql.QPodInfo))
	assert.Empty(t, cytoscape.Serialise(g, graph.ProjectStorage(g, scope)).Elements.Nodes, "the body is empty")
}

func TestReadScopedApplications_NamespaceFilterNarrows(t *testing.T) {
	forEachSource(t, testReadScopedApplications_NamespaceFilterNarrows)
}

func testReadScopedApplications_NamespaceFilterNarrows(t *testing.T, source ApplicationSource) {
	f := promqlfake.New(bothApps(map[promql.Query]model.Vector{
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
	}))
	sel := promql.Selector{Namespace: []string{"shop"}}
	names, _, err := recoverNames(t, f, Options{ApplicationSource: source}, sel, []string{"checkout"})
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
	forEachSource(t, testReadScopedApplications_DegradingFamilyFailsClosed)
}

func testReadScopedApplications_DegradingFamilyFailsClosed(t *testing.T, source ApplicationSource) {
	f := promqlfake.New(bothApps(map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", trackingLabel, "checkout:apps/Deployment:shop/web"),
		},
		promql.QJobAnnotations: {
			planKSM("namespace", "shop", "job_name", "batch-1", trackingLabel, "checkout:batch/Job:shop/batch-1"),
		},
	}))
	f.Fail = func(name, _ string) error {
		if name == string(appQuery(source, "Job")) {
			return errors.New("upstream 5xx")
		}
		return nil
	}
	_, _, err := recoverNames(t, f, Options{ApplicationSource: source}, promql.Selector{}, []string{"checkout"})
	require.Error(t, err)
	qe, ok := errors.AsType[*QueryError](err)
	require.True(t, ok)
	assert.Equal(t, string(appQuery(source, "Job")), qe.Query)
}

func TestReadScopedApplications_RequiredStageFails(t *testing.T) {
	forEachSource(t, testReadScopedApplications_RequiredStageFails)
}

func testReadScopedApplications_RequiredStageFails(t *testing.T, source ApplicationSource) {
	f := promqlfake.New(bothApps(map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", trackingLabel, "checkout:apps/Deployment:shop/web"),
		},
		promql.QReplicaSetOwner: {
			planKSM("namespace", "shop", "replicaset", "web-7d9f", "owner_kind", "Deployment", "owner_name", "web"),
		},
	}))
	f.Fail = func(name, _ string) error {
		if name == string(promql.QPodOwner) {
			return errors.New("upstream 5xx")
		}
		return nil
	}
	_, _, err := recoverNames(t, f, Options{ApplicationSource: source}, promql.Selector{}, []string{"checkout"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "upstream 5xx")
}

func TestReadScopedApplications_StagesAreOrdered(t *testing.T) {
	forEachSource(t, testReadScopedApplications_StagesAreOrdered)
}

func testReadScopedApplications_StagesAreOrdered(t *testing.T, source ApplicationSource) {
	f := promqlfake.New(bothApps(map[promql.Query]model.Vector{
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
	}))
	_, _, err := recoverNames(t, f, Options{ApplicationSource: source}, promql.Selector{}, []string{"checkout"})
	require.NoError(t, err)

	stage1 := map[string]bool{
		string(appQuery(source, "Deployment")): true, string(appQuery(source, "StatefulSet")): true,
		string(appQuery(source, "DaemonSet")): true, string(appQuery(source, "CronJob")): true,
		string(appQuery(source, "ReplicaSet")): true, string(appQuery(source, "Job")): true,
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
// name: a Rollout has no annotation family and no tracking-id carries
// canary-app.
func canaryAppEstate() map[promql.Query]model.Vector {
	fx := map[promql.Query]model.Vector{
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

// Spec: "No controller or claim carries the Application" — a pod whose Rollout
// has no annotation family, on an untracked claim, is neither seeded nor drawn.
func TestApplicationSeed_RolloutPodIsNotRecovered(t *testing.T) {
	scope := vlrScope(t, graph.StorageRootApplication, []string{"canary-app"})
	q := promqlfake.New(canaryAppEstate())
	g, err := New(q, Options{}, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
	require.NoError(t, err)

	assert.Empty(t, q.QueriesFor(promql.QPVCBindings), "canary-data is not tracked")
	assert.Empty(t, q.QueriesFor(promql.QPodInfo), "canary-0 is not tracked")
	assert.Empty(t, q.QueriesFor(promql.QPodOwner))
	body := cytoscape.Serialise(g, graph.ProjectStorage(g, scope))
	assert.Empty(t, body.Elements.Nodes)
	assert.Empty(t, body.Elements.Edges)
}

// Spec: "The forward resolution alone decides a root" — a pod whose controller
// chain resolves the root Application is loaded, resolves it and is drawn.
func TestApplicationSeed_PodResolvesItsControllersApplication(t *testing.T) {
	forEachSource(t, testApplicationSeed_PodResolvesItsControllersApplication)
}

func testApplicationSeed_PodResolvesItsControllersApplication(t *testing.T, source ApplicationSource) {
	scope := vlrScope(t, graph.StorageRootApplication, []string{"x"})
	q := promqlfake.New(bothApps(map[promql.Query]model.Vector{
		promql.QPodInfo: {planKSM("namespace", "shop", "pod", "web-0", "uid", "uid-w0", "node", "worker-1")},
		promql.QPodOwner: {
			planKSM("namespace", "shop", "pod", "web-0", "owner_kind", "StatefulSet", "owner_name", "web", "owner_is_controller", "true"),
		},
		promql.QStatefulSetAnnotations: {
			planKSM("namespace", "shop", "statefulset", "web", trackingLabel, "x:apps/StatefulSet:shop/web"),
		},
	}))
	g, err := New(q, Options{ApplicationSource: source}, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
	require.NoError(t, err)

	const pod = "zone-a-prod-c1/uid-w0"
	var found bool
	for _, n := range cytoscape.Serialise(g, graph.ProjectStorage(g, scope)).Elements.Nodes {
		if n.Data.ID == pod {
			found = true
			assert.Equal(t, "x", n.Data.Application, "the pod resolves its controller's Application and is drawn as a root")
		}
	}
	assert.True(t, found, "the recovery loads web-0")
	assert.Contains(t, strings.Join(q.QueriesFor(promql.QPodInfo), "\n"), "web-0")
}

// Spec: "An over-large Application set is rejected" — the tracking-id cap is
// the only root cap, so a set within it is admitted however small the byte
// budget makes its chunks.
func TestApplicationSeed_RootSetWithinTheTrackingCapIsAdmitted(t *testing.T) {
	forEachSource(t, testApplicationSeed_RootSetWithinTheTrackingCapIsAdmitted)
}

func testApplicationSeed_RootSetWithinTheTrackingCapIsAdmitted(t *testing.T, source ApplicationSource) {
	const budget = 38
	apps := make([]string, maxApplicationRootChunks+1)
	for i := range apps {
		apps[i] = string(rune('a' + i))
	}
	tracking := len(applicationRootChunks(apps, budget))
	require.LessOrEqual(t, tracking, maxApplicationRootChunks, "tracking chunks %d", tracking)

	scope := vlrScope(t, graph.StorageRootApplication, apps)
	q := promqlfake.New(nil)
	_, err := New(q, Options{ApplicationSource: source, QoSScopeBatchBytes: budget}, nil, nil).
		BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
	require.NoError(t, err)
	assert.NotEmpty(t, q.QueriesFor(appQuery(source, "Deployment")), "the recovery runs")
}

// Spec: "A request with another root kind issues no recovery": no query is
// restricted on an Application or on a controller's name as an owner.
func TestApplicationSeed_OtherRootKindsIssueNoRecovery(t *testing.T) {
	forEachSource(t, testApplicationSeed_OtherRootKindsIssueNoRecovery)
}

func testApplicationSeed_OtherRootKindsIssueNoRecovery(t *testing.T, source ApplicationSource) {
	value := string(source.families().valueLabel)
	for name, tc := range map[string]struct {
		kind  graph.StorageRootKind
		roots []string
	}{
		"pvc":  {graph.StorageRootPVC, []string{"shop/orders-data"}},
		"aggr": {graph.StorageRootAggr, []string{"aggr1"}},
	} {
		t.Run(name, func(t *testing.T) {
			q := promqlfake.New(claimSeedEstate())
			_, err := New(q, Options{ApplicationSource: source}, nil, nil).BuildStorage(
				t.Context(), time.Minute, vlrEnd, vlrSel, vlrScope(t, tc.kind, tc.roots).Roots)
			require.NoError(t, err)
			issued := q.Issued()
			require.NotEmpty(t, issued)
			for _, is := range issued {
				assert.NotContains(t, is.Query, value+"=~", is.Name)
				assert.NotContains(t, is.Query, value+`="`, is.Name)
				assert.NotContains(t, is.Query, "owner_name=~", is.Name)
				assert.NotContains(t, is.Query, `owner_name="`, is.Name)
			}
		})
	}
}
