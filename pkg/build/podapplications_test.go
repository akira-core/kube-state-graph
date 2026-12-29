package build

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

var (
	batchAppAt  = time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	batchAppSel = promql.Selector{AZ: []string{"zone-a"}, Env: []string{"prod"}, Cluster: []string{"c1"}}
)

// zoneRow is a ksm series of the request zone, namespace and cluster, with kv as
// further label pairs.
func zoneRow(ns string, kv ...string) *model.Sample {
	m := model.Metric{"az": "zone-a", "env": "prod", "cluster": "c1", "namespace": model.LabelValue(ns)}
	for i := 0; i+1 < len(kv); i += 2 {
		m[model.LabelName(kv[i])] = model.LabelValue(kv[i+1])
	}
	return &model.Sample{Metric: m, Value: 1}
}

func podOwnerRow(ns, pod, kind, name string) *model.Sample {
	return zoneRow(ns, "pod", pod, "owner_kind", kind, "owner_name", name, "owner_is_controller", "true")
}

func trackingRow(ns, nameLabel, name, trackingID string) *model.Sample {
	return zoneRow(ns, nameLabel, name, promql.TrackingIDLabel, trackingID)
}

// withLabelTwins gives every annotated object of fx an instance label naming a
// DIFFERENT Application, labelTwin of the annotation's.
func withLabelTwins(fx map[promql.Query]model.Vector) map[promql.Query]model.Vector {
	return promqlfake.WithInstanceLabels(fx, labelTwin)
}

// batchAppEstate covers every resolution path of the controller chain, in both
// sources.
func batchAppEstate() map[promql.Query]model.Vector {
	return withLabelTwins(map[promql.Query]model.Vector{
		promql.QPodOwner: {
			podOwnerRow("shop", "web-abc", "ReplicaSet", "web-7d9"),
			podOwnerRow("shop", "db-0", "StatefulSet", "db"),
			podOwnerRow("shop", "agent-x", "DaemonSet", "agent"),
			podOwnerRow("shop", "bare-1", "ReplicaSet", "bare-rs"),
			podOwnerRow("shop", "own-job-1", "Job", "own-job"),
			podOwnerRow("shop", "cron-job-1", "Job", "nightly-29000"),
			podOwnerRow("shop", "rc-1", "ReplicationController", "rc"),
		},
		promql.QReplicaSetOwner: {
			zoneRow("shop", "replicaset", "web-7d9", "owner_kind", "Deployment", "owner_name", "web"),
		},
		promql.QReplicaSetAnnotations: {trackingRow("shop", "replicaset", "bare-rs", "bare-app:apps/ReplicaSet:shop/bare-rs")},
		promql.QDeploymentAnnotations: {trackingRow("shop", "deployment", "web", "web-app:apps/Deployment:shop/web")},
		promql.QStatefulSetAnnotations: {
			trackingRow("shop", "statefulset", "db", ":apps/StatefulSet:shop/db"),
			trackingRow("shop", "statefulset", "db", "db-app:apps/StatefulSet:shop/db"),
		},
		promql.QDaemonSetAnnotations: {trackingRow("shop", "daemonset", "agent", "agent-app")},
		promql.QJobAnnotations:       {trackingRow("shop", "job_name", "own-job", "job-app")},
		promql.QJobOwner: {
			zoneRow("shop", "job_name", "own-job", "owner_kind", "CronJob", "owner_name", "nightly", "owner_is_controller", "true"),
			zoneRow("shop", "job_name", "nightly-29000", "owner_kind", "CronJob", "owner_name", "nightly", "owner_is_controller", "true"),
		},
		promql.QCronJobAnnotations: {trackingRow("shop", "cronjob", "nightly", "batch-app:batch/CronJob:shop/nightly")},
	})
}

func batchAppPairs(pods ...string) []promql.NamePair {
	out := make([]promql.NamePair, 0, len(pods))
	for _, p := range pods {
		out = append(out, promql.NamePair{Namespace: "shop", Name: p})
	}
	return promql.SortedNamePairs(out)
}

var batchAppEstatePods = []string{"web-abc", "db-0", "agent-x", "bare-1", "own-job-1", "cron-job-1", "rc-1", "absent"}

func resolveBatch(t *testing.T, source ApplicationSource, q promql.Querier, pairs []promql.NamePair) map[promql.NamePair]string {
	t.Helper()
	got, err := resolveApplicationsByPair(t.Context(), q, 5*time.Minute, batchAppAt, Options{ApplicationSource: source}, batchAppSel, pairs, nil)
	require.NoError(t, err)
	return got
}

