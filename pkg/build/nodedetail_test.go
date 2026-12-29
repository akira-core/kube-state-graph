package build_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/internal/testlog"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

var detailQueries = []promql.Query{
	promql.QNodeDetailPodCPU, promql.QNodeDetailPodMemory, promql.QNodeDetailNodeUsage,
	promql.QNodeDetailNodePressure, promql.QNodeDetailPodPressure, promql.QNodeDetailContainerPressure,
	promql.QNodeDetailContainerUnderPressure, promql.QNodeDetailCPUUnderPressure,
	promql.QNodeDetailMemoryUnderPressure, promql.QNodeDetailIOUnderPressure, promql.QNodeDetailCapacity,
	promql.QNodeDetailMissingSteps,
}

// optionalQueries are the reads a failure of which is named in the body.
var optionalQueries = detailQueries[3:11]

func TestResolveNodeDetail_ThirteenQueriesForAnyPodCount(t *testing.T) {
	for _, pods := range []int{1, 300} {
		u := baseDetail()
		for i := range pods - 1 {
			u.addPod(fmt.Sprintf("p%d", i))
		}
		got := resolveDetail(t, u)
		assert.Len(t, got.Pods, pods)
		assert.Len(t, u.labels, 1)
		asked := make([]promql.Query, 0, len(u.reqs))
		for _, r := range u.reqs {
			asked = append(asked, r.Query)
			assert.Equal(t, "n1", r.Node)
			assert.Equal(t, detailRequest().End, r.At)
			assert.Equal(t, promql.Selector{AZ: []string{"a"}, Env: []string{"prod"}, Cluster: []string{"c1"}}, r.Selector)
		}
		assert.ElementsMatch(t, detailQueries, asked)
		assert.Equal(t, time.Hour+2*time.Minute, u.labels[0].Window, "discovery covers the lookback")
		assert.Equal(t, "a-prod-c1", got.Cluster)
		assert.Equal(t, "n1", got.Node)
		assert.Empty(t, got.FailedInputs)
	}
}

func TestResolveNodeDetail_StepLadder(t *testing.T) {
	const day = 24 * time.Hour
	for _, tc := range []struct{ window, step, lookback time.Duration }{
		{2 * time.Minute, time.Minute, 2 * time.Minute},
		{time.Hour, time.Minute, 2 * time.Minute},
		{300 * time.Minute, time.Minute, 2 * time.Minute},
		{300*time.Minute + time.Second, 2 * time.Minute, 2 * time.Minute},
		{600 * time.Minute, 2 * time.Minute, 2 * time.Minute},
		{600*time.Minute + time.Second, 5 * time.Minute, 5 * time.Minute},
		{day, 5 * time.Minute, 5 * time.Minute},
		{1500*time.Minute + time.Second, 10 * time.Minute, 10 * time.Minute},
		{3000*time.Minute + time.Second, 15 * time.Minute, 15 * time.Minute},
		{75*time.Hour + time.Second, 30 * time.Minute, 30 * time.Minute},
		{150*time.Hour + time.Second, time.Hour, time.Hour},
		{300*time.Hour + time.Second, 2 * time.Hour, 2 * time.Hour},
		{600*time.Hour + time.Second, 6 * time.Hour, 6 * time.Hour},
		{1800*time.Hour + time.Second, 12 * time.Hour, 12 * time.Hour},
		{3600*time.Hour + time.Second, day, day},
		{300 * day, day, day},
		{300*day + time.Second, 2 * day, 2 * day},
		{600*day + time.Second, 3 * day, 3 * day},
		// A fraction of a second is dropped before the step is chosen.
		{300*time.Minute + 750*time.Millisecond, time.Minute, 2 * time.Minute},
		{time.Hour - 250*time.Millisecond, time.Minute, 2 * time.Minute},
	} {
		u := baseDetail()
		req := detailRequest()
		req.Start = req.End.Add(-tc.window)
		_, err := build.ResolveNodeDetail(t.Context(), u.querier(t), req)
		require.NoError(t, err, "window %s", tc.window)
		r := u.reqs[0]
		assert.Equal(t, tc.window.Truncate(time.Second), r.Window, "window %s", tc.window)
		assert.Equal(t, tc.step, r.Step, "window %s", tc.window)
		assert.Equal(t, tc.lookback, r.Lookback, "window %s", tc.window)
	}
}

