package build_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/build/mocks"
	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/internal/testlog"
	"github.com/akira-core/kube-state-graph/pkg/promql"
	promqlmocks "github.com/akira-core/kube-state-graph/pkg/promql/mocks"
)

// appsQuerier is a node usage querier that can also answer instant queries,
// the shape the Application opt-in requires.
type appsQuerier struct {
	*mocks.MockNodeUsageQuerier
	*promqlmocks.MockQuerier
}

// appsQuerierOver drives the usage legs from u and every instant query from
// inst. A nil inst expects no instant query at all.
func (u *usageUpstream) appsQuerierOver(t *testing.T, inst promql.Querier) appsQuerier {
	pm := promqlmocks.NewMockQuerier(t)
	if inst != nil {
		pm.EXPECT().Instant(mock.Anything, mock.Anything, mock.Anything, mock.Anything).RunAndReturn(inst.Instant).Maybe()
	}
	return appsQuerier{u.querier(t), pm}
}

func appsRequest() build.NodePodUsageRequest {
	req := usageRequest()
	req.ResolveApplications = true
	return req
}

// usageZoneRow is a ksm series of the usage request's zone and cluster.
func usageZoneRow(ns string, kv ...string) *model.Sample {
	m := model.Metric{"az": "a", "env": "prod", "cluster": "c1", "namespace": model.LabelValue(ns)}
	for i := 0; i+1 < len(kv); i += 2 {
		m[model.LabelName(kv[i])] = model.LabelValue(kv[i+1])
	}
	return &model.Sample{Metric: m, Value: 1}
}

func usageOwner(ns, pod, kind, name string) *model.Sample {
	return usageZoneRow(ns, "pod", pod, "owner_kind", kind, "owner_name", name, "owner_is_controller", "true")
}

func usageTracking(ns, nameLabel, name, trackingID string) *model.Sample {
	return usageZoneRow(ns, nameLabel, name, "annotation_argocd_argoproj_io_tracking_id", trackingID)
}

// fullAppsEstate resolves fullUpstream's shop/web through ReplicaSet →
// Deployment; kube-proxy-x's DaemonSet names no Application.
func fullAppsEstate() map[promql.Query]model.Vector {
	return map[promql.Query]model.Vector{
		promql.QPodOwner: {
			usageOwner("shop", "web", "ReplicaSet", "web-7d9"),
			usageOwner("kube-system", "kube-proxy-x", "DaemonSet", "kube-proxy"),
		},
		promql.QReplicaSetOwner: {
			usageZoneRow("shop", "replicaset", "web-7d9", "owner_kind", "Deployment", "owner_name", "web"),
		},
		promql.QDeploymentAnnotations: {
			usageTracking("shop", "deployment", "web", "web-app:apps/Deployment:shop/web"),
		},
	}
}

func applicationsOf(got build.NodePodUsage) map[string]string {
	out := map[string]string{}
	for _, p := range got.Pods {
		out[p.Namespace+"/"+p.Pod] = p.Application
	}
	return out
}

func TestResolveNodePodUsage_ResolvesApplications(t *testing.T) {
	// The two sources disagree, so an answer from the wrong one shows.
	fx := promqlfake.WithInstanceLabels(fullAppsEstate(), func(app string) string { return app + "-label" })
	for source, want := range map[build.ApplicationSource]string{
		"":                                "web-app-label",
		build.ApplicationSourceLabel:      "web-app-label",
		build.ApplicationSourceAnnotation: "web-app",
	} {
		t.Run(string(source), func(t *testing.T) {
			u := fullUpstream()
			req := appsRequest()
			req.ApplicationSource = source
			got, err := build.ResolveNodePodUsage(t.Context(), u.appsQuerierOver(t, promqlfake.New(fx)), req)
			require.NoError(t, err)
			assert.False(t, got.ApplicationsDegraded)
			assert.Equal(t, map[string]string{"shop/web": want, "kube-system/kube-proxy-x": ""}, applicationsOf(got))
			assert.NotEmpty(t, got.Pods[1].CPUCores, "usage is still populated")
		})
	}
}

func TestResolveNodePodUsage_ApplicationsOffIssuesNoInstantQuery(t *testing.T) {
	u := fullUpstream()
	got, err := build.ResolveNodePodUsage(t.Context(), u.appsQuerierOver(t, nil), usageRequest())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"shop/web": "", "kube-system/kube-proxy-x": ""}, applicationsOf(got))
	assert.False(t, got.ApplicationsDegraded)
	assert.Len(t, u.labels, 1)
	assert.Len(t, u.ranges, 8)
}

