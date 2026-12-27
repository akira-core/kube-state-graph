package build_test

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/build/mocks"
	"github.com/akira-core/kube-state-graph/pkg/internal/testlog"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

var pressureQueries = []promql.Query{
	promql.QNodeUsageCPUPressure, promql.QNodeUsageMemoryPressure,
	promql.QNodeUsageIOPressure, promql.QNodeUsageCPUThrottling,
}

func pressureRequest() build.NodePodUsageRequest {
	req := usageRequest()
	req.ResolvePressure = true
	return req
}

func podSignal(signal, pod string, values ...float64) *model.SampleStream {
	return series(map[string]string{"namespace": "shop", "pod": pod, promql.SignalLabel: signal}, values...)
}

func nodeSignal(signal string, values ...float64) *model.SampleStream {
	return series(map[string]string{"node": "n1", promql.SignalLabel: signal}, values...)
}

func counterSeries(values ...float64) *model.SampleStream {
	return series(map[string]string{promql.SignalLabel: promql.SignalCounterMax}, values...)
}

// pressureUpstream is fullUpstream with every pressure series for the pod
// shop/web and for the node.
func pressureUpstream() *usageUpstream {
	u := fullUpstream()
	u.mats[promql.QNodeUsageCPUPressure] = model.Matrix{
		podSignal(promql.SignalWaiting, "web", 0.25), podSignal(promql.SignalStalled, "web", 0.1),
		nodeSignal(promql.SignalNodeWaiting, 0.5), counterSeries(12),
	}
	u.mats[promql.QNodeUsageMemoryPressure] = model.Matrix{
		podSignal(promql.SignalWaiting, "web", 0.02), podSignal(promql.SignalStalled, "web", 0.01),
		nodeSignal(promql.SignalNodeWaiting, 0.04), nodeSignal(promql.SignalNodeStalled, 0.03),
	}
	u.mats[promql.QNodeUsageIOPressure] = model.Matrix{
		podSignal(promql.SignalWaiting, "web", 0.3), podSignal(promql.SignalStalled, "web", 0.2),
		nodeSignal(promql.SignalNodeWaiting, 0.6), nodeSignal(promql.SignalNodeStalled, 0.4),
	}
	u.mats[promql.QNodeUsageCPUThrottling] = model.Matrix{podSeries("shop", "web", 0.75)}
	return u
}

func resolvePressure(t *testing.T, u *usageUpstream) build.NodePodUsage {
	t.Helper()
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), pressureRequest())
	require.NoError(t, err)
	return got
}

func podNamed(t *testing.T, got build.NodePodUsage, name string) build.PodUsage {
	t.Helper()
	i := slices.IndexFunc(got.Pods, func(p build.PodUsage) bool { return p.Pod == name })
	require.GreaterOrEqual(t, i, 0, "pod %s", name)
	return got.Pods[i]
}

func rangeQueries(u *usageUpstream) []promql.Query {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]promql.Query, len(u.ranges))
	for i, r := range u.ranges {
		out[i] = r.Query
	}
	slices.Sort(out)
	return out
}

func TestResolveNodePodUsage_PressureOptInOff(t *testing.T) {
	u := pressureUpstream()
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.NoError(t, err)

	assert.Len(t, u.labels, 1)
	want := nodeUsageQueries()
	slices.Sort(want)
	assert.Equal(t, want, rangeQueries(u))
	assert.Equal(t, build.PressureNotRequested, got.PodPressureStatus)
	assert.Equal(t, build.NodePressure{}, got.NodePressure)
	for _, p := range got.Pods {
		assert.Equal(t, build.PodPressure{}, p.Pressure)
	}
}

func TestResolveNodePodUsage_PressureOptInOnIssuesFourMoreQueries(t *testing.T) {
	u := pressureUpstream()
	req := pressureRequest()
	req.LabelKeys = promql.LabelKeys{AZ: "zone", Env: "tier"}
	_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), req)
	require.NoError(t, err)

	assert.Len(t, u.labels, 1)
	want := append(nodeUsageQueries(), pressureQueries...)
	slices.Sort(want)
	assert.Equal(t, want, rangeQueries(u))
	for _, r := range u.ranges {
		assert.Equal(t, "n1", r.Node)
		assert.Equal(t, 2*time.Minute, r.Window)
		assert.Equal(t, req.LabelKeys, r.LabelKeys)
		assert.Equal(t, promql.Selector{AZ: []string{"a"}, Env: []string{"prod"}, Cluster: []string{"c1"}}, r.Selector)
		assert.Equal(t, promql.Range{Start: usageStart, End: usageEnd, Step: time.Minute}, r.Range)
	}
}