func TestResolveNodeDetail_Validation(t *testing.T) {
	for name, mutate := range map[string]func(*build.NodeDetailRequest){
		"no node":          func(r *build.NodeDetailRequest) { r.Node = "" },
		"unknown cluster":  func(r *build.NodeDetailRequest) { r.Cluster = "unknown" },
		"control char":     func(r *build.NodeDetailRequest) { r.Env = "a\nb" },
		"no start":         func(r *build.NodeDetailRequest) { r.Start = time.Time{} },
		"no end":           func(r *build.NodeDetailRequest) { r.End = time.Time{} },
		"end before start": func(r *build.NodeDetailRequest) { r.End = r.Start.Add(-time.Hour) },
		"below a step":     func(r *build.NodeDetailRequest) { r.End = r.Start.Add(59 * time.Second) },
		"overflowing": func(r *build.NodeDetailRequest) {
			r.Start = time.Unix(-1<<40, 0)
			r.End = time.Unix(1<<40, 0)
		},
		"label key signal":   func(r *build.NodeDetailRequest) { r.LabelKeys.AZ = "signal" },
		"label key resource": func(r *build.NodeDetailRequest) { r.LabelKeys.Env = "resource" },
		"label key image":    func(r *build.NodeDetailRequest) { r.LabelKeys.AZ = "image" },
	} {
		u := baseDetail()
		req := detailRequest()
		mutate(&req)
		_, err := build.ResolveNodeDetail(t.Context(), u.querier(t), req)
		require.ErrorIs(t, err, build.ErrInvalidNodeDetailRequest, name)
		assert.Empty(t, build.AsReason(err), name)
		assert.Empty(t, u.reqs, name)
		assert.Empty(t, u.labels, name)
	}
}

func TestResolveNodeDetail_RequiredReadFails(t *testing.T) {
	boom := errors.New("dial http://vm:8428: refused")
	for _, q := range []promql.Query{
		promql.QPodInfo, promql.QNodeDetailPodCPU, promql.QNodeDetailPodMemory, promql.QNodeDetailNodeUsage,
	} {
		u := baseDetail()
		if q == promql.QPodInfo {
			u.labelErr = boom
		} else {
			u.errs[q] = boom
		}
		_, err := build.ResolveNodeDetail(t.Context(), u.querier(t), detailRequest())
		require.ErrorIs(t, err, boom, q)
		be, ok := errors.AsType[*build.Error](err)
		require.True(t, ok)
		assert.Equal(t, build.ReasonUpstream, be.Reason)
		assert.Equal(t, string(q), be.Query)
		assert.NotContains(t, be.Message, "http")
	}
}

// forgetUnder removes a resource's figures under pressure, and what derives
// from them, from the node and its pod.
func forgetUnder(n *build.NodeDetailNodeResource, p *build.NodeDetailPodResource) {
	n.UsageUnderPressure, n.UtilizationUnderPressure, n.UnattributedShare = nil, nil, nil
	p.UsageUnderPressure, p.Share, p.ThrottledUnderPressure, p.OtherWaitingPods = nil, nil, nil, nil
	p.PSI.WaitingUnderPressure, p.PSI.StalledUnderPressure = nil, nil
}