func TestResolveNodePodUsage_ApplicationsNeedAnInstantQuerier(t *testing.T) {
	u := fullUpstream()
	_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), appsRequest())
	require.ErrorIs(t, err, build.ErrInvalidNodePodUsageRequest)
	assert.Empty(t, u.labels)
	assert.Empty(t, u.ranges)
}

func TestResolveNodePodUsage_ApplicationsReserveNamespaceAndPodKeys(t *testing.T) {
	for _, keys := range []promql.LabelKeys{{Env: "pod"}, {AZ: "namespace"}} {
		t.Run(keys.AZ+keys.Env, func(t *testing.T) {
			on := appsRequest()
			on.LabelKeys = keys
			u := fullUpstream()
			_, err := build.ResolveNodePodUsage(t.Context(), u.appsQuerierOver(t, nil), on)
			require.ErrorIs(t, err, build.ErrInvalidNodePodUsageRequest)
			assert.Empty(t, u.labels)
			assert.Empty(t, u.ranges)

			off := usageRequest()
			off.LabelKeys = keys
			_, err = build.ResolveNodePodUsage(t.Context(), fullUpstream().querier(t), off)
			require.NoError(t, err, "the key is accepted without the opt-in")
		})
	}
}

// The pod-owner read is issued while every range leg is still waiting, so the
// Application rounds overlap the usage legs instead of following them.
func TestResolveNodePodUsage_ApplicationsOverlapTheUsageLegs(t *testing.T) {
	u := fullUpstream()
	u.block = true
	fake := promqlfake.New(promqlfake.WithInstanceLabels(fullAppsEstate(), nil))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := build.ResolveNodePodUsage(ctx, u.appsQuerierOver(t, fake), appsRequest())
		done <- err
	}()
	require.Eventually(t, func() bool {
		return len(fake.QueriesFor(promql.QPodOwner)) > 0
	}, 2*time.Second, time.Millisecond, "the pod-owner read waits for no range leg")
	// No range leg can have returned: each one is held until the context ends.
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
}

func TestResolveNodePodUsage_ApplicationsIdleNodeIssuesNoInstantQuery(t *testing.T) {
	u := &usageUpstream{mats: map[promql.Query]model.Matrix{promql.QNodeRootCPUUsage: {nodeSeries(1)}}}
	got, err := build.ResolveNodePodUsage(t.Context(), u.appsQuerierOver(t, nil), appsRequest())
	require.NoError(t, err)
	assert.Empty(t, got.Pods)
	assert.False(t, got.ApplicationsDegraded)
}

// jobUpstream runs own-job-1 (a Job with its own Application whose CronJob has
// another) and web (ReplicaSet → Deployment) on the node.
func jobUpstream() (*usageUpstream, map[promql.Query]model.Vector) {
	u := &usageUpstream{
		rows: []map[string]string{podRow("shop", "own-job-1", "u1", false), podRow("shop", "web", "u2", false)},
		mats: map[promql.Query]model.Matrix{
			promql.QContainerCPUUsage:         {podSeries("shop", "own-job-1", 1), podSeries("shop", "web", 2)},
			promql.QContainerMemoryWorkingSet: {podSeries("shop", "own-job-1", 10), podSeries("shop", "web", 20)},
		},
	}
	fx := fullAppsEstate()
	fx[promql.QPodOwner] = append(fx[promql.QPodOwner], usageOwner("shop", "own-job-1", "Job", "own-job"))
	fx[promql.QJobAnnotations] = model.Vector{usageTracking("shop", "job_name", "own-job", "job-app")}
	fx[promql.QJobOwner] = model.Vector{usageZoneRow("shop", "job_name", "own-job", "owner_kind", "CronJob", "owner_name", "nightly", "owner_is_controller", "true")}
	fx[promql.QCronJobAnnotations] = model.Vector{usageTracking("shop", "cronjob", "nightly", "cron-app")}
	return u, fx
}

func failing(fx map[promql.Query]model.Vector, family promql.Query) *promqlfake.Querier {
	q := promqlfake.New(promqlfake.WithInstanceLabels(fx, nil))
	q.Fail = func(name, _ string) error {
		if name == string(family) {
			return errors.New("boom")
		}
		return nil
	}
	return q
}