func TestResolveApplicationsByPair_ControllerChain(t *testing.T) {
	want := map[string]string{
		"web-abc": "web-app", "db-0": "db-app", "agent-x": "agent-app",
		"bare-1": "bare-app", "own-job-1": "job-app", "cron-job-1": "batch-app",
	}
	for _, source := range []ApplicationSource{"", ApplicationSourceLabel, ApplicationSourceAnnotation} {
		t.Run(string(source), func(t *testing.T) {
			q := promqlfake.New(batchAppEstate())
			got := resolveBatch(t, source, q, batchAppPairs(batchAppEstatePods...))
			wantApps := map[promql.NamePair]string{}
			for pod, app := range want {
				wantApps[promql.NamePair{Namespace: "shop", Name: pod}] = bySource(app)[source]
			}
			assert.Equal(t, wantApps, got, "rc-1 (no family) and absent (no owner) resolve nothing")
			for _, f := range source.other().families().all() {
				assert.Empty(t, q.QueriesFor(f.query), "the other source is not read")
			}
		})
	}
}

// runBatchLockstep resolves pairs over fx one upstream round at a time and
// returns the rounds and the result.
func runBatchLockstep(t *testing.T, source ApplicationSource, fx map[promql.Query]model.Vector, pairs []promql.NamePair) ([][]string, map[promql.NamePair]string, *promqlfake.Querier) {
	t.Helper()
	var (
		rounds [][]string
		got    map[promql.NamePair]string
	)
	fake := promqlfake.New(fx)
	synctest.Test(t, func(t *testing.T) {
		lq := newLockstepQuerier(fake)
		type result struct {
			apps map[promql.NamePair]string
			err  error
		}
		done := make(chan result, 1)
		go func() {
			apps, err := resolveApplicationsByPair(t.Context(), lq, 5*time.Minute, batchAppAt, Options{ApplicationSource: source}, batchAppSel, pairs, nil)
			done <- result{apps, err}
		}()
		for len(rounds) <= maxLockstepRounds {
			synctest.Wait()
			select {
			case r := <-done:
				require.NoError(t, r.err)
				got = r.apps
				return
			default:
			}
			round := lq.release()
			require.NotEmpty(t, round, "the lookup is blocked on something other than a query")
			rounds = append(rounds, round)
		}
		t.Fatalf("lookup did not finish within %d rounds: %v", maxLockstepRounds, rounds)
	})
	return rounds, got, fake
}

func TestResolveApplicationsByPair_Rounds(t *testing.T) {
	for _, source := range []ApplicationSource{ApplicationSourceLabel, ApplicationSourceAnnotation} {
		t.Run(string(source), func(t *testing.T) { testBatchRounds(t, source) })
	}
}

func testBatchRounds(t *testing.T, source ApplicationSource) {
	pair := batchAppPairs("api-1")
	deployment, _ := source.families().controller("Deployment")
	replicaSet, _ := source.families().controller("ReplicaSet")
	controllerRound := []string{
		string(deployment.query), string(replicaSet.query), string(promql.QReplicaSetOwner),
	}
	slices.Sort(controllerRound)
	tests := []struct {
		name        string
		fx          map[promql.Query]model.Vector
		rounds      [][]string
		deployments [][]string
		want        map[promql.NamePair]string
	}{
		{
			name:   "ownerless pod stops after the pod-owner read",
			fx:     map[promql.Query]model.Vector{},
			rounds: [][]string{{string(promql.QPodOwner)}},
			want:   map[promql.NamePair]string{},
		},
		{
			name: "read-ahead guess names the Deployment",
			fx: map[promql.Query]model.Vector{
				promql.QPodOwner:              {podOwnerRow("shop", "api-1", "ReplicaSet", "api-5f9c")},
				promql.QReplicaSetOwner:       {zoneRow("shop", "replicaset", "api-5f9c", "owner_kind", "Deployment", "owner_name", "api")},
				promql.QDeploymentAnnotations: {trackingRow("shop", "deployment", "api", "api-app")},
			},
			rounds:      [][]string{{string(promql.QPodOwner)}, controllerRound},
			deployments: [][]string{{"api"}},
			want:        map[promql.NamePair]string{pair[0]: bySource("api-app")[source]},
		},
		{
			name: "read-ahead guess misses the Deployment",
			fx: map[promql.Query]model.Vector{
				promql.QPodOwner:              {podOwnerRow("shop", "api-1", "ReplicaSet", "api-5f")},
				promql.QReplicaSetOwner:       {zoneRow("shop", "replicaset", "api-5f", "owner_kind", "Deployment", "owner_name", "backend")},
				promql.QDeploymentAnnotations: {trackingRow("shop", "deployment", "backend", "backend-app")},
			},
			rounds:      [][]string{{string(promql.QPodOwner)}, controllerRound, {string(deployment.query)}},
			deployments: [][]string{{"api"}, {"backend"}},
			want:        map[promql.NamePair]string{pair[0]: bySource("backend-app")[source]},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rounds, got, fake := runBatchLockstep(t, source, withLabelTwins(tt.fx), pair)
			assert.Equal(t, tt.rounds, rounds)
			assert.Equal(t, tt.deployments, fake.ScopeValues(deployment.query, "deployment"),
				"the guess reads the implied Deployment; the next round reads only what it missed")
			assert.Equal(t, tt.want, got)
		})
	}
}