// lostWithRead is what a node detail of one pod loses with each optional read.
// Everything else must survive the failure.
var lostWithRead = map[promql.Query]func(*build.NodeDetail, *build.NodeDetailPod){
	promql.QNodeDetailNodePressure: func(d *build.NodeDetail, _ *build.NodeDetailPod) {
		d.NodePSIStatus = build.PressureFailed
		d.CPU.PSI, d.Memory.PSI, d.IO.PSI = build.NodeDetailNodePSI{}, build.NodeDetailNodePSI{}, build.NodeDetailNodePSI{}
	},
	promql.QNodeDetailPodPressure: func(d *build.NodeDetail, p *build.NodeDetailPod) {
		d.PodPSIStatus = build.PressureFailed
		for _, r := range []*build.NodeDetailPodResource{&p.CPU, &p.Memory, &p.IO} {
			r.PSI, r.OtherWaitingPods = build.NodeDetailPSI{}, nil
		}
	},
	promql.QNodeDetailContainerPressure: func(d *build.NodeDetail, p *build.NodeDetailPod) {
		d.ContainerPSIStatus = build.PressureFailed
		p.Containers = []build.NodeDetailContainer{}
	},
	promql.QNodeDetailContainerUnderPressure: func(_ *build.NodeDetail, p *build.NodeDetailPod) {
		c := &p.Containers[0]
		for _, psi := range []*build.NodeDetailPSI{&c.CPU, &c.Memory, &c.IO} {
			psi.WaitingUnderPressure, psi.StalledUnderPressure = nil, nil
		}
	},
	promql.QNodeDetailCPUUnderPressure:    func(d *build.NodeDetail, p *build.NodeDetailPod) { forgetUnder(&d.CPU, &p.CPU) },
	promql.QNodeDetailMemoryUnderPressure: func(d *build.NodeDetail, p *build.NodeDetailPod) { forgetUnder(&d.Memory, &p.Memory) },
	promql.QNodeDetailIOUnderPressure:     func(d *build.NodeDetail, p *build.NodeDetailPod) { forgetUnder(&d.IO, &p.IO) },
	promql.QNodeDetailCapacity: func(d *build.NodeDetail, _ *build.NodeDetailPod) {
		d.CPU.Capacity, d.CPU.UtilizationUnderPressure = nil, nil
		d.Memory.Capacity, d.Memory.UtilizationUnderPressure = nil, nil
	},
}

func TestResolveNodeDetail_OptionalReadFailsAlone(t *testing.T) {
	require.Len(t, lostWithRead, len(optionalQueries))
	for _, q := range optionalQueries {
		t.Run(string(q), func(t *testing.T) {
			want := resolveDetail(t, baseDetail())
			lostWithRead[q](&want, &want.Pods[0])
			want.FailedInputs = []string{strings.TrimPrefix(string(q), "node_detail_")}

			buf := testlog.Capture(t)
			u := baseDetail()
			u.errs[q] = errors.New("dial http://vm:8428: refused")
			assert.Equal(t, want, resolveDetail(t, u))
			assert.Equal(t, 1, countWarns(buf.String()), "the failed read and nothing else: %s", buf)
			assert.Contains(t, buf.String(), "query="+string(q))
			assert.NotContains(t, buf.String(), "vm:8428", "no error chain in the log")
		})
	}
}

func TestResolveNodeDetail_FailedInputsAreSorted(t *testing.T) {
	u := baseDetail()
	for _, q := range optionalQueries {
		u.errs[q] = errors.New("boom")
	}
	got := resolveDetail(t, u)
	assert.Equal(t, []string{
		"capacity", "container_pressure", "container_under_pressure", "cpu_under_pressure",
		"io_under_pressure", "memory_under_pressure", "node_pressure", "pod_pressure",
	}, got.FailedInputs)
}

func TestResolveNodeDetail_EndedContextDuringOptionalRead(t *testing.T) {
	for _, tc := range []struct {
		reason build.Reason
		want   error
	}{
		{build.ReasonCanceled, context.Canceled},
		{build.ReasonTimeout, context.DeadlineExceeded},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		if tc.reason == build.ReasonTimeout {
			ctx, cancel = context.WithTimeout(t.Context(), 30*time.Millisecond)
		}
		defer cancel()
		u := baseDetail()
		var answered atomic.Bool
		u.hook[promql.QNodeDetailCapacity] = func(ctx context.Context) (model.Vector, error) {
			if tc.reason == build.ReasonCanceled {
				cancel()
			}
			<-ctx.Done()
			answered.Store(true)
			return nil, ctx.Err()
		}
		_, err := build.ResolveNodeDetail(ctx, u.querier(t), detailRequest())
		require.ErrorIs(t, err, tc.want)
		assert.Equal(t, tc.reason, build.AsReason(err))
		assert.True(t, answered.Load())
	}
}