// An upstream error degrades the whole lookup: usage stays, every Application
// is empty — a failed Job family never lets the CronJob's
// Application stand in for the Job's — and one Warn names the query.
func TestResolveNodePodUsage_ApplicationsDegradeOnAQueryError(t *testing.T) {
	for family, source := range map[promql.Query]build.ApplicationSource{
		promql.QJobLabels:      build.ApplicationSourceLabel,
		promql.QPodOwner:       build.ApplicationSourceLabel,
		promql.QJobAnnotations: build.ApplicationSourceAnnotation,
	} {
		t.Run(string(family), func(t *testing.T) {
			buf := testlog.Capture(t)
			u, fx := jobUpstream()
			req := appsRequest()
			req.ApplicationSource = source
			got, err := build.ResolveNodePodUsage(t.Context(), u.appsQuerierOver(t, failing(fx, family)), req)
			require.NoError(t, err)
			assert.True(t, got.ApplicationsDegraded)
			assert.Equal(t, map[string]string{"shop/own-job-1": "", "shop/web": ""}, applicationsOf(got))
			assert.NotEmpty(t, got.Pods[0].CPUCores)

			out := buf.String()
			assert.Equal(t, 1, strings.Count(out, "level=WARN"), out)
			assert.Contains(t, out, "query="+string(family))
			assert.NotContains(t, out, "boom", "the Warn carries no error chain")
		})
	}
}

func TestResolveNodePodUsage_ApplicationsJobKeepsItsOwnApplication(t *testing.T) {
	u, fx := jobUpstream()
	got, err := build.ResolveNodePodUsage(t.Context(), u.appsQuerierOver(t, promqlfake.New(promqlfake.WithInstanceLabels(fx, nil))), appsRequest())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"shop/own-job-1": "job-app", "shop/web": "web-app"}, applicationsOf(got))
}

type panickingQuerier struct{}

func (panickingQuerier) Instant(context.Context, string, string, time.Time) (model.Vector, error) {
	panic("kaboom")
}

func TestResolveNodePodUsage_ApplicationsPanicFailsTheRequest(t *testing.T) {
	got, err := build.ResolveNodePodUsage(t.Context(), fullUpstream().appsQuerierOver(t, panickingQuerier{}), appsRequest())
	require.Error(t, err)
	assert.Zero(t, got)
	assert.Contains(t, err.Error(), "panic")
	assert.NotErrorAs(t, err, new(*build.QueryError), "a panic is not an upstream error and never degrades")
}

// blockingQuerier answers from inner but holds every query of the families in
// hold until its context ends, recording that it did.
type blockingQuerier struct {
	inner promql.Querier
	hold  map[promql.Query]bool

	mu        sync.Mutex
	cancelled int
}

func (b *blockingQuerier) Instant(ctx context.Context, name, query string, ts time.Time) (model.Vector, error) {
	if b.hold[promql.Query(name)] {
		<-ctx.Done()
		b.mu.Lock()
		b.cancelled++
		b.mu.Unlock()
		return nil, ctx.Err()
	}
	return b.inner.Instant(ctx, name, query, ts)
}

func (b *blockingQuerier) cancelledCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cancelled
}

// A failed usage leg fails the request and cancels the Application rounds.
func TestResolveNodePodUsage_ApplicationsUsageFailureCancelsTheWave(t *testing.T) {
	u := fullUpstream()
	boom := errors.New("boom")
	u.errs = map[promql.Query]error{promql.QContainerCPUUsage: boom}
	bq := &blockingQuerier{inner: promqlfake.New(promqlfake.WithInstanceLabels(fullAppsEstate(), nil)), hold: map[promql.Query]bool{promql.QPodOwner: true}}
	_, err := build.ResolveNodePodUsage(t.Context(), u.appsQuerierOver(t, bq), appsRequest())
	require.ErrorIs(t, err, boom)
	assert.Equal(t, 1, bq.cancelledCount(), "the held pod-owner read saw the cancellation")
}

// A failed usage leg is named in the error even while the lookup resolves.
func TestResolveNodePodUsage_ApplicationsUsageFailureNamesTheLeg(t *testing.T) {
	u := fullUpstream()
	u.errs = map[promql.Query]error{promql.QContainerMemoryWorkingSet: errors.New("boom")}
	_, err := build.ResolveNodePodUsage(t.Context(), u.appsQuerierOver(t, promqlfake.New(promqlfake.WithInstanceLabels(fullAppsEstate(), nil))), appsRequest())
	require.Error(t, err)
	assert.ErrorContains(t, err, string(promql.QContainerMemoryWorkingSet))
}

