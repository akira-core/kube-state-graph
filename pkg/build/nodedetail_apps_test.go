package build_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/internal/testlog"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// createdBy is a discovery row of pod shop/name naming its direct controller.
func createdBy(name, kind, controller string) map[string]string {
	row := podRow("shop", name, "uid-"+name, false)
	row["created_by_kind"], row["created_by_name"] = kind, controller
	return row
}

func instance(nameLabel, name, app string) *model.Sample {
	return usageZoneRow("shop", nameLabel, name, promql.InstanceLabel, app)
}

func rsOwner(rs, deployment string) *model.Sample {
	return usageZoneRow("shop", "replicaset", rs, "owner_kind", "Deployment", "owner_name", deployment)
}

func jobOwner(job, cronJob string) *model.Sample {
	return usageZoneRow("shop", "job_name", job, "owner_kind", "CronJob", "owner_name", cronJob, "owner_is_controller", "true")
}

// detailApps is a node with one pod of every way to an Application, which the
// two sources name differently, on top of
// baseDetail's a/x, which names no controller.
func detailApps() *detailUpstream {
	u := baseDetail()
	u.rows = append(u.rows,
		createdBy("web-7d9-x", "ReplicaSet", "web-7d9"),
		createdBy("db-0", "StatefulSet", "db"),
		createdBy("agent-x", "DaemonSet", "agent"),
		createdBy("bare-1", "ReplicaSet", "bare-rs"),
		createdBy("own-1", "Job", "own-job"),
		createdBy("nightly-29-x", "Job", "nightly-29"),
		createdBy("static-1", "<none>", "<none>"),
		createdBy("mirror-1", "Node", "n1"),
	)
	u.pod(promql.QNodeDetailPodCPU, "", "shop", "usage-only", 10)
	u.ksm = map[promql.Query]model.Vector{
		promql.QReplicaSetOwner: {rsOwner("web-7d9", "web")},
		promql.QJobOwner:        {jobOwner("own-job", "nightly"), jobOwner("nightly-29", "nightly")},

		promql.QReplicaSetLabels:  {instance("replicaset", "bare-rs", "bare-label")},
		promql.QDeploymentLabels:  {instance("deployment", "web", "web-prod")},
		promql.QStatefulSetLabels: {instance("statefulset", "db", "db-label")},
		promql.QDaemonSetLabels:   {instance("daemonset", "agent", "agent-label")},
		promql.QJobLabels:         {instance("job_name", "own-job", "job-label")},
		promql.QCronJobLabels:     {instance("cronjob", "nightly", "cron-label")},

		promql.QReplicaSetAnnotations:  {usageTracking("shop", "replicaset", "bare-rs", "bare-app:apps/ReplicaSet:shop/bare-rs")},
		promql.QDeploymentAnnotations:  {usageTracking("shop", "deployment", "web", "storefront:apps/Deployment:shop/web")},
		promql.QStatefulSetAnnotations: {usageTracking("shop", "statefulset", "db", "db-app:apps/StatefulSet:shop/db")},
		promql.QDaemonSetAnnotations:   {usageTracking("shop", "daemonset", "agent", "agent-app")},
		promql.QJobAnnotations:         {usageTracking("shop", "job_name", "own-job", "job-app")},
		promql.QCronJobAnnotations:     {usageTracking("shop", "cronjob", "nightly", "batch-app:batch/CronJob:shop/nightly")},
	}
	return u
}

// applications maps each listed pod that has an Application to it.
func applications(d build.NodeDetail) map[string]string {
	out := map[string]string{}
	for _, p := range d.Pods {
		if p.Application != "" {
			out[p.Name] = p.Application
		}
	}
	return out
}

func labelledApps() map[string]string {
	return map[string]string{
		"web-7d9-x": "web-prod", "db-0": "db-label", "agent-x": "agent-label",
		"bare-1": "bare-label", "own-1": "job-label", "nightly-29-x": "cron-label",
	}
}

func annotatedApps() map[string]string {
	return map[string]string{
		"web-7d9-x": "storefront", "db-0": "db-app", "agent-x": "agent-app",
		"bare-1": "bare-app", "own-1": "job-app", "nightly-29-x": "batch-app",
	}
}

var labelFamilies = []promql.Query{
	promql.QDeploymentLabels, promql.QStatefulSetLabels, promql.QDaemonSetLabels,
	promql.QReplicaSetLabels, promql.QJobLabels, promql.QCronJobLabels,
}

var annotationFamilies = []promql.Query{
	promql.QDeploymentAnnotations, promql.QStatefulSetAnnotations, promql.QDaemonSetAnnotations,
	promql.QReplicaSetAnnotations, promql.QJobAnnotations, promql.QCronJobAnnotations,
}