// The pod-owner read's two alternations match cross pairs; those rows must not
// resolve and must not widen any controller read.
func TestResolveApplicationsByPair_CrossPairsAreDropped(t *testing.T) {
	fx := map[promql.Query]model.Vector{
		promql.QPodOwner: {
			podOwnerRow("shop", "a", "StatefulSet", "own-a"),
			podOwnerRow("dev", "b", "StatefulSet", "own-b"),
			podOwnerRow("shop", "b", "StatefulSet", "cross"),
			podOwnerRow("dev", "a", "StatefulSet", "cross"),
		},
		promql.QStatefulSetAnnotations: {
			trackingRow("shop", "statefulset", "own-a", "a-app"),
			trackingRow("dev", "statefulset", "own-b", "b-app"),
			trackingRow("shop", "statefulset", "cross", "cross-app"),
			trackingRow("dev", "statefulset", "cross", "cross-app"),
		},
	}
	q := promqlfake.New(withLabelTwins(fx))
	pairs := promql.SortedNamePairs([]promql.NamePair{{Namespace: "shop", Name: "a"}, {Namespace: "dev", Name: "b"}})
	got := resolveBatch(t, ApplicationSourceLabel, q, pairs)
	assert.Equal(t, map[promql.NamePair]string{pairs[0]: "label-b-app", pairs[1]: "label-a-app"}, got)

	scopes := q.ScopeValues(promql.QStatefulSetLabels, "statefulset")
	require.NotEmpty(t, scopes)
	for _, scope := range scopes {
		assert.NotContains(t, scope, "cross", "a cross pair widened the controller read")
	}
}

// Any family's failure fails the lookup, named with its family: no partial map.
func TestResolveApplicationsByPair_FailsClosedPerFamily(t *testing.T) {
	for _, source := range []ApplicationSource{ApplicationSourceLabel, ApplicationSourceAnnotation} {
		for _, family := range controllerChain(source) {
			t.Run(string(source)+"/"+string(family), func(t *testing.T) {
				q := promqlfake.New(batchAppEstate())
				q.Fail = func(name, _ string) error {
					if name == string(family) {
						return errors.New("boom")
					}
					return nil
				}
				got, err := resolveApplicationsByPair(t.Context(), q, 5*time.Minute, batchAppAt, Options{ApplicationSource: source},
					batchAppSel, batchAppPairs(batchAppEstatePods...), nil)
				require.Error(t, err)
				assert.Nil(t, got)
				var qe *QueryError
				require.ErrorAs(t, err, &qe)
				assert.Equal(t, string(family), qe.Query)
			})
		}
	}
}

// controllerChain is every query the controller chain can issue under source.
func controllerChain(source ApplicationSource) []promql.Query {
	controllers := source.families().controllers
	chain := make([]promql.Query, 0, 3+len(controllers))
	chain = append(chain, promql.QPodOwner, promql.QReplicaSetOwner, promql.QJobOwner)
	for _, f := range controllers {
		chain = append(chain, f.query)
	}
	return chain
}

// manyPods is p0001 … pN in namespace shop, each owned by its own StatefulSet.
func manyPods(n int) ([]promql.NamePair, model.Vector) {
	pairs := make([]promql.NamePair, 0, n)
	rows := make(model.Vector, 0, n)
	for i := 1; i <= n; i++ {
		pod := fmt.Sprintf("p%04d", i)
		pairs = append(pairs, promql.NamePair{Namespace: "shop", Name: pod})
		rows = append(rows, podOwnerRow("shop", pod, "StatefulSet", "ss-"+pod))
	}
	return pairs, rows
}