func TestResolveNodeDetail_Outcomes(t *testing.T) {
	over := func(u *detailUpstream) {
		many(u, promql.QNodeDetailPodPressure, "cpu_waiting", build.MaxNodeDetailPods+1)
	}
	noUsage := func(u *detailUpstream) {
		delete(u.vecs, promql.QNodeDetailPodCPU)
		delete(u.vecs, promql.QNodeDetailPodMemory)
	}
	nothing := func(u *detailUpstream) {
		noUsage(u)
		u.rows = nil
		delete(u.vecs, promql.QNodeDetailNodeUsage)
		u.signal(promql.QNodeDetailNodeUsage, promql.SignalSteps, detailSteps)
	}
	// The fixture's own pod is one of the n.
	listed := func(n int) func(*detailUpstream) {
		return func(u *detailUpstream) {
			for i := range n - 1 {
				u.rows = append(u.rows, podRow("a", fmt.Sprintf("d%d", i), "u", false))
			}
		}
	}
	containers := func(n int) func(*detailUpstream) {
		return func(u *detailUpstream) {
			delete(u.vecs, promql.QNodeDetailContainerPressure)
			for i := range n {
				u.container(promql.QNodeDetailContainerPressure, "cpu_waiting", "a", "x", fmt.Sprintf("c%d", i), 1)
			}
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*detailUpstream)
		want   error
		reason build.Reason
	}{
		{name: "mistyped node", mutate: nothing, want: build.ErrNodeNotObserved, reason: build.ReasonNodeNotObserved},
		{name: "pods without usage", mutate: noUsage, want: build.ErrNoUsageSeries, reason: build.ReasonNoUsageSeries},
		{name: "pods with memory usage only", mutate: func(u *detailUpstream) { delete(u.vecs, promql.QNodeDetailPodCPU) }},
		{name: "node with memory usage only", mutate: func(u *detailUpstream) {
			nothing(u)
			u.signal(promql.QNodeDetailNodeUsage, promql.ResourceMemory, 5000)
		}},
		{name: "1001 pods in one signal", mutate: over, want: build.ErrTooManySeries, reason: build.ReasonTooManySeries},
		{name: "1000 pods listed", mutate: listed(build.MaxNodeDetailPods)},
		{name: "1001 pods only discovery lists", mutate: listed(build.MaxNodeDetailPods + 1), want: build.ErrTooManySeries, reason: build.ReasonTooManySeries},
		{name: "discovery over the label limit", mutate: func(u *detailUpstream) {
			u.labelErr = fmt.Errorf("prom label query: result count 10001 %w 10000", promql.ErrLabelQueryLimit)
		}, want: build.ErrTooManySeries, reason: build.ReasonTooManySeries},
		{name: "1800 containers", mutate: containers(1800)},
		{name: "5000 containers", mutate: containers(5000)},
		{name: "5001 containers in one signal", mutate: containers(5001), want: build.ErrTooManySeries, reason: build.ReasonTooManySeries},
		{name: "5001 containers across signals", mutate: func(u *detailUpstream) {
			containers(5000)(u)
			u.container(promql.QNodeDetailContainerPressure, "io_waiting", "a", "x", "extra", 1)
		}, want: build.ErrTooManySeries, reason: build.ReasonTooManySeries},
		{name: "bound beats no usage", mutate: func(u *detailUpstream) { noUsage(u); over(u) }, want: build.ErrTooManySeries, reason: build.ReasonTooManySeries},
		{name: "bound beats not observed", mutate: func(u *detailUpstream) { nothing(u); over(u) }, want: build.ErrTooManySeries, reason: build.ReasonTooManySeries},
		{name: "required failure beats the label limit", mutate: func(u *detailUpstream) {
			u.labelErr = promql.ErrLabelQueryLimit
			u.errs[promql.QNodeDetailPodCPU] = errors.New("boom")
		}, reason: build.ReasonUpstream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := baseDetail()
			tc.mutate(u)
			_, err := build.ResolveNodeDetail(t.Context(), u.querier(t), detailRequest())
			if tc.reason == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Equal(t, tc.reason, build.AsReason(err))
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
				be, ok := errors.AsType[*build.Error](err)
				require.True(t, ok)
				assert.Empty(t, be.Query)
				assert.NotEmpty(t, be.Message)
			}
		})
	}
}