func TestResolveNodePodUsage_PressureSeries(t *testing.T) {
	got := resolvePressure(t, pressureUpstream())

	node := got.NodePressure
	assert.Equal(t, build.PressureAvailable, node.Status)
	assert.Equal(t, []float64{0.5}, values(node.CPUWaiting))
	assert.Equal(t, []float64{0.04}, values(node.MemoryWaiting))
	assert.Equal(t, []float64{0.03}, values(node.MemoryStalled))
	assert.Equal(t, []float64{0.6}, values(node.IOWaiting))
	assert.Equal(t, []float64{0.4}, values(node.IOStalled))

	assert.Equal(t, build.PressureAvailable, got.PodPressureStatus)
	web := podNamed(t, got, "web").Pressure
	assert.Equal(t, []float64{0.25}, values(web.CPUWaiting))
	assert.Equal(t, []float64{0.1}, values(web.CPUStalled))
	assert.Equal(t, []float64{0.02}, values(web.MemoryWaiting))
	assert.Equal(t, []float64{0.01}, values(web.MemoryStalled))
	assert.Equal(t, []float64{0.3}, values(web.IOWaiting))
	assert.Equal(t, []float64{0.2}, values(web.IOStalled))
	assert.Equal(t, []float64{0.75}, values(web.CPUThrottledRatio))
	assert.Equal(t, usageStart, web.CPUWaiting[0].At)

	other := podNamed(t, got, "kube-proxy-x").Pressure
	for _, s := range [][]build.UsagePoint{
		other.CPUWaiting, other.CPUStalled, other.MemoryWaiting, other.MemoryStalled,
		other.IOWaiting, other.IOStalled, other.CPUThrottledRatio,
	} {
		assert.NotNil(t, s)
		assert.Empty(t, s, "a pod without a series carries an empty one")
	}
}

func TestResolveNodePodUsage_PressurePodWithoutCPULimit(t *testing.T) {
	u := pressureUpstream()
	delete(u.mats, promql.QNodeUsageCPUThrottling)
	got := resolvePressure(t, u)
	assert.Empty(t, podNamed(t, got, "web").Pressure.CPUThrottledRatio)
	assert.Equal(t, build.PressureAvailable, got.PodPressureStatus)
}

func TestResolveNodePodUsage_PressurePointsAreUnaltered(t *testing.T) {
	u := pressureUpstream()
	u.mats[promql.QNodeUsageIOPressure] = model.Matrix{
		podSignal(promql.SignalWaiting, "web", 1.12, math.NaN(), math.Inf(1), 0),
		nodeSignal(promql.SignalNodeWaiting, 1.12, math.NaN()),
	}
	u.mats[promql.QNodeUsageCPUThrottling] = model.Matrix{podSeries("shop", "web", math.NaN(), 0.5)}
	got := resolvePressure(t, u)
	web := podNamed(t, got, "web").Pressure
	assert.Equal(t, []float64{1.12, 0}, values(web.IOWaiting))
	assert.Equal(t, []float64{0.5}, values(web.CPUThrottledRatio))
	assert.Equal(t, []float64{1.12}, values(got.NodePressure.IOWaiting))
}

func TestResolveNodePodUsage_PressureStatus(t *testing.T) {
	podOnly := func(pod ...*model.SampleStream) map[promql.Query]model.Matrix {
		return map[promql.Query]model.Matrix{promql.QNodeUsageCPUPressure: pod}
	}
	waiting := podSignal(promql.SignalWaiting, "web", 0)
	for name, tc := range map[string]struct {
		mats      map[promql.Query]model.Matrix
		node, pod build.PressureStatus
	}{
		"store without node pressure": {podOnly(waiting, counterSeries(3)), build.PressureAbsent, build.PressureAvailable},
		"kernel without pressure information": {
			podOnly(waiting, counterSeries(0, 0, 0)), build.PressureAbsent, build.PressureAllZero,
		},
		"counter above zero at one step": {
			podOnly(waiting, counterSeries(0, 2, 0)), build.PressureAbsent, build.PressureAvailable,
		},
		"node pressure only": {
			podOnly(nodeSignal(promql.SignalNodeWaiting, 0.1)), build.PressureAvailable, build.PressureAbsent,
		},
		"throttling is not pressure data": {
			map[promql.Query]model.Matrix{promql.QNodeUsageCPUThrottling: {podSeries("shop", "web", 0.5)}},
			build.PressureAbsent, build.PressureAbsent,
		},
		"nothing": {nil, build.PressureAbsent, build.PressureAbsent},
	} {
		t.Run(name, func(t *testing.T) {
			u := fullUpstream()
			for q, m := range tc.mats {
				u.mats[q] = m
			}
			got := resolvePressure(t, u)
			assert.Equal(t, tc.node, got.NodePressure.Status, "node")
			assert.Equal(t, tc.pod, got.PodPressureStatus, "pod")
			assert.NotNil(t, got.NodePressure.CPUWaiting)
		})
	}
}