func TestResolveApplicationsByPair_SecondPodOwnerChunkFailure(t *testing.T) {
	pairs, rows := manyPods(150)
	chunks := chunksOfPairs(pairs, promql.PodLabel, pairBudget(promql.QPodOwner, Options{}, batchAppSel))
	require.GreaterOrEqual(t, len(chunks), 2, "the fixture must need two pod-owner chunks")
	second := chunks[1].names[0]

	q := promqlfake.New(map[promql.Query]model.Vector{promql.QPodOwner: rows})
	q.Fail = func(name, query string) error {
		if name == string(promql.QPodOwner) && (strings.Contains(query, `"`+second) || strings.Contains(query, "|"+second)) {
			return errors.New("boom")
		}
		return nil
	}
	got, err := resolveApplicationsByPair(t.Context(), q, 5*time.Minute, batchAppAt, Options{}, batchAppSel, pairs, chunks)
	require.Error(t, err)
	assert.Nil(t, got)
	var qe *QueryError
	require.ErrorAs(t, err, &qe)
	assert.Equal(t, string(promql.QPodOwner), qe.Query)
	assert.Len(t, q.QueriesFor(promql.QPodOwner), len(chunks), "every chunk was issued in the one round")
	assert.Empty(t, q.QueriesFor(promql.QStatefulSetLabels), "no controller round after a failed pod-owner read")
}

// ctxQuerier answers like inner but refuses a done context, as a real client does.
type ctxQuerier struct{ inner promql.Querier }

func (c ctxQuerier) Instant(ctx context.Context, name, query string, ts time.Time) (model.Vector, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.inner.Instant(ctx, name, query, ts)
}

func TestResolveApplicationsByPair_Cancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := resolveApplicationsByPair(ctx, ctxQuerier{promqlfake.New(batchAppEstate())}, 5*time.Minute, batchAppAt,
		Options{}, batchAppSel, batchAppPairs(batchAppEstatePods...), nil)
	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, got)
}

// A cancelled caller gets the context's error even when every read would be a
// cache hit, which never looks at the context.
func TestResolvePodApplications_CancelledCallerOverAWarmCache(t *testing.T) {
	tbl, err := promql.SingleBackendTable("http://vm:8428", "", "")
	require.NoError(t, err)
	c := &recordingClient{inner: promqlfake.New(batchAppEstate()), names: map[string]int{}}
	router, err := promql.NewRouter(tbl, nil, func(promql.Backend) (promql.Querier, error) { return c, nil },
		promql.WithQueryCache(10000, time.Hour))
	require.NoError(t, err)
	req := batchAppRequest(batchAppEstatePods...)
	warm, err := ResolvePodApplications(t.Context(), router, req)
	require.NoError(t, err)
	require.NotEmpty(t, warm)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := ResolvePodApplications(ctx, router, req)
	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, got)

	empty, err := ResolvePodApplications(ctx, router, batchAppRequest())
	require.ErrorIs(t, err, context.Canceled, "an empty pod list is bounded by the context too")
	assert.Nil(t, empty)
}

func TestResolveApplicationsByPair_RowOrderIsIrrelevant(t *testing.T) {
	forward := batchAppEstate()
	reversed := batchAppEstate()
	for k := range reversed {
		slices.Reverse(reversed[k])
	}
	pairs := batchAppPairs(batchAppEstatePods...)
	assert.Equal(t, resolveBatch(t, ApplicationSourceLabel, promqlfake.New(forward), pairs), resolveBatch(t, ApplicationSourceLabel, promqlfake.New(reversed), pairs))
}

// Over a window, one controller may report several tracking-ids; the
// lexically-smallest wins whichever row comes first, never the latest.
func TestResolveApplicationsByPair_SmallestTrackingIDWins(t *testing.T) {
	for name, ids := range map[string][]string{
		"smaller first": {"a-app:apps/Deployment:shop/web", "b-app:apps/Deployment:shop/web"},
		"smaller last":  {"b-app:apps/Deployment:shop/web", "a-app:apps/Deployment:shop/web"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := map[promql.Query]model.Vector{
				promql.QPodOwner: {podOwnerRow("shop", "web-1", "Deployment", "web")},
				promql.QDeploymentAnnotations: {
					trackingRow("shop", "deployment", "web", ids[0]),
					trackingRow("shop", "deployment", "web", ids[1]),
				},
			}
			pairs := batchAppPairs("web-1")
			for _, source := range []ApplicationSource{ApplicationSourceLabel, ApplicationSourceAnnotation} {
				assert.Equal(t, map[promql.NamePair]string{pairs[0]: bySource("a-app")[source]},
					resolveBatch(t, source, promqlfake.New(withLabelTwins(fx)), pairs))
			}
		})
	}
}