func resolveDetailUnder(t *testing.T, u *detailUpstream, source build.ApplicationSource) build.NodeDetail {
	t.Helper()
	req := detailRequest()
	req.ApplicationSource = source
	got, err := build.ResolveNodeDetail(t.Context(), u.querier(t), req)
	require.NoError(t, err)
	return got
}

func failingReads(queries ...promql.Query) func(context.Context, string, string) error {
	return func(_ context.Context, name, _ string) error {
		if slices.Contains(queries, promql.Query(name)) {
			return errors.New("dial http://vm:8428: refused")
		}
		return nil
	}
}

func withoutApplications(d build.NodeDetail) build.NodeDetail {
	d.Pods = slices.Clone(d.Pods)
	for i := range d.Pods {
		d.Pods[i].Application = ""
	}
	d.FailedInputs = nil
	return d
}

func TestResolveNodeDetail_Applications(t *testing.T) {
	u := detailApps()
	got := resolveDetail(t, u)
	assert.Equal(t, labelledApps(), applications(got))
	assert.Empty(t, got.FailedInputs)
	assert.Len(t, got.Pods, 10, "a pod without a controller and one known from usage alone stay listed")
	assert.Len(t, u.reqs, len(detailQueries), "the figures take the same reads")

	require.NotEmpty(t, u.instants)
	for _, at := range u.instants {
		assert.Equal(t, detailRequest().End, at)
	}
	window := "[" + promql.FormatDuration(time.Hour+2*time.Minute) + "]"
	for _, is := range u.controllers.Issued() {
		assert.Contains(t, is.Query, window, "%s covers what the pod list covers", is.Name)
		for _, m := range []string{`az="a"`, `env="prod"`, `cluster="c1"`} {
			assert.Contains(t, is.Query, m, is.Name)
		}
		assert.NotEqual(t, string(promql.QPodOwner), is.Name, "the discovery rows name the controllers")
	}
	for _, q := range annotationFamilies {
		assert.Empty(t, u.controllers.QueriesFor(q), q)
	}
}

func TestResolveNodeDetail_ApplicationsUnderTheAnnotationSource(t *testing.T) {
	u := detailApps()
	assert.Equal(t, annotatedApps(), applications(resolveDetailUnder(t, u, build.ApplicationSourceAnnotation)))
	for _, q := range labelFamilies {
		assert.Empty(t, u.controllers.QueriesFor(q), q)
	}
}

func TestResolveNodeDetail_NoControllerNoRead(t *testing.T) {
	u := detailApps()
	u.rows = []map[string]string{
		createdBy("a", "<none>", "<none>"), createdBy("b", "", ""),
		createdBy("c", "ReplicaSet", ""), createdBy("d", "<none>", "web-7d9"),
		createdBy("e", "StatefulSet", "<none>"), podRow("shop", "f", "uid-f", false),
	}
	got := resolveDetail(t, u)
	assert.Empty(t, applications(got))
	assert.Empty(t, got.FailedInputs)
	assert.Empty(t, u.controllers.Issued())
}

// One pod name may have several rows. The smallest (kind, name) after the
// ReplicaSet is replaced by its Deployment wins, whatever the row order: Job
// sorts before ReplicaSet, but after Deployment.
func TestResolveNodeDetail_SeveralRowsOfOnePod(t *testing.T) {
	for range 20 {
		u := detailApps()
		u.rows = []map[string]string{
			createdBy("p", "Job", "own-job"),
			createdBy("p", "ReplicaSet", "web-7d9"),
			createdBy("p", "StatefulSet", "db"),
		}
		u.rows[0]["uid"] = ""
		rand.Shuffle(len(u.rows), func(i, j int) { u.rows[i], u.rows[j] = u.rows[j], u.rows[i] })
		assert.Equal(t, "web-prod", applications(resolveDetail(t, u))["p"])
	}
}