func controllerHold() map[promql.Query]bool {
	return map[promql.Query]bool{promql.QReplicaSetOwner: true, promql.QDeploymentLabels: true}
}

// A deadline during a controller read is the request's deadline, not a
// degraded lookup.
func TestResolveNodePodUsage_ApplicationsDeadlineIsNotDegraded(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	bq := &blockingQuerier{inner: promqlfake.New(promqlfake.WithInstanceLabels(fullAppsEstate(), nil)), hold: controllerHold()}
	got, err := build.ResolveNodePodUsage(ctx, fullUpstream().appsQuerierOver(t, bq), appsRequest())
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Zero(t, got)
	assert.NotZero(t, bq.cancelledCount())
}

// noUsage is fullUpstream with neither pod CPU nor pod memory.
func noUsage() *usageUpstream {
	u := fullUpstream()
	delete(u.mats, promql.QContainerCPUUsage)
	delete(u.mats, promql.QContainerMemoryWorkingSet)
	return u
}

func TestResolveNodePodUsage_MissingUsageWinsOverTheApplications(t *testing.T) {
	t.Run("over a deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		bq := &blockingQuerier{inner: promqlfake.New(promqlfake.WithInstanceLabels(fullAppsEstate(), nil)), hold: controllerHold()}
		_, err := build.ResolveNodePodUsage(ctx, noUsage().appsQuerierOver(t, bq), appsRequest())
		require.ErrorIs(t, err, build.ErrNoUsageSeries)
	})
	t.Run("over a degraded lookup", func(t *testing.T) {
		_, err := build.ResolveNodePodUsage(t.Context(),
			noUsage().appsQuerierOver(t, failing(fullAppsEstate(), promql.QPodOwner)), appsRequest())
		require.ErrorIs(t, err, build.ErrNoUsageSeries)
	})
}

func TestResolveNodePodUsage_SeriesBoundWinsOverADegradedLookup(t *testing.T) {
	req := appsRequest()
	req.MaxSeries = 1
	_, err := build.ResolveNodePodUsage(t.Context(),
		fullUpstream().appsQuerierOver(t, failing(fullAppsEstate(), promql.QPodOwner)), req)
	require.Error(t, err)
	require.ErrorContains(t, err, "above the 1 bound")
	assert.ErrorContains(t, err, string(promql.QContainerCPUUsage), "the bound names the first leg in the fixed order")
}

// A pod only cAdvisor names gets no Application and no query names it.
func TestResolveNodePodUsage_UsageOnlyPodHasNoApplication(t *testing.T) {
	u := fullUpstream()
	u.mats[promql.QContainerCPUUsage] = append(u.mats[promql.QContainerCPUUsage], podSeries("shop", "ghost", 1))
	fx := fullAppsEstate()
	fx[promql.QPodOwner] = append(fx[promql.QPodOwner], usageOwner("shop", "ghost", "Deployment", "web"))
	fake := promqlfake.New(promqlfake.WithInstanceLabels(fx, nil))
	got, err := build.ResolveNodePodUsage(t.Context(), u.appsQuerierOver(t, fake), appsRequest())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"shop/web": "web-app", "shop/ghost": "", "kube-system/kube-proxy-x": ""}, applicationsOf(got))
	for _, is := range fake.Issued() {
		assert.NotContains(t, is.Query, "ghost", is.Name)
	}
}

// Discovered pods are data-derived: past the batch lookup's 1600-pair bound
// they are chunked, never refused.
func TestResolveNodePodUsage_ApplicationsAreNotCapped(t *testing.T) {
	const n = 2000
	u := &usageUpstream{mats: map[promql.Query]model.Matrix{}}
	fx := map[promql.Query]model.Vector{}
	for i := range n {
		pod := fmt.Sprintf("p%04d", i)
		u.rows = append(u.rows, podRow("shop", pod, "u"+pod, false))
		u.mats[promql.QContainerCPUUsage] = append(u.mats[promql.QContainerCPUUsage], podSeries("shop", pod, 1))
		fx[promql.QPodOwner] = append(fx[promql.QPodOwner], usageOwner("shop", pod, "StatefulSet", "ss-"+pod))
		fx[promql.QStatefulSetAnnotations] = append(fx[promql.QStatefulSetAnnotations],
			usageTracking("shop", "statefulset", "ss-"+pod, "app-"+pod))
	}
	req := appsRequest()
	req.MaxSeries = n
	got, err := build.ResolveNodePodUsage(t.Context(), u.appsQuerierOver(t, promqlfake.New(promqlfake.WithInstanceLabels(fx, nil))), req)
	require.NoError(t, err)
	require.Len(t, got.Pods, n)
	for _, p := range got.Pods {
		assert.Equal(t, "app-"+p.Pod, p.Application)
	}
}