// The upstream cache shares every returned sample with later readers, so the
// lookup must not write through one.
func TestResolveApplicationsByPair_DoesNotMutateSamples(t *testing.T) {
	sq := &snapshottingQuerier{inner: promqlfake.New(batchAppEstate()), seen: map[*model.Sample]sampleSnap{}}
	resolveBatch(t, ApplicationSourceLabel, sq, batchAppPairs(batchAppEstatePods...))
	sq.assertUnchanged(t)
}

func batchAppRequest(pods ...string) PodApplicationsRequest {
	return PodApplicationsRequest{
		Cluster: "c1", AZ: "zone-a", Env: "prod",
		Pods: batchAppPairs(pods...), At: batchAppAt, Window: 5 * time.Minute,
	}
}

func TestResolvePodApplications_Rejections(t *testing.T) {
	long := strings.Repeat("x", promql.MaxLabelQueryValueLen+1)
	tests := []struct {
		name   string
		mutate func(*PodApplicationsRequest)
	}{
		{"cluster missing", func(r *PodApplicationsRequest) { r.Cluster = "" }},
		{"az missing", func(r *PodApplicationsRequest) { r.AZ = "" }},
		{"env missing", func(r *PodApplicationsRequest) { r.Env = "" }},
		{"a 1601st pod", func(r *PodApplicationsRequest) { r.Pods, _ = manyPods(maxPodRootPairs + 1) }},
		{"cluster unknown", func(r *PodApplicationsRequest) { r.Cluster = promql.ClusterUnknownValue }},
		{"cluster too long", func(r *PodApplicationsRequest) { r.Cluster = long }},
		{"az control character", func(r *PodApplicationsRequest) { r.AZ = "zone\n" }},
		{"env invalid UTF-8", func(r *PodApplicationsRequest) { r.Env = "\xff" }},
		{"az key invalid", func(r *PodApplicationsRequest) { r.LabelKeys = promql.LabelKeys{AZ: "1az"} }},
		{"az key reserved", func(r *PodApplicationsRequest) { r.LabelKeys = promql.LabelKeys{AZ: "__az"} }},
		{"az key is cluster", func(r *PodApplicationsRequest) { r.LabelKeys = promql.LabelKeys{AZ: "cluster"} }},
		{"env key is namespace", func(r *PodApplicationsRequest) { r.LabelKeys = promql.LabelKeys{Env: "namespace"} }},
		{"env key is pod", func(r *PodApplicationsRequest) { r.LabelKeys = promql.LabelKeys{Env: "pod"} }},
		{"az and env keys equal", func(r *PodApplicationsRequest) { r.LabelKeys = promql.LabelKeys{AZ: "zone", Env: "zone"} }},
		{"instant missing", func(r *PodApplicationsRequest) { r.At = time.Time{} }},
		{"window zero", func(r *PodApplicationsRequest) { r.Window = 0 }},
		{"window negative", func(r *PodApplicationsRequest) { r.Window = -time.Minute }},
		{"pod without namespace", func(r *PodApplicationsRequest) { r.Pods = append(r.Pods, promql.NamePair{Name: "p"}) }},
		{"pod without name", func(r *PodApplicationsRequest) { r.Pods = append(r.Pods, promql.NamePair{Namespace: "shop"}) }},
		{"pod name control character", func(r *PodApplicationsRequest) {
			r.Pods = append(r.Pods, promql.NamePair{Namespace: "shop", Name: "p\x00"})
		}},
		{"namespace too long", func(r *PodApplicationsRequest) {
			r.Pods = append(r.Pods, promql.NamePair{Namespace: long, Name: "p"})
		}},
	}
	named := map[string]string{
		"cluster missing": "cluster is required",
		"az missing":      "az is required",
		"env missing":     "env is required",
		"a 1601st pod":    "above the 1600 bound",
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := promqlfake.New(batchAppEstate())
			req := batchAppRequest("web-abc")
			tt.mutate(&req)
			got, err := ResolvePodApplications(t.Context(), q, req)
			require.ErrorIs(t, err, ErrInvalidPodApplicationsRequest)
			if want, ok := named[tt.name]; ok {
				require.ErrorContains(t, err, want)
			}
			assert.Nil(t, got)
			assert.Empty(t, q.Issued(), "validation fails before any upstream call")
		})
	}
}