// Every read answers with all of its signals, as a real node of that size does:
// the bound is on one signal, not on a read's rows.
func TestResolveNodeDetail_ContainerBoundCountsListedContainers(t *testing.T) {
	u := baseDetail()
	for i := range 599 {
		u.addPod(fmt.Sprintf("p%d", i))
	}
	for _, q := range []promql.Query{
		promql.QNodeDetailPodPressure, promql.QNodeDetailContainerPressure, promql.QNodeDetailContainerUnderPressure,
	} {
		delete(u.vecs, q)
	}
	for _, r := range []string{promql.ResourceCPU, promql.ResourceMemory, promql.ResourceIO} {
		for _, k := range []string{promql.SignalWaiting, promql.SignalStalled} {
			signal := promql.ResourceSignal(r, k)
			for _, p := range u.rows {
				u.pod(promql.QNodeDetailPodPressure, signal, "a", p["pod"], 1)
				for _, c := range []string{"a", "b", "c"} {
					u.container(promql.QNodeDetailContainerPressure, signal, "a", p["pod"], c, 1)
					u.container(promql.QNodeDetailContainerUnderPressure, signal, "a", p["pod"], c, 1)
				}
			}
		}
	}
	got := resolveDetail(t, u)
	total := 0
	for _, p := range got.Pods {
		total += len(p.Containers)
	}
	assert.Len(t, got.Pods, 600)
	assert.Equal(t, 1800, total)
}

// A chart may drop kube-state-metrics' uid label. The rows still say which pods
// ran on the node.
func TestResolveNodeDetail_RowsWithoutUID(t *testing.T) {
	u := baseDetail()
	u.rows = []map[string]string{podRow("a", "x", "", true), podRow("a", "quiet", "", false)}
	got := resolveDetail(t, u)
	require.Len(t, got.Pods, 2)
	x, quiet := detailPod(t, got, "x"), detailPod(t, got, "quiet")
	assert.True(t, x.HostNetwork)
	assert.False(t, quiet.HostNetwork)
	assert.Nil(t, quiet.CPU.Usage)
	for _, p := range got.Pods {
		assert.NotNil(t, p.UIDs)
		assert.Empty(t, p.UIDs)
	}

	u.rows = append(u.rows, podRow("a", "x", "uid-x", false), podRow("", "x", "u", true), podRow("a", "", "u", true))
	got = resolveDetail(t, u)
	require.Len(t, got.Pods, 2)
	assert.Equal(t, []string{"uid-x"}, detailPod(t, got, "x").UIDs)
	assert.True(t, detailPod(t, got, "x").HostNetwork)

	for _, q := range []promql.Query{promql.QNodeDetailPodCPU, promql.QNodeDetailPodMemory, promql.QNodeDetailNodeUsage} {
		delete(u.vecs, q)
	}
	u.rows = []map[string]string{podRow("a", "x", "", true)}
	_, err := build.ResolveNodeDetail(t.Context(), u.querier(t), detailRequest())
	require.ErrorIs(t, err, build.ErrNoUsageSeries)
}

func TestResolveNodeDetail_IdleNode(t *testing.T) {
	u := baseDetail()
	u.rows = nil
	delete(u.vecs, promql.QNodeDetailPodCPU)
	delete(u.vecs, promql.QNodeDetailPodMemory)
	got := resolveDetail(t, u)
	assert.NotNil(t, got.Pods)
	assert.Empty(t, got.Pods)
	figure(t, 8, got.CPU.Usage)
	figure(t, 1, got.CPU.UnattributedShare)
}