// shuffledApps reverses every row order of the usage upstream and the ksm estate.
func shuffledApps() (*usageUpstream, map[promql.Query]model.Vector) {
	u, fx := collidingUpstream()
	slices.Reverse(u.rows)
	for _, m := range u.mats {
		slices.Reverse(m)
	}
	for _, v := range fx {
		slices.Reverse(v)
	}
	return u, fx
}

// collidingUpstream is jobUpstream with colliding rows a row-order pick would
// get wrong in one of the two orders: web-7d9 reports a second Deployment
// owner, and own-job a second tracking-id.
func collidingUpstream() (*usageUpstream, map[promql.Query]model.Vector) {
	u, fx := jobUpstream()
	fx[promql.QReplicaSetOwner] = append(fx[promql.QReplicaSetOwner],
		usageZoneRow("shop", "replicaset", "web-7d9", "owner_kind", "Deployment", "owner_name", "web-b"))
	fx[promql.QDeploymentAnnotations] = append(fx[promql.QDeploymentAnnotations],
		usageTracking("shop", "deployment", "web-b", "b-app:apps/Deployment:shop/web-b"))
	fx[promql.QJobAnnotations] = append(fx[promql.QJobAnnotations], usageTracking("shop", "job_name", "own-job", "z-app"))
	return u, fx
}

func TestResolveNodePodUsage_ApplicationsDeterministic(t *testing.T) {
	u, fx := collidingUpstream()
	a, err := build.ResolveNodePodUsage(t.Context(), u.appsQuerierOver(t, promqlfake.New(promqlfake.WithInstanceLabels(fx, nil))), appsRequest())
	require.NoError(t, err)
	su, sfx := shuffledApps()
	b, err := build.ResolveNodePodUsage(t.Context(), su.appsQuerierOver(t, promqlfake.New(promqlfake.WithInstanceLabels(sfx, nil))), appsRequest())
	require.NoError(t, err)
	assert.Equal(t, a, b)
	assert.Equal(t, map[string]string{"shop/own-job-1": "job-app", "shop/web": "web-app"}, applicationsOf(a))
}

func TestResolveNodePodUsage_ApplicationsCallerMutationIsIsolated(t *testing.T) {
	u, fx := jobUpstream()
	fx = promqlfake.WithInstanceLabels(fx, nil)
	q := u.appsQuerierOver(t, promqlfake.New(fx))
	first, err := build.ResolveNodePodUsage(t.Context(), q, appsRequest())
	require.NoError(t, err)
	first.Pods[0].Application = "mutated"

	second, err := build.ResolveNodePodUsage(t.Context(), q, appsRequest())
	require.NoError(t, err)
	assert.Equal(t, "job-app", second.Pods[0].Application)
	assert.Equal(t, "job-app", string(fx[promql.QJobLabels][0].Metric[promql.InstanceLabel]))
}

// routedUsageClient is a backend client for a real Router: it answers the
// discovery label query with rows, every other instant query from a fake ksm
// estate, and every range query with usage for the discovered pods. It records
// the name of every call.
type routedUsageClient struct {
	rows  []map[string]string
	ksm   promql.Querier
	mu    sync.Mutex
	names map[string]int
}

func newRoutedUsageClient(rows []map[string]string, fx map[promql.Query]model.Vector) *routedUsageClient {
	return &routedUsageClient{rows: rows, ksm: promqlfake.New(promqlfake.WithInstanceLabels(fx, nil)), names: map[string]int{}}
}

func (c *routedUsageClient) record(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.names[name]++
}