// p0001 … p1600 is the largest accepted pod set: a repeat counts once, and it
// splits into exactly the chunk cap.
func TestResolvePodApplications_AcceptsThePairCap(t *testing.T) {
	pairs, rows := manyPods(maxPodRootPairs)
	q := promqlfake.New(map[promql.Query]model.Vector{promql.QPodOwner: rows})
	req := batchAppRequest()
	req.Pods = append(slices.Clone(pairs), pairs[0])
	got, err := ResolvePodApplications(t.Context(), q, req)
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.Len(t, q.QueriesFor(promql.QPodOwner), maxRootedVolumeLabelChunks)
}

// Long names fill the byte budget before the alternation cap, so fewer than
// 1600 pods can still need more pod-owner queries than the cap.
func TestResolvePodApplications_RejectsTooManyChunks(t *testing.T) {
	req := batchAppRequest()
	for i := range 600 {
		req.Pods = append(req.Pods, promql.NamePair{Namespace: "shop", Name: fmt.Sprintf("%0250d", i)})
	}
	chunks := chunksOfPairs(promql.SortedNamePairs(req.Pods), promql.PodLabel, pairBudget(promql.QPodOwner, Options{}, batchAppSel))
	require.Greater(t, len(chunks), maxRootedVolumeLabelChunks, "the fixture must exceed the chunk cap")
	require.Less(t, len(req.Pods), maxPodRootPairs, "the fixture must stay under the pair cap")

	q := promqlfake.New(nil)
	got, err := ResolvePodApplications(t.Context(), q, req)
	require.ErrorIs(t, err, ErrInvalidPodApplicationsRequest)
	require.ErrorContains(t, err, "above the 16 bound")
	assert.Nil(t, got)
	assert.Empty(t, q.Issued())
}

func TestResolvePodApplications_EmptyPodListIssuesNothing(t *testing.T) {
	q := promqlfake.New(batchAppEstate())
	got, err := ResolvePodApplications(t.Context(), q, batchAppRequest())
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Empty(t, got)
	assert.Empty(t, q.Issued())
}

// countingSource is a QuerierSource that records every binding.
type countingSource struct {
	inner promql.Querier
	sels  []promql.Selector
}

func (c *countingSource) QuerierFor(sel promql.Selector) promql.Querier {
	c.sels = append(c.sels, sel)
	return c.inner
}

func (c *countingSource) Instant(context.Context, string, string, time.Time) (model.Vector, error) {
	return nil, errors.New("the unbound querier must not be used")
}

func TestResolvePodApplications_BindsTheZoneOnce(t *testing.T) {
	src := &countingSource{inner: promqlfake.New(batchAppEstate())}
	req := batchAppRequest(batchAppEstatePods...)
	viaSource, err := ResolvePodApplications(t.Context(), src, req)
	require.NoError(t, err)
	assert.Equal(t, []promql.Selector{batchAppSel}, src.sels, "one binding, with the request zone")

	plain, err := ResolvePodApplications(t.Context(), promqlfake.New(batchAppEstate()), req)
	require.NoError(t, err)
	assert.Equal(t, plain, viaSource, "a querier without zone routing gives the same answer")
	assert.NotEmpty(t, plain)
}

func TestResolvePodApplications_RendersTheZoneMatchers(t *testing.T) {
	for name, keys := range map[string]promql.LabelKeys{
		"default keys": {},
		"custom keys":  {AZ: "zone", Env: "stage"},
	} {
		t.Run(name, func(t *testing.T) {
			lk := keys.OrDefault()
			fx := batchAppEstate()
			for _, rows := range fx {
				for _, s := range rows {
					delete(s.Metric, "az")
					delete(s.Metric, "env")
					s.Metric[model.LabelName(lk.AZ)] = "zone-a"
					s.Metric[model.LabelName(lk.Env)] = "prod"
				}
			}
			q := promqlfake.New(fx)
			req := batchAppRequest(batchAppEstatePods...)
			req.LabelKeys = keys
			got, err := ResolvePodApplications(t.Context(), q, req)
			require.NoError(t, err)
			assert.Len(t, got, 6)

			issued := q.Issued()
			require.NotEmpty(t, issued)
			for _, is := range issued {
				assert.Contains(t, is.Query, lk.AZ+`="zone-a"`, is.Name)
				assert.Contains(t, is.Query, lk.Env+`="prod"`, is.Name)
				assert.Contains(t, is.Query, `cluster="c1"`, is.Name)
				if keys != (promql.LabelKeys{}) {
					assert.NotContains(t, is.Query, `az="`, is.Name)
					assert.NotContains(t, is.Query, `env="`, is.Name)
				}
			}
		})
	}
}