func TestResolveNodeDetail_ResultsDoNotShareTheCache(t *testing.T) {
	tbl, err := promql.SingleBackendTable("http://vm:8428", "", "")
	require.NoError(t, err)
	c := &detailClient{vecs: baseDetail().vecs}
	router, err := promql.NewRouter(tbl, nil, func(promql.Backend) (promql.Querier, error) { return c, nil })
	require.NoError(t, err)

	first, err := build.ResolveNodeDetail(t.Context(), router, detailRequest())
	require.NoError(t, err)
	want, err := build.ResolveNodeDetail(t.Context(), router, detailRequest())
	require.NoError(t, err)
	require.Equal(t, int32(13), c.calls.Load(), "the second call is served from the cache")

	p := &first.Pods[0]
	p.UIDs[0] = "changed"
	*p.CPU.Usage, *p.CPU.PSI.Waiting, *first.CPU.Capacity, *first.CPU.PSI.Waiting = 1, 2, 3, 4
	p.Containers[0].Name = "changed"
	got, err := build.ResolveNodeDetail(t.Context(), router, detailRequest())
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

// A zone no store declares is answered like a node nobody knows, not as a failed
// read.
func TestResolveNodeDetail_UnmatchedZone(t *testing.T) {
	tbl, err := promql.NewTable([]promql.Backend{promql.NewBackend("zone-a", "http://vm:8428", promql.Families, []string{"a"}, "", "")})
	require.NoError(t, err)
	c := &detailClient{vecs: baseDetail().vecs}
	router, err := promql.NewRouter(tbl, nil, func(promql.Backend) (promql.Querier, error) { return c, nil })
	require.NoError(t, err)

	req := detailRequest()
	req.AZ = "zone-z"
	_, err = build.ResolveNodeDetail(t.Context(), router, req)
	require.ErrorIs(t, err, build.ErrNodeNotObserved)
	assert.Equal(t, build.ReasonNodeNotObserved, build.AsReason(err))
	assert.Zero(t, c.calls.Load())

	req.AZ = "a"
	_, err = build.ResolveNodeDetail(t.Context(), router, req)
	require.NoError(t, err)
}

// detailClient answers a router's instant queries, the label query with one
// pod row.
type detailClient struct {
	vecs  map[promql.Query]model.Vector
	calls atomic.Int32
}

func (c *detailClient) QueryRange(context.Context, string, string, promql.Range) (model.Matrix, error) {
	return nil, errors.New("a node detail issues no range query")
}

func (c *detailClient) Instant(_ context.Context, name, _ string, _ time.Time) (model.Vector, error) {
	c.calls.Add(1)
	if name == promql.QueryNameLabelQuery {
		return model.Vector{{Metric: model.Metric{"namespace": "a", "pod": "x", "uid": "uid-x"}, Value: 1}}, nil
	}
	return c.vecs[promql.Query(name)], nil
}

func TestResolveNodeDetail_UpstreamOrderDoesNotMatter(t *testing.T) {
	shuffleFixture := func() *detailUpstream {
		u := baseDetail()
		u.addPod("b")
		u.addPod("c")
		u.pod(promql.QNodeDetailCPUUnderPressure, promql.SignalUsage, "a", "b", 0.4)
		u.pod(promql.QNodeDetailCPUUnderPressure, promql.SignalUsage, "a", "c", 0.7)
		u.container(promql.QNodeDetailContainerPressure, "cpu_waiting", "a", "x", "zz", 1)
		u.rows = append(u.rows, podRow("a", "x", "uid-0", true))
		return u
	}
	want := resolveDetail(t, shuffleFixture())
	names := make([]string, 0, len(want.Pods))
	for _, p := range want.Pods {
		names = append(names, p.Name)
	}
	assert.Equal(t, []string{"b", "c", "x"}, names)
	assert.Equal(t, []string{"uid-0", "uid-x"}, want.Pods[2].UIDs)
	assert.True(t, want.Pods[2].HostNetwork)
	for range 20 {
		u := shuffleFixture()
		rand.Shuffle(len(u.rows), func(i, j int) { u.rows[i], u.rows[j] = u.rows[j], u.rows[i] })
		for _, v := range u.vecs {
			rand.Shuffle(len(v), func(i, j int) { v[i], v[j] = v[j], v[i] })
		}
		assert.Equal(t, want, resolveDetail(t, u))
	}
	assert.True(t, slices.IsSortedFunc(want.Pods[2].Containers, func(a, b build.NodeDetailContainer) int {
		return strings.Compare(a.Name, b.Name)
	}))
}