func (c *routedUsageClient) Instant(ctx context.Context, name, query string, ts time.Time) (model.Vector, error) {
	c.record(name)
	if name != promql.QueryNameLabelQuery {
		return c.ksm.Instant(ctx, name, query, ts)
	}
	out := model.Vector{}
	for _, row := range c.rows {
		m := model.Metric{"__name__": model.LabelValue(promql.QPodInfo)}
		for k, v := range row {
			m[model.LabelName(k)] = model.LabelValue(v)
		}
		out = append(out, &model.Sample{Metric: m, Value: 1})
	}
	return out, nil
}

func (c *routedUsageClient) QueryRange(_ context.Context, name, _ string, _ promql.Range) (model.Matrix, error) {
	c.record(name)
	if promql.Query(name) == promql.QContainerCPUUsage {
		out := make(model.Matrix, 0, len(c.rows))
		for _, row := range c.rows {
			out = append(out, podSeries(row["namespace"], row["pod"], 1))
		}
		return out, nil
	}
	return model.Matrix{nodeSeries(1)}, nil
}

// routedEstate puts one pod of every controller kind on the node, so the
// lookup reaches every controller-chain family.
func routedEstate() ([]map[string]string, map[promql.Query]model.Vector) {
	rows := []map[string]string{
		podRow("shop", "web", "u1", false),
		podRow("shop", "db-0", "u2", false),
		podRow("shop", "agent-x", "u3", false),
		podRow("shop", "bare-1", "u4", false),
		podRow("shop", "cron-1", "u5", false),
	}
	for _, r := range rows {
		r["az"], r["env"], r["cluster"] = "a", "prod", "c1"
	}
	fx := fullAppsEstate()
	fx[promql.QPodOwner] = model.Vector{
		usageOwner("shop", "web", "ReplicaSet", "web-7d9"),
		usageOwner("shop", "db-0", "StatefulSet", "db"),
		usageOwner("shop", "agent-x", "DaemonSet", "agent"),
		usageOwner("shop", "bare-1", "ReplicaSet", "bare-rs"),
		usageOwner("shop", "cron-1", "Job", "nightly-29000"),
	}
	fx[promql.QStatefulSetAnnotations] = model.Vector{usageTracking("shop", "statefulset", "db", "db-app")}
	fx[promql.QDaemonSetAnnotations] = model.Vector{usageTracking("shop", "daemonset", "agent", "agent-app")}
	fx[promql.QReplicaSetAnnotations] = model.Vector{usageTracking("shop", "replicaset", "bare-rs", "bare-app")}
	fx[promql.QJobOwner] = model.Vector{usageZoneRow("shop", "job_name", "nightly-29000", "owner_kind", "CronJob", "owner_name", "nightly", "owner_is_controller", "true")}
	fx[promql.QCronJobAnnotations] = model.Vector{usageTracking("shop", "cronjob", "nightly", "cron-app")}
	return rows, fx
}

var routedWant = map[string]string{
	"shop/web": "web-app", "shop/db-0": "db-app", "shop/agent-x": "agent-app",
	"shop/bare-1": "bare-app", "shop/cron-1": "cron-app",
}

func chainNames() []promql.Query {
	return append([]promql.Query{promql.QPodOwner, promql.QReplicaSetOwner, promql.QJobOwner}, labelFamilies...)
}