// A failed label read costs the Applications that depend on it and nothing else:
// no annotation answers instead, and a lost Job family does not let the CronJob
// answer for its Jobs.
func TestResolveNodeDetail_LabelReadFailsAlone(t *testing.T) {
	lost := map[promql.Query][]string{
		promql.QDeploymentLabels:  {"web-7d9-x"},
		promql.QStatefulSetLabels: {"db-0"},
		promql.QDaemonSetLabels:   {"agent-x"},
		promql.QReplicaSetLabels:  {"bare-1"},
		promql.QJobLabels:         {"own-1", "nightly-29-x"},
		promql.QCronJobLabels:     {"nightly-29-x"},
	}
	require.Len(t, lost, len(labelFamilies))
	for query, pods := range lost {
		t.Run(string(query), func(t *testing.T) {
			want := resolveDetail(t, detailApps())
			buf := testlog.Capture(t)
			u := detailApps()
			u.instantHook = failingReads(query)
			got := resolveDetail(t, u)

			require.NotEmpty(t, u.controllers.Issued())
			apps := labelledApps()
			for _, pod := range pods {
				delete(apps, pod)
			}
			assert.Equal(t, apps, applications(got))
			assert.Equal(t, []string{"application_labels"}, got.FailedInputs)
			assert.Equal(t, withoutApplications(want), withoutApplications(got), "no figure changes")
			assert.Equal(t, 1, countWarns(buf.String()), "%s", buf)
			assert.Contains(t, buf.String(), "query="+string(query))
			assert.NotContains(t, buf.String(), "vm:8428", "no error chain in the log")
		})
	}
}

func TestResolveNodeDetail_ControllerReadFails(t *testing.T) {
	owners := []promql.Query{promql.QReplicaSetOwner, promql.QJobOwner}
	for source, reads := range map[build.ApplicationSource][]promql.Query{
		build.ApplicationSourceLabel:      owners,
		build.ApplicationSourceAnnotation: slices.Concat(owners, annotationFamilies),
	} {
		for _, q := range reads {
			t.Run(string(source)+"/"+string(q), func(t *testing.T) {
				want := resolveDetailUnder(t, detailApps(), source)
				buf := testlog.Capture(t)
				u := detailApps()
				u.instantHook = failingReads(q)
				got := resolveDetailUnder(t, u, source)

				assert.Empty(t, applications(got), "an incomplete chain could give the wrong one")
				assert.Equal(t, []string{"controllers"}, got.FailedInputs)
				assert.Equal(t, withoutApplications(want), withoutApplications(got), "no figure changes")
				assert.Equal(t, 1, countWarns(buf.String()), "%s", buf)
				assert.Contains(t, buf.String(), "query="+string(q))
				assert.NotContains(t, buf.String(), "vm:8428")
			})
		}
	}
}

// Neither side cancels the other: a label read still in flight when the owner
// read fails, and the reverse, both run to their end.
func TestResolveNodeDetail_ControllerFailureCancelsNoOtherRead(t *testing.T) {
	for _, tc := range []struct {
		name            string
		fails, inFlight promql.Query
		failed          []string
		web             string
	}{
		{"owner fails", promql.QReplicaSetOwner, promql.QDeploymentLabels, []string{"controllers"}, ""},
		{"label fails", promql.QDeploymentLabels, promql.QReplicaSetOwner, []string{"application_labels"}, ""},
		{"one label family fails", promql.QStatefulSetLabels, promql.QDeploymentLabels, []string{"application_labels"}, "web-prod"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := detailApps()
			var (
				failed   = make(chan struct{})
				once     sync.Once
				canceled atomic.Bool
			)
			u.instantHook = func(ctx context.Context, name, _ string) error {
				query := promql.Query(name)
				if query == tc.fails {
					once.Do(func() { close(failed) })
					return errors.New("boom")
				}
				if query == tc.inFlight {
					<-failed
					// Long enough for a cancellation to arrive.
					select {
					case <-ctx.Done():
						canceled.Store(true)
					case <-time.After(50 * time.Millisecond):
					}
				}
				return nil
			}
			got := resolveDetail(t, u)
			assert.False(t, canceled.Load())
			assert.Equal(t, tc.failed, got.FailedInputs)
			assert.Equal(t, tc.web, applications(got)["web-7d9-x"])
		})
	}
}

// A label family that fails in the second round gives no rows at all, the first
// round's included.
func TestResolveNodeDetail_LabelFamilyFailsInTheSecondRound(t *testing.T) {
	u := detailApps()
	u.rows = []map[string]string{
		createdBy("web-7d9-x", "ReplicaSet", "web-7d9"),
		createdBy("api-5f-x", "ReplicaSet", "api-5f"),
	}
	u.ksm[promql.QReplicaSetOwner] = append(u.ksm[promql.QReplicaSetOwner], rsOwner("api-5f", "backend"))
	u.ksm[promql.QDeploymentLabels] = append(u.ksm[promql.QDeploymentLabels], instance("deployment", "backend", "backend-label"))
	assert.Equal(t, map[string]string{"web-7d9-x": "web-prod", "api-5f-x": "backend-label"}, applications(resolveDetail(t, u)))
	assert.Len(t, u.controllers.QueriesFor(promql.QDeploymentLabels), 2, "the guess missed backend")

	u.instantHook = func(_ context.Context, name, query string) error {
		if name == string(promql.QDeploymentLabels) && strings.Contains(query, "backend") {
			return errors.New("boom")
		}
		return nil
	}
	got := resolveDetail(t, u)
	assert.Empty(t, applications(got))
	assert.Equal(t, []string{"application_labels"}, got.FailedInputs)
}