// recordingClient is a backend client answering from a fake estate and recording
// the name every call carries.
type recordingClient struct {
	inner promql.Querier
	mu    sync.Mutex
	names map[string]int
}

func (c *recordingClient) Instant(ctx context.Context, name, query string, ts time.Time) (model.Vector, error) {
	c.mu.Lock()
	c.names[name]++
	c.mu.Unlock()
	return c.inner.Instant(ctx, name, query, ts)
}

// Through a real Router whose one backend serves every family, the lookup
// reaches the upstream only under fixed ksm query names.
func TestResolvePodApplications_FixedKSMNamesThroughARouter(t *testing.T) {
	tbl, err := promql.SingleBackendTable("http://vm:8428", "", "")
	require.NoError(t, err)
	c := &recordingClient{inner: promqlfake.New(batchAppEstate()), names: map[string]int{}}
	router, err := promql.NewRouter(tbl, nil, func(promql.Backend) (promql.Querier, error) { return c, nil })
	require.NoError(t, err)

	got, err := ResolvePodApplications(t.Context(), router, batchAppRequest(batchAppEstatePods...))
	require.NoError(t, err)
	assert.Len(t, got, 6)

	c.mu.Lock()
	defer c.mu.Unlock()
	chain := controllerChain(ApplicationSourceLabel)
	want := make([]string, 0, len(chain))
	for _, q := range chain {
		want = append(want, string(q))
	}
	names := make([]string, 0, len(c.names))
	for name := range c.names {
		names = append(names, name)
		fam, ok := promql.FamilyOf(promql.Query(name))
		require.True(t, ok, name)
		assert.Equal(t, promql.FamilyKSM, fam, name)
	}
	assert.ElementsMatch(t, want, names)
}

// fakeEstate is the labelStore fixture as promqlfake answers it, keyed by the
// metric name the Query constants equal.
func fakeEstate(s *labelStore) map[promql.Query]model.Vector {
	out := map[promql.Query]model.Vector{}
	for metric, series := range s.series {
		for _, labels := range series {
			m := model.Metric{}
			for k, v := range labels {
				m[model.LabelName(k)] = model.LabelValue(v)
			}
			out[promql.Query(metric)] = append(out[promql.Query(metric)], &model.Sample{Metric: m, Value: 1})
		}
	}
	return out
}

// The batch lookup, the single-pod lookup and the topology build's index
// resolvers answer the same Application for every pod of the request identity.
func TestResolvePodApplications_ThreeWayParity(t *testing.T) {
	for name, fixture := range map[string]func() *labelStore{
		"controller chain":                      podAppFixture,
		"ReplicaSet with two Deployment owners": twoDeploymentOwnersFixture,
	} {
		for _, source := range []ApplicationSource{ApplicationSourceLabel, ApplicationSourceAnnotation} {
			t.Run(name+"/"+string(source), func(t *testing.T) {
				s := fixture()
				index := assertLookupMatchesBatch(t, source, s)

				var pods []string
				for _, labels := range s.series["kube_pod_owner"] {
					if labels["cluster"] == "c1" {
						pods = append(pods, labels["pod"])
					}
				}
				pods = append(pods, "no-owner-at-all")
				req := PodApplicationsRequest{
					Cluster: "c1", AZ: "zone-a", Env: "prod",
					Pods: batchAppPairs(pods...), At: podAppAt, Window: 5 * time.Minute,
					ApplicationSource: source,
				}
				batch, err := ResolvePodApplications(t.Context(), promqlfake.New(fakeEstate(s)), req)
				require.NoError(t, err)

				mc := newClusterResolver(promql.LabelKeys{})
				identity := mc.bucket(promql.QPodOwner, model.Metric{"az": "zone-a", "env": "prod", "cluster": "c1"})
				resolved := 0
				for _, pair := range req.Pods {
					want := index[podNameKey{identity, pair.Namespace, pair.Name}]
					assert.Equal(t, want, batch[pair], "pod %s: batch against index", pair.Name)

					one := podAppRequest(pair.Name)
					one.Env = req.Env
					one.ApplicationSource = source
					single, err := ResolvePodApplication(t.Context(), &labelStore{series: s.series}, one)
					require.NoError(t, err)
					assert.Equal(t, single, batch[pair], "pod %s: batch against single-pod lookup", pair.Name)
					if want != "" {
						resolved++
					}
				}
				assert.Len(t, batch, resolved, "the batch holds only resolved pods")
				assert.NotZero(t, resolved)
			})
		}
	}
}