// Through a real Router the opted-in request reaches the upstream under the
// usage lookup's nine fixed names plus the controller-chain names only.
func TestResolveNodePodUsage_ApplicationsSelfMetricNamesAreFixed(t *testing.T) {
	tbl, err := promql.SingleBackendTable("http://vm:8428", "", "")
	require.NoError(t, err)
	c := newRoutedUsageClient(routedEstate())
	router, err := promql.NewRouter(tbl, nil, func(promql.Backend) (promql.Querier, error) { return c, nil })
	require.NoError(t, err)

	got, err := build.ResolveNodePodUsage(t.Context(), router, appsRequest())
	require.NoError(t, err)
	assert.Equal(t, routedWant, applicationsOf(got))

	queries := slices.Concat(nodeUsageQueries(), chainNames())
	want := make([]string, 0, len(queries)+1)
	want = append(want, promql.QueryNameLabelQuery)
	for _, q := range queries {
		want = append(want, string(q))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	names := make([]string, 0, len(c.names))
	for name := range c.names {
		names = append(names, name)
	}
	assert.ElementsMatch(t, want, names)
}

func nodeUsageQueries() []promql.Query {
	return []promql.Query{
		promql.QContainerCPUUsage, promql.QContainerMemoryWorkingSet,
		promql.QContainerNetworkReceive, promql.QContainerNetworkTransmit,
		promql.QNodeRootCPUUsage, promql.QNodeRootMemoryWorkingSet,
		promql.QNodeRootNetworkReceive, promql.QNodeRootNetworkTransmit,
	}
}

// With two zone-scoped backends, every Application query reaches only the
// request zone's store.
func TestResolveNodePodUsage_ApplicationsStayInTheRequestZone(t *testing.T) {
	tbl, err := promql.NewTable([]promql.Backend{
		promql.NewBackend("zone-a", "http://vm-a:8428", promql.Families, []string{"a"}, "", ""),
		promql.NewBackend("zone-b", "http://vm-b:8428", promql.Families, []string{"b"}, "", ""),
	})
	require.NoError(t, err)
	rows, fx := routedEstate()
	clients := map[string]*routedUsageClient{
		"zone-a": newRoutedUsageClient(rows, fx),
		"zone-b": newRoutedUsageClient(rows, fx),
	}
	router, err := promql.NewRouter(tbl, nil, func(b promql.Backend) (promql.Querier, error) { return clients[b.Name()], nil })
	require.NoError(t, err)

	got, err := build.ResolveNodePodUsage(t.Context(), router, appsRequest())
	require.NoError(t, err)
	assert.Equal(t, routedWant, applicationsOf(got))

	a, b := clients["zone-a"], clients["zone-b"]
	a.mu.Lock()
	defer a.mu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, q := range chainNames() {
		assert.Positive(t, a.names[string(q)], "zone-a served %s", q)
	}
	assert.Empty(t, b.names, "the other zone's store is never asked")
}

// nodeInstantRecorder records the evaluation instant of every instant query.
type nodeInstantRecorder struct {
	inner *promqlfake.Querier
	mu    sync.Mutex
	at    []time.Time
}

func (r *nodeInstantRecorder) Instant(ctx context.Context, name, query string, ts time.Time) (model.Vector, error) {
	r.mu.Lock()
	r.at = append(r.at, ts)
	r.mu.Unlock()
	return r.inner.Instant(ctx, name, query, ts)
}

// The Application rounds are evaluated at the range's end over the discovery
// window, (end - start) + lookback.
func TestResolveNodePodUsage_ApplicationsAtTheEndOverTheDiscoveryWindow(t *testing.T) {
	rec := &nodeInstantRecorder{inner: promqlfake.New(promqlfake.WithInstanceLabels(fullAppsEstate(), nil))}
	got, err := build.ResolveNodePodUsage(t.Context(), fullUpstream().appsQuerierOver(t, rec), appsRequest())
	require.NoError(t, err)
	require.NotEmpty(t, rec.at)
	for _, at := range rec.at {
		assert.True(t, at.Equal(usageEnd), "evaluated at %s", at)
	}
	window := "[" + promql.FormatDuration(usageEnd.Sub(usageStart)+got.Lookback) + "]"
	for _, is := range rec.inner.Issued() {
		assert.Contains(t, is.Query, window, is.Name)
	}
}

// The request's label keys reach every Application query.
func TestResolveNodePodUsage_ApplicationsUseTheLabelKeys(t *testing.T) {
	fx := fullAppsEstate()
	for _, rows := range fx {
		for _, s := range rows {
			s.Metric["zone"], s.Metric["stage"] = s.Metric["az"], s.Metric["env"]
			delete(s.Metric, "az")
			delete(s.Metric, "env")
		}
	}
	fake := promqlfake.New(promqlfake.WithInstanceLabels(fx, nil))
	req := appsRequest()
	req.LabelKeys = promql.LabelKeys{AZ: "zone", Env: "stage"}
	got, err := build.ResolveNodePodUsage(t.Context(), fullUpstream().appsQuerierOver(t, fake), req)
	require.NoError(t, err)
	assert.Equal(t, "web-app", applicationsOf(got)["shop/web"])
	require.NotEmpty(t, fake.Issued())
	for _, is := range fake.Issued() {
		assert.Contains(t, is.Query, `zone="a"`, is.Name)
		assert.Contains(t, is.Query, `stage="prod"`, is.Name)
		assert.NotContains(t, is.Query, `az="`, is.Name)
		assert.NotContains(t, is.Query, `env="`, is.Name)
	}
}

// Discovery rows missing a uid, namespace or pod are ignored before the
// lookup, so no Application query names them.
func TestResolveNodePodUsage_ApplicationsSkipIncompleteDiscoveryRows(t *testing.T) {
	u := fullUpstream()
	u.rows = append(u.rows,
		map[string]string{"namespace": "shop", "pod": "no-uid", "uid": "", "node": "n1"},
		map[string]string{"namespace": "", "pod": "no-namespace", "uid": "u9", "node": "n1"},
	)
	fake := promqlfake.New(promqlfake.WithInstanceLabels(fullAppsEstate(), nil))
	got, err := build.ResolveNodePodUsage(t.Context(), u.appsQuerierOver(t, fake), appsRequest())
	require.NoError(t, err)
	assert.Len(t, got.Pods, 2)
	for _, is := range fake.Issued() {
		assert.NotContains(t, is.Query, "no-uid", is.Name)
		assert.NotContains(t, is.Query, "no-namespace", is.Name)
	}
}

// bindingUsageQuerier routes by zone like a Router: it counts every binding and
// refuses an unbound instant query.
type bindingUsageQuerier struct {
	*mocks.MockNodeUsageQuerier
	bound promql.Querier
	mu    sync.Mutex
	sels  []promql.Selector
}

func (b *bindingUsageQuerier) QuerierFor(sel promql.Selector) promql.Querier {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sels = append(b.sels, sel)
	return b.bound
}

func (b *bindingUsageQuerier) Instant(context.Context, string, string, time.Time) (model.Vector, error) {
	return nil, errors.New("the unbound querier must not be used")
}

func TestResolveNodePodUsage_ApplicationsBindTheZoneOnce(t *testing.T) {
	bq := &bindingUsageQuerier{MockNodeUsageQuerier: fullUpstream().querier(t), bound: promqlfake.New(promqlfake.WithInstanceLabels(fullAppsEstate(), nil))}
	got, err := build.ResolveNodePodUsage(t.Context(), bq, appsRequest())
	require.NoError(t, err)
	assert.Equal(t, "web-app", applicationsOf(got)["shop/web"])
	assert.Equal(t, []promql.Selector{{AZ: []string{"a"}, Env: []string{"prod"}, Cluster: []string{"c1"}}}, bq.sels)
}

// cancellingQuerier fails the pod-owner read with a plain upstream error after
// cancelling the caller, so the wave fails with an error that is not the
// context's.
type cancellingQuerier struct {
	inner  *promqlfake.Querier
	cancel context.CancelFunc
}

func (c cancellingQuerier) Instant(ctx context.Context, name, query string, ts time.Time) (model.Vector, error) {
	if name == string(promql.QPodOwner) {
		c.cancel()
		return nil, errors.New("boom")
	}
	return c.inner.Instant(ctx, name, query, ts)
}

// A caller that cancels while the wave fails gets the context's error, never
// the wave's alone and never a degraded result.
func TestResolveNodePodUsage_ApplicationsCancelledCallerGetsTheContextError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	q := cancellingQuerier{inner: promqlfake.New(promqlfake.WithInstanceLabels(fullAppsEstate(), nil)), cancel: cancel}
	got, err := build.ResolveNodePodUsage(ctx, fullUpstream().appsQuerierOver(t, q), appsRequest())
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, got)
}

// The opt-in follows the request's Application source: the label wins by
// default and is not read at all under the annotation source.
func TestResolveNodePodUsage_ApplicationsFollowTheSource(t *testing.T) {
	for source, want := range map[build.ApplicationSource]string{
		"":                                "web-label",
		build.ApplicationSourceAnnotation: "web-app",
	} {
		fx := fullAppsEstate()
		fx[promql.QDeploymentLabels] = model.Vector{usageZoneRow("shop", "deployment", "web", promql.InstanceLabel, "web-label")}
		fake := promqlfake.New(promqlfake.WithInstanceLabels(fx, nil))
		req := appsRequest()
		req.ApplicationSource = source
		got, err := build.ResolveNodePodUsage(t.Context(), fullUpstream().appsQuerierOver(t, fake), req)
		require.NoError(t, err)
		assert.Equal(t, want, applicationsOf(got)["shop/web"], "source %q", source)
		assert.Equal(t, source == "", len(fake.QueriesFor(promql.QDeploymentLabels)) > 0, "source %q", source)
	}
}