func TestResolveNodePodUsage_PressureQueryFailureDegrades(t *testing.T) {
	baseline, err := build.ResolveNodePodUsage(t.Context(), fullUpstream().querier(t), usageRequest())
	require.NoError(t, err)

	for _, failing := range pressureQueries {
		t.Run(string(failing), func(t *testing.T) {
			buf := testlog.Capture(t)
			u := pressureUpstream()
			u.errs = map[promql.Query]error{failing: errors.New("boom http://secret:8428")}
			got := resolvePressure(t, u)

			wantNode := build.PressureFailed
			if failing == promql.QNodeUsageCPUThrottling {
				wantNode = build.PressureAvailable
			}
			assert.Equal(t, wantNode, got.NodePressure.Status)
			assert.Equal(t, build.PressureFailed, got.PodPressureStatus)

			web := podNamed(t, got, "web").Pressure
			assert.Equal(t, failing == promql.QNodeUsageCPUPressure, len(web.CPUWaiting) == 0)
			assert.Equal(t, failing == promql.QNodeUsageMemoryPressure, len(web.MemoryWaiting) == 0)
			assert.Equal(t, failing == promql.QNodeUsageIOPressure, len(web.IOWaiting) == 0)
			assert.Equal(t, failing == promql.QNodeUsageCPUThrottling, len(web.CPUThrottledRatio) == 0)

			assert.Equal(t, baseline.NodeUsage, got.NodeUsage)
			require.Len(t, got.Pods, len(baseline.Pods))
			for i, p := range got.Pods {
				p.Pressure = build.PodPressure{}
				assert.Equal(t, baseline.Pods[i], p, "usage series are intact")
			}

			out := buf.String()
			assert.Equal(t, 1, strings.Count(out, "level=WARN"))
			assert.Contains(t, out, "query="+string(failing))
			assert.NotContains(t, out, "secret")
		})
	}
}

// pressureBlocked answers the usage reads at once and holds every pressure
// read until its context ends.
func pressureBlocked(t *testing.T, blocked *atomic.Int32) *mocks.MockNodeUsageQuerier {
	u := fullUpstream()
	m := mocks.NewMockNodeUsageQuerier(t)
	m.EXPECT().QueryLabels(mock.Anything, mock.Anything).Return(u.rows, nil).Maybe()
	m.EXPECT().QueryRange(mock.Anything, mock.Anything).RunAndReturn(
		func(ctx context.Context, req promql.RangeQuery) (model.Matrix, error) {
			if slices.Contains(pressureQueries, req.Query) {
				blocked.Add(1)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return u.mats[req.Query], nil
		}).Maybe()
	return m
}

func TestResolveNodePodUsage_PressureCallerCancels(t *testing.T) {
	var blocked atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	q := pressureBlocked(t, &blocked)
	done := make(chan error, 1)
	go func() {
		got, err := build.ResolveNodePodUsage(ctx, q, pressureRequest())
		assert.Equal(t, build.NodePodUsage{}, got)
		done <- err
	}()
	require.Eventually(t, func() bool { return blocked.Load() == 4 }, time.Second, time.Millisecond)
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("request did not return after cancellation")
	}
}