func TestResolveNodeDetail_ControllerReadPanics(t *testing.T) {
	for query, want := range map[promql.Query]string{
		promql.QJobOwner:         "controllers",
		promql.QDeploymentLabels: "application_labels",
	} {
		u := detailApps()
		u.instantHook = func(_ context.Context, name, _ string) error {
			if name == string(query) {
				panic("boom")
			}
			return nil
		}
		assert.Equal(t, []string{want}, resolveDetail(t, u).FailedInputs, query)
	}
}

func TestResolveNodeDetail_AllFailedInputsAreSorted(t *testing.T) {
	u := detailApps()
	for _, q := range detailQueries[3:] {
		u.errs[q] = errors.New("boom")
	}
	u.instantHook = failingReads(promql.QReplicaSetOwner, promql.QDeploymentLabels, promql.QCronJobLabels)
	assert.Equal(t, []string{
		"application_labels", "capacity", "container_pressure", "container_under_pressure", "controllers",
		"cpu_under_pressure", "io_under_pressure", "memory_under_pressure", "node_pressure", "pod_pressure",
	}, resolveDetail(t, u).FailedInputs)
}

func TestResolveNodeDetail_EndedContextDuringControllerRead(t *testing.T) {
	for _, q := range []promql.Query{promql.QDeploymentLabels, promql.QReplicaSetOwner} {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		u := detailApps()
		u.instantHook = func(ctx context.Context, name, _ string) error {
			if name != string(q) {
				return nil
			}
			cancel()
			<-ctx.Done()
			return ctx.Err()
		}
		_, err := build.ResolveNodeDetail(ctx, u.querier(t), detailRequest())
		require.ErrorIs(t, err, context.Canceled, q)
		assert.Equal(t, build.ReasonCanceled, build.AsReason(err), q)
	}
}

// deploymentPods lists n pods, each of its own Deployment and ReplicaSet.
func deploymentPods(n int) *detailUpstream {
	u := detailApps()
	u.rows = nil
	ksm := map[promql.Query]model.Vector{}
	for i := range n {
		dep := "dep" + strconv.Itoa(i)
		u.rows = append(u.rows, createdBy(fmt.Sprintf("p%04d", i), "ReplicaSet", dep+"-abc"))
		ksm[promql.QReplicaSetOwner] = append(ksm[promql.QReplicaSetOwner], rsOwner(dep+"-abc", dep))
		ksm[promql.QDeploymentLabels] = append(ksm[promql.QDeploymentLabels], instance("deployment", dep, "app-"+dep))
	}
	u.ksm = maps.Clone(ksm)
	return u
}

func TestResolveNodeDetail_ControllersAreReadInBoundedQueries(t *testing.T) {
	u := deploymentPods(250)
	got := resolveDetail(t, u)
	assert.Len(t, applications(got), 250)
	assert.Equal(t, "app-dep0", applications(got)["p0000"])
	for q, label := range map[promql.Query]string{
		promql.QReplicaSetOwner: "replicaset", promql.QReplicaSetLabels: "replicaset",
		promql.QDeploymentLabels: "deployment",
	} {
		scopes := u.controllers.ScopeValues(q, label)
		assert.Len(t, scopes, 3, "%s: 250 names in one round", q)
		for _, s := range scopes {
			assert.LessOrEqual(t, len(s), 100, q)
		}
	}
	assert.Len(t, u.controllers.Issued(), 9, "the guess covered every Deployment, so one round")
}

func TestResolveNodeDetail_TooManyPodsReadNoController(t *testing.T) {
	u := deploymentPods(build.MaxNodeDetailPods + 1)
	_, err := build.ResolveNodeDetail(t.Context(), u.querier(t), detailRequest())
	require.ErrorIs(t, err, build.ErrTooManySeries)
	assert.Empty(t, u.controllers.Issued())

	u = deploymentPods(build.MaxNodeDetailPods)
	// The figures of pods outside the list would take it past the bound.
	for _, q := range detailQueries {
		u.vecs[q] = slices.DeleteFunc(u.vecs[q], func(s *model.Sample) bool { return s.Metric["pod"] != "" })
	}
	u.pod(promql.QNodeDetailPodCPU, "", "shop", "p0000", 10)
	assert.Len(t, applications(resolveDetail(t, u)), build.MaxNodeDetailPods)
}