// instantRecorder records the evaluation instant of every query.
type instantRecorder struct {
	inner promql.Querier
	mu    sync.Mutex
	at    []time.Time
}

func (r *instantRecorder) Instant(ctx context.Context, name, query string, ts time.Time) (model.Vector, error) {
	r.mu.Lock()
	r.at = append(r.at, ts)
	r.mu.Unlock()
	return r.inner.Instant(ctx, name, query, ts)
}

// Every round is evaluated at the request's instant over its window.
func TestResolvePodApplications_EvaluatesAtTheInstantOverTheWindow(t *testing.T) {
	rec := &instantRecorder{inner: promqlfake.New(batchAppEstate())}
	fake := rec.inner.(*promqlfake.Querier)
	req := batchAppRequest(batchAppEstatePods...)
	req.Window = 47 * time.Minute
	_, err := ResolvePodApplications(t.Context(), rec, req)
	require.NoError(t, err)
	require.NotEmpty(t, rec.at)
	for _, at := range rec.at {
		assert.True(t, at.Equal(req.At), "evaluated at %s", at)
	}
	for _, is := range fake.Issued() {
		assert.Contains(t, is.Query, "[47m]", is.Name)
	}
}

// The same request renders the same query strings, so the upstream cache and
// coalescing can serve a repeat.
func TestResolvePodApplications_IdenticalRequestsRenderIdenticalQueries(t *testing.T) {
	issued := func() []string {
		q := promqlfake.New(batchAppEstate())
		_, err := ResolvePodApplications(t.Context(), q, batchAppRequest(batchAppEstatePods...))
		require.NoError(t, err)
		queries := q.Issued()
		out := make([]string, 0, len(queries))
		for _, is := range queries {
			out = append(out, is.Name+" "+is.Query)
		}
		slices.Sort(out)
		return out
	}
	first := issued()
	require.NotEmpty(t, first)
	assert.Equal(t, first, issued())
}

func TestResolvePodApplications_SourceReachesTheReads(t *testing.T) {
	fx := fakeEstate(podAppFixture())
	for source, want := range map[ApplicationSource]string{
		"":                          "label-shop-app",
		ApplicationSourceLabel:      "label-shop-app",
		ApplicationSourceAnnotation: "shop-app",
	} {
		q := promqlfake.New(fx)
		req := PodApplicationsRequest{
			Cluster: "c1", AZ: "zone-a", Env: "prod", Pods: batchAppPairs("web-abc"),
			At: podAppAt, Window: 5 * time.Minute, ApplicationSource: source,
		}
		got, err := ResolvePodApplications(t.Context(), q, req)
		require.NoError(t, err)
		assert.Equal(t, want, got[req.Pods[0]], "source %q", source)
		assert.NotEmpty(t, q.QueriesFor(promql.Query(familyName(source, "deployment"))), "source %q", source)
		assert.Empty(t, q.QueriesFor(promql.Query(familyName(source.other(), "deployment"))), "source %q", source)
	}
}

// A controller marked only in the other source leaves its pods out.
func TestResolvePodApplications_NoFallback(t *testing.T) {
	forEachSource(t, func(t *testing.T, source ApplicationSource) {
		fx := fakeEstate(podAppFixture())
		require.NotEmpty(t, fx[appQuery(source.other(), "Deployment")])
		delete(fx, appQuery(source, "Deployment"))
		q := promqlfake.New(fx)
		req := batchAppRequest("web-abc", "db-0")
		req.At, req.ApplicationSource = podAppAt, source
		got, err := ResolvePodApplications(t.Context(), q, req)
		require.NoError(t, err)
		assert.Equal(t, map[promql.NamePair]string{{Namespace: "shop", Name: "db-0"}: bySource("db-app")[source]}, got)
		for _, f := range source.other().families().all() {
			assert.Empty(t, q.QueriesFor(f.query), string(f.query))
		}
	})
}