// A failed usage read cancels the pressure reads and is the error returned.
func TestResolveNodePodUsage_PressureIsCancelledByAUsageFailure(t *testing.T) {
	var blocked atomic.Int32
	boom := errors.New("boom")
	m := mocks.NewMockNodeUsageQuerier(t)
	m.EXPECT().QueryLabels(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	m.EXPECT().QueryRange(mock.Anything, mock.Anything).RunAndReturn(
		func(ctx context.Context, req promql.RangeQuery) (model.Matrix, error) {
			if req.Query == promql.QContainerMemoryWorkingSet {
				return nil, boom
			}
			blocked.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		}).Maybe()
	_, err := build.ResolveNodePodUsage(t.Context(), m, pressureRequest())
	require.ErrorIs(t, err, boom)
}

func signalSeries(signal string, n int) model.Matrix {
	m := make(model.Matrix, n)
	for i := range m {
		m[i] = podSignal(signal, "p-"+strconv.Itoa(i), 1)
	}
	return m
}

func TestResolveNodePodUsage_PressureSeriesBound(t *testing.T) {
	t.Run("signals are counted separately", func(t *testing.T) {
		u := pressureUpstream()
		u.mats[promql.QNodeUsageCPUPressure] = append(signalSeries(promql.SignalWaiting, 600), signalSeries(promql.SignalStalled, 600)...)
		resolvePressure(t, u)
	})

	for _, q := range pressureQueries {
		t.Run(string(q)+" over the bound", func(t *testing.T) {
			u := pressureUpstream()
			signal := promql.SignalWaiting
			if q == promql.QNodeUsageCPUThrottling {
				signal = ""
			}
			u.mats[q] = signalSeries(signal, 101)
			req := pressureRequest()
			req.MaxSeries = 100
			_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), req)
			require.Error(t, err)
			assert.Contains(t, err.Error(), string(q)+" returned 101 series, above the 100 bound")
		})
	}

	t.Run("fixed order", func(t *testing.T) {
		u := pressureUpstream()
		u.mats[promql.QNodeUsageCPUThrottling] = signalSeries("", 104)
		u.mats[promql.QNodeUsageIOPressure] = signalSeries(promql.SignalWaiting, 103)
		u.mats[promql.QNodeUsageMemoryPressure] = signalSeries(promql.SignalStalled, 102)
		req := pressureRequest()
		req.MaxSeries = 100
		for range 20 {
			_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), req)
			require.Error(t, err)
			assert.Contains(t, err.Error(), string(promql.QNodeUsageMemoryPressure)+" returned 102 series")
		}
		// The eight usage queries come first.
		u.mats[promql.QNodeRootNetworkTransmit] = make(model.Matrix, 101)
		for i := range u.mats[promql.QNodeRootNetworkTransmit] {
			u.mats[promql.QNodeRootNetworkTransmit][i] = ifaceSeries("cali"+strconv.Itoa(i), 1)
		}
		_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), string(promql.QNodeRootNetworkTransmit)+" returned 101 series")
	})
}

func TestResolveNodePodUsage_PressureAddsNoPod(t *testing.T) {
	u := pressureUpstream()
	u.mats[promql.QNodeUsageCPUPressure] = append(u.mats[promql.QNodeUsageCPUPressure], podSignal(promql.SignalWaiting, "ghost", 1))
	got := resolvePressure(t, u)
	assert.Len(t, got.Pods, 2)
}

func TestResolveNodePodUsage_PressureDoesNotDecideTheOutcome(t *testing.T) {
	t.Run("pressure without usage", func(t *testing.T) {
		u := pressureUpstream()
		delete(u.mats, promql.QContainerCPUUsage)
		delete(u.mats, promql.QContainerMemoryWorkingSet)
		_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), pressureRequest())
		require.ErrorIs(t, err, build.ErrNoUsageSeries)
	})
	t.Run("pressure does not observe the node", func(t *testing.T) {
		u := pressureUpstream()
		u.rows = nil
		for _, q := range nodeUsageQueries() {
			delete(u.mats, q)
		}
		_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), pressureRequest())
		require.ErrorIs(t, err, build.ErrNodeNotObserved)
	})
}

// Through a real Router, the opt-in adds observations only under the four
// fixed pressure names.
func TestResolveNodePodUsage_PressureSelfMetricNamesAreFixed(t *testing.T) {
	tbl, err := promql.SingleBackendTable("http://vm:8428", "", "")
	require.NoError(t, err)
	c := &namingClient{names: map[string]int{}}
	router, err := promql.NewRouter(tbl, nil, func(promql.Backend) (promql.Querier, error) { return c, nil })
	require.NoError(t, err)

	_, err = build.ResolveNodePodUsage(t.Context(), router, pressureRequest())
	require.NoError(t, err)

	want := map[string]int{promql.QueryNameLabelQuery: 1}
	for _, q := range append(nodeUsageQueries(), pressureQueries...) {
		want[string(q)] = 1
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	assert.Equal(t, want, c.names)
}

func TestResolveNodePodUsage_PressureDeterministic(t *testing.T) {
	a := resolvePressure(t, pressureUpstream())
	shuffled := pressureUpstream()
	for _, m := range shuffled.mats {
		slices.Reverse(m)
	}
	assert.Equal(t, a, resolvePressure(t, shuffled))
}