// detailAppsClient is one store behind a router: the discovery rows, and the
// controller families filtered by their matchers.
type detailAppsClient struct {
	detailClient
	ksm   promql.Querier
	names sync.Map
}

func (c *detailAppsClient) Instant(ctx context.Context, name, query string, at time.Time) (model.Vector, error) {
	c.names.Store(name, true)
	if name == promql.QueryNameLabelQuery {
		m := model.Metric{"namespace": "shop", "pod": "db-0", "uid": "u1", "created_by_kind": "StatefulSet", "created_by_name": "db"}
		return model.Vector{{Metric: m, Value: 1}}, nil
	}
	if vec, ok := c.vecs[promql.Query(name)]; ok {
		return vec, nil
	}
	return c.ksm.Instant(ctx, name, query, at)
}

func TestResolveNodeDetail_ControllerReadsStayInTheRequestZone(t *testing.T) {
	tbl, err := promql.NewTable([]promql.Backend{
		promql.NewBackend("zone-a", "http://vm-a:8428", promql.Families, []string{"a"}, "", ""),
		promql.NewBackend("zone-b", "http://vm-b:8428", promql.Families, []string{"b"}, "", ""),
	})
	require.NoError(t, err)
	clients := map[string]*detailAppsClient{}
	for _, zone := range []string{"zone-a", "zone-b"} {
		fx := detailApps()
		clients[zone] = &detailAppsClient{detailClient: detailClient{vecs: fx.vecs}, ksm: promqlfake.New(fx.ksm)}
	}
	router, err := promql.NewRouter(tbl, nil, func(b promql.Backend) (promql.Querier, error) { return clients[b.Name()], nil })
	require.NoError(t, err)

	got, err := build.ResolveNodeDetail(t.Context(), router, detailRequest())
	require.NoError(t, err)
	assert.Equal(t, "db-label", applications(got)["db-0"])
	_, asked := clients["zone-a"].names.Load(string(promql.QStatefulSetLabels))
	assert.True(t, asked)
	clients["zone-b"].names.Range(func(name, _ any) bool {
		t.Errorf("the other zone's store was asked for %s", name)
		return true
	})
}

// Where each pod's created_by labels name the controller kube_pod_owner names,
// the node detail and the batch lookup report the same Applications.
func TestResolveNodeDetail_SameApplicationsAsTheBatchLookup(t *testing.T) {
	for _, source := range []build.ApplicationSource{build.ApplicationSourceLabel, build.ApplicationSourceAnnotation} {
		u := detailApps()
		pairs := make([]promql.NamePair, 0, len(u.rows))
		estate := maps.Clone(u.ksm)
		for _, row := range u.rows {
			pairs = append(pairs, promql.NamePair{Namespace: row["namespace"], Name: row["pod"]})
			if kind := row["created_by_kind"]; kind != "" && kind != "<none>" {
				estate[promql.QPodOwner] = append(estate[promql.QPodOwner],
					usageOwner(row["namespace"], row["pod"], kind, row["created_by_name"]))
			}
		}
		req := detailRequest()
		req.ApplicationSource = source
		detail, err := build.ResolveNodeDetail(t.Context(), u.querier(t), req)
		require.NoError(t, err)
		batch, err := build.ResolvePodApplications(t.Context(), promqlfake.New(estate), build.PodApplicationsRequest{
			Cluster: req.Cluster, AZ: req.AZ, Env: req.Env, Pods: pairs, ApplicationSource: source,
			At: req.End, Window: req.End.Sub(req.Start),
		})
		require.NoError(t, err)

		want := map[string]string{}
		for pair, app := range batch {
			want[pair.Name] = app
		}
		require.NotEmpty(t, want)
		assert.Equal(t, want, applications(detail), source)
	}
}

// A Deployment with only a tracking-id gives its pod no Application under the
// label source, and that is no failed read.
func TestResolveNodeDetail_NoFallback(t *testing.T) {
	u := detailApps()
	require.NotEmpty(t, u.ksm[promql.QDeploymentAnnotations])
	delete(u.ksm, promql.QDeploymentLabels)
	got := resolveDetail(t, u)
	want := labelledApps()
	delete(want, "web-7d9-x")
	assert.Equal(t, want, applications(got))
	assert.Empty(t, got.FailedInputs)
	for _, q := range annotationFamilies {
		assert.Empty(t, u.controllers.QueriesFor(q), q)
	}
}
