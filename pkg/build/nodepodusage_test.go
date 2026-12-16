package build_test

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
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
	"github.com/akira-core/kube-state-graph/pkg/internal/testlog"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

var (
	usageStart = time.Date(2026, 9, 15, 11, 0, 0, 0, time.UTC)
	usageEnd   = usageStart.Add(time.Hour)
)

func usageRequest() build.NodePodUsageRequest {
	return build.NodePodUsageRequest{
		Cluster: "c1", AZ: "a", Env: "prod", Node: "n1",
		Start: usageStart, End: usageEnd, Step: time.Minute,
	}
}

// usageUpstream is the canned upstream a test drives the generated mock with.
type usageUpstream struct {
	rows []map[string]string
	mats map[promql.Query]model.Matrix
	errs map[promql.Query]error
	// labelErr fails the discovery query.
	labelErr error
	// block makes every range query wait for its context to end.
	block bool

	mu     sync.Mutex
	labels []promql.LabelQuery
	ranges []promql.RangeQuery
}

func (u *usageUpstream) querier(t *testing.T) *mocks.MockNodeUsageQuerier {
	m := mocks.NewMockNodeUsageQuerier(t)
	m.EXPECT().QueryLabels(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req promql.LabelQuery) ([]map[string]string, error) {
			u.mu.Lock()
			u.labels = append(u.labels, req)
			u.mu.Unlock()
			if u.labelErr != nil {
				return nil, u.labelErr
			}
			return u.rows, nil
		}).Maybe()
	m.EXPECT().QueryRange(mock.Anything, mock.Anything).RunAndReturn(
		func(ctx context.Context, req promql.RangeQuery) (model.Matrix, error) {
			u.mu.Lock()
			u.ranges = append(u.ranges, req)
			u.mu.Unlock()
			if u.block {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			if err := u.errs[req.Query]; err != nil {
				return nil, err
			}
			return u.mats[req.Query], nil
		}).Maybe()
	return m
}

func podRow(ns, pod, uid string, hostNetwork bool) map[string]string {
	hn := "false"
	if hostNetwork {
		hn = "true"
	}
	return map[string]string{"namespace": ns, "pod": pod, "uid": uid, "host_network": hn, "node": "n1"}
}

func series(labels map[string]string, values ...float64) *model.SampleStream {
	s := &model.SampleStream{Metric: model.Metric{}}
	for k, v := range labels {
		s.Metric[model.LabelName(k)] = model.LabelValue(v)
	}
	for i, v := range values {
		at := usageStart.Add(time.Duration(i) * time.Minute)
		s.Values = append(s.Values, model.SamplePair{Timestamp: model.TimeFromUnixNano(at.UnixNano()), Value: model.SampleValue(v)})
	}
	return s
}

func podSeries(ns, pod string, values ...float64) *model.SampleStream {
	return series(map[string]string{"namespace": ns, "pod": pod}, values...)
}

func ifaceSeries(iface string, values ...float64) *model.SampleStream {
	return series(map[string]string{"node": "n1", "interface": iface}, values...)
}

func nodeSeries(values ...float64) *model.SampleStream {
	return series(map[string]string{"node": "n1"}, values...)
}

func values(points []build.UsagePoint) []float64 {
	out := make([]float64, len(points))
	for i, p := range points {
		out[i] = p.Value
	}
	return out
}

// fullUpstream is a node with one ordinary pod, one host-network pod, node
// series on two interfaces and a transmit series on one of them only.
func fullUpstream() *usageUpstream {
	return &usageUpstream{
		rows: []map[string]string{
			podRow("shop", "web", "u1", false),
			podRow("kube-system", "kube-proxy-x", "u2", true),
		},
		mats: map[promql.Query]model.Matrix{
			promql.QContainerCPUUsage:         {podSeries("shop", "web", 0.5, 0.5), podSeries("kube-system", "kube-proxy-x", 0.1)},
			promql.QContainerMemoryWorkingSet: {podSeries("shop", "web", 100), podSeries("kube-system", "kube-proxy-x", 50)},
			promql.QContainerNetworkReceive:   {podSeries("shop", "web", 150), podSeries("kube-system", "kube-proxy-x", 9999)},
			promql.QContainerNetworkTransmit:  {podSeries("shop", "web", 30), podSeries("kube-system", "kube-proxy-x", 9999)},
			promql.QNodeRootCPUUsage:          {nodeSeries(2.0)},
			promql.QNodeRootMemoryWorkingSet:  {nodeSeries(4096)},
			promql.QNodeRootNetworkReceive:    {ifaceSeries("eth0", 1000), ifaceSeries("cali1234", 400)},
			promql.QNodeRootNetworkTransmit:   {ifaceSeries("eth0", 800)},
		},
	}
}

func TestResolveNodePodUsage_AssemblesPodsAndNode(t *testing.T) {
	u := fullUpstream()
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.NoError(t, err)

	assert.Equal(t, "a-prod-c1", got.Cluster)
	assert.Equal(t, "n1", got.Node)
	assert.Equal(t, usageStart, got.Start)
	assert.Equal(t, usageEnd, got.End)
	assert.Equal(t, time.Minute, got.Step)
	assert.Equal(t, 2*time.Minute, got.Lookback)

	require.Len(t, got.Pods, 2)
	proxy, web := got.Pods[0], got.Pods[1]
	assert.Equal(t, "kube-system/kube-proxy-x", proxy.Namespace+"/"+proxy.Pod, "ordered by namespace")
	assert.True(t, proxy.HostNetwork)
	assert.Empty(t, proxy.NetworkReceiveBytesPerSecond, "host-network traffic is withheld")
	assert.Empty(t, proxy.NetworkTransmitBytesPerSecond)
	assert.Equal(t, []float64{0.1}, values(proxy.CPUCores))
	assert.Equal(t, []float64{50}, values(proxy.MemoryWorkingSetBytes))

	assert.Equal(t, []string{"u1"}, web.UIDs)
	assert.False(t, web.HostNetwork)
	assert.Equal(t, []float64{0.5, 0.5}, values(web.CPUCores))
	assert.Equal(t, []float64{150}, values(web.NetworkReceiveBytesPerSecond))
	assert.Equal(t, []float64{30}, values(web.NetworkTransmitBytesPerSecond))
	assert.Equal(t, usageStart.Add(time.Minute), web.CPUCores[1].At)

	assert.Equal(t, []float64{2.0}, values(got.NodeUsage.CPUCores))
	assert.Equal(t, []float64{4096}, values(got.NodeUsage.MemoryWorkingSetBytes))
	require.Len(t, got.NodeUsage.Interfaces, 2)
	cali, eth0 := got.NodeUsage.Interfaces[0], got.NodeUsage.Interfaces[1]
	assert.Equal(t, "cali1234", cali.Interface, "ordered by name")
	assert.Equal(t, []float64{400}, values(cali.ReceiveBytesPerSecond))
	assert.NotNil(t, cali.TransmitBytesPerSecond)
	assert.Empty(t, cali.TransmitBytesPerSecond, "one direction only leaves the other empty")
	assert.Equal(t, "eth0", eth0.Interface)
	assert.Equal(t, []float64{1000}, values(eth0.ReceiveBytesPerSecond))
	assert.Equal(t, []float64{800}, values(eth0.TransmitBytesPerSecond))
}

// The reader drops Cilium's lxc* pod endpoints itself, so the result does not
// rest on the node network queries' matcher alone: a store that still returns
// them (the mock applies no matcher) lists only the other interfaces.
func TestResolveNodePodUsage_LxcInterfacesAreNotReported(t *testing.T) {
	u := fullUpstream()
	u.mats[promql.QNodeRootNetworkReceive] = model.Matrix{
		ifaceSeries("lxc1a2b3c4d5e6f", 300), ifaceSeries("eth0", 1000), ifaceSeries("lxc_health", 1), ifaceSeries("cilium_host", 20),
	}
	u.mats[promql.QNodeRootNetworkTransmit] = model.Matrix{ifaceSeries("lxc1a2b3c4d5e6f", 200), ifaceSeries("eth0", 800)}

	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.NoError(t, err)

	names := make([]string, len(got.NodeUsage.Interfaces))
	for i, iface := range got.NodeUsage.Interfaces {
		names[i] = iface.Interface
	}
	assert.Equal(t, []string{"cilium_host", "eth0"}, names)
	assert.Equal(t, []float64{20}, values(got.NodeUsage.Interfaces[0].ReceiveBytesPerSecond))
	assert.Empty(t, got.NodeUsage.Interfaces[0].TransmitBytesPerSecond)
	assert.Equal(t, []float64{800}, values(got.NodeUsage.Interfaces[1].TransmitBytesPerSecond))
}

// Discovery covers (Start - lookback, End] and every leg carries the request's
// identity, range and label keys.
func TestResolveNodePodUsage_IssuedQueries(t *testing.T) {
	u := fullUpstream()
	req := usageRequest()
	req.LabelKeys = promql.LabelKeys{AZ: "zone", Env: "tier"}
	req.MinLookback = 5 * time.Minute
	_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), req)
	require.NoError(t, err)

	require.Len(t, u.labels, 1)
	lq := u.labels[0]
	assert.Equal(t, string(promql.QPodInfo), lq.Metric)
	assert.Equal(t, promql.FamilyKSM, lq.Family)
	assert.Equal(t, "a", lq.AZ)
	assert.Equal(t, map[string]string{"tier": "prod", "cluster": "c1", "node": "n1"}, lq.Filters)
	assert.Equal(t, usageEnd, lq.At)
	assert.Equal(t, time.Hour+5*time.Minute, lq.Window, "the range plus one lookback")
	assert.Equal(t, req.LabelKeys, lq.LabelKeys)
	assert.Zero(t, lq.Limit, "discovery keeps the label query's default limit")

	require.Len(t, u.ranges, 8)
	seen := make([]promql.Query, 0, 8)
	for _, rq := range u.ranges {
		seen = append(seen, rq.Query)
		assert.True(t, promql.IsNodeUsageQuery(rq.Query))
		assert.Equal(t, "n1", rq.Node)
		assert.Equal(t, 5*time.Minute, rq.Window)
		assert.Equal(t, req.LabelKeys, rq.LabelKeys)
		assert.Equal(t, promql.Selector{AZ: []string{"a"}, Env: []string{"prod"}, Cluster: []string{"c1"}}, rq.Selector)
		assert.Equal(t, promql.Range{Start: usageStart, End: usageEnd, Step: time.Minute}, rq.Range)
	}
	slices.Sort(seen)
	assert.Len(t, slices.Compact(seen), 8, "eight distinct usage queries")
}

// The minimum lookback's bounds are inclusive: exactly 1s and exactly 1h are
// accepted. Every leg and the discovery window carry max(step, minimum).
func TestResolveNodePodUsage_MinLookbackBoundsAreInclusive(t *testing.T) {
	for minimum, want := range map[time.Duration]time.Duration{
		time.Second: time.Minute, // below the 1m step, so the step wins
		time.Hour:   time.Hour,
	} {
		t.Run(minimum.String(), func(t *testing.T) {
			u := fullUpstream()
			req := usageRequest()
			req.MinLookback = minimum
			got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), req)
			require.NoError(t, err)
			assert.Equal(t, want, got.Lookback)
			require.Len(t, u.ranges, 8)
			for _, r := range u.ranges {
				assert.Equal(t, want, r.Window, string(r.Query))
			}
			require.Len(t, u.labels, 1)
			assert.Equal(t, usageEnd.Sub(usageStart)+want, u.labels[0].Window)
		})
	}
}

func TestResolveNodePodUsage_LookbackFollowsLargeStep(t *testing.T) {
	u := fullUpstream()
	req := usageRequest()
	req.Step = 5 * time.Minute
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), req)
	require.NoError(t, err)
	assert.Equal(t, 5*time.Minute, got.Lookback)
}

// Every validation failure is ErrInvalidNodePodUsageRequest and issues no
// upstream query (the mock carries no expectation, so any call fails).
func TestResolveNodePodUsage_ValidationIssuesNoQuery(t *testing.T) {
	cases := map[string]struct {
		mutate func(*build.NodePodUsageRequest)
		msg    string
	}{
		"missing env":          {func(r *build.NodePodUsageRequest) { r.Env = "" }, "env is required"},
		"missing cluster":      {func(r *build.NodePodUsageRequest) { r.Cluster = "" }, "cluster is required"},
		"control char in node": {func(r *build.NodePodUsageRequest) { r.Node = "n\n1" }, "control character"},
		"oversized az":         {func(r *build.NodePodUsageRequest) { r.AZ = strings.Repeat("a", 1025) }, "exceeds 1024 bytes"},
		"cluster unknown":      {func(r *build.NodePodUsageRequest) { r.Cluster = "unknown" }, "cannot be queried"},
		"env key is node":      {func(r *build.NodePodUsageRequest) { r.LabelKeys.Env = "node" }, "collides"},
		"az key is cluster":    {func(r *build.NodePodUsageRequest) { r.LabelKeys.AZ = "cluster" }, "collides"},
		"az key injection":     {func(r *build.NodePodUsageRequest) { r.LabelKeys.AZ = `az",x="y` }, "not a valid label name"},
		"reserved key":         {func(r *build.NodePodUsageRequest) { r.LabelKeys.Env = "__name__" }, "not a valid label name"},
		"az equals env":        {func(r *build.NodePodUsageRequest) { r.LabelKeys = promql.LabelKeys{AZ: "zone", Env: "zone"} }, "both"},
		"zero start":           {func(r *build.NodePodUsageRequest) { r.Start = time.Time{} }, "start is required"},
		"zero end":             {func(r *build.NodePodUsageRequest) { r.End = time.Time{} }, "end is required"},
		"end equals start":     {func(r *build.NodePodUsageRequest) { r.End = r.Start }, "after start"},
		"sub-second step":      {func(r *build.NodePodUsageRequest) { r.Step = 500 * time.Millisecond }, "whole number of seconds"},
		"fractional step":      {func(r *build.NodePodUsageRequest) { r.Step = 1500 * time.Millisecond }, "whole number of seconds"},
		"unaligned end":        {func(r *build.NodePodUsageRequest) { r.End = r.End.Add(30 * time.Second) }, "not aligned"},
		"unaligned start":      {func(r *build.NodePodUsageRequest) { r.Start = r.Start.Add(30 * time.Second) }, "not aligned"},
		"too many points": {func(r *build.NodePodUsageRequest) {
			r.Step = 30 * time.Second
			r.End = r.Start.Add(7 * 24 * time.Hour)
		}, "20161 points per series, above the 11000 bound"},
		"sub-second lookback": {func(r *build.NodePodUsageRequest) { r.MinLookback = 500 * time.Millisecond }, "minimum lookback"},
		"negative lookback":   {func(r *build.NodePodUsageRequest) { r.MinLookback = -time.Minute }, "minimum lookback"},
		"fractional lookback": {func(r *build.NodePodUsageRequest) { r.MinLookback = 1500 * time.Millisecond }, "minimum lookback"},
		"lookback over cap":   {func(r *build.NodePodUsageRequest) { r.MinLookback = 2 * time.Hour }, "minimum lookback"},
		"negative bound":      {func(r *build.NodePodUsageRequest) { r.MaxSeries = -1 }, "series bound"},
		"bound over cap":      {func(r *build.NodePodUsageRequest) { r.MaxSeries = 10001 }, "series bound"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			req := usageRequest()
			tc.mutate(&req)
			_, err := build.ResolveNodePodUsage(t.Context(), mocks.NewMockNodeUsageQuerier(t), req)
			require.ErrorIs(t, err, build.ErrInvalidNodePodUsageRequest)
			assert.Contains(t, err.Error(), tc.msg)
		})
	}
}

// Validation works in Unix seconds: a span past what a time.Duration holds
// cannot saturate into a small point count or a negative discovery window,
// and alignment holds outside the years UnixNano covers.
func TestResolveNodePodUsage_ValidationOutsideDurationRange(t *testing.T) {
	step := 240 * time.Hour
	// A multiple of the 240h step from the Unix epoch, in December 1699.
	start := time.Unix(-9862*int64(step/time.Second), 0)

	req := usageRequest()
	req.Start, req.End, req.Step = start, start.Add(10000*step).Add(10000*step), step
	_, err := build.ResolveNodePodUsage(t.Context(), mocks.NewMockNodeUsageQuerier(t), req)
	require.ErrorIs(t, err, build.ErrInvalidNodePodUsageRequest)
	assert.Contains(t, err.Error(), "20001 points per series")

	req.End = start.Add(5000 * step).Add(5675 * step) // 10676 points, but ~292 years
	_, err = build.ResolveNodePodUsage(t.Context(), mocks.NewMockNodeUsageQuerier(t), req)
	require.ErrorIs(t, err, build.ErrInvalidNodePodUsageRequest)
	assert.Contains(t, err.Error(), "exceeds")

	// A span past int64 seconds wraps negative; it must not pass as short.
	req = usageRequest()
	req.Start, req.End = time.Unix(-4_800_000_000_000_000_000, 0), time.Unix(4_800_000_000_000_000_000, 0)
	_, err = build.ResolveNodePodUsage(t.Context(), mocks.NewMockNodeUsageQuerier(t), req)
	require.ErrorIs(t, err, build.ErrInvalidNodePodUsageRequest)
	assert.Contains(t, err.Error(), "overflows")

	// Past the year-1 offset Go's own ordering wraps: End.After(Start) holds
	// while the Unix seconds run backwards. Neither may reach a query.
	for _, end := range []int64{math.MinInt64, math.MinInt64 + 60} {
		req = usageRequest()
		req.Step = time.Second
		req.Start, req.End = time.Unix(math.MaxInt64, 0), time.Unix(end, 0)
		require.True(t, req.End.After(req.Start), "precondition: Go orders these the wrong way round")
		_, err = build.ResolveNodePodUsage(t.Context(), mocks.NewMockNodeUsageQuerier(t), req)
		require.ErrorIs(t, err, build.ErrInvalidNodePodUsageRequest)
		assert.Contains(t, err.Error(), "not after start")
	}

	u := fullUpstream()
	early := time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC)
	req = usageRequest()
	req.Start, req.End = early, early.Add(time.Hour)
	_, err = build.ResolveNodePodUsage(t.Context(), u.querier(t), req)
	require.NoError(t, err, "1600-01-01T00:00Z is on the minute grid")
}

// The point count is checked after the optional knobs, as the design orders.
func TestResolveNodePodUsage_ValidationOrder(t *testing.T) {
	req := usageRequest()
	req.Step = 30 * time.Second
	req.End = req.Start.Add(7 * 24 * time.Hour)
	req.MinLookback = -time.Minute
	_, err := build.ResolveNodePodUsage(t.Context(), mocks.NewMockNodeUsageQuerier(t), req)
	require.ErrorIs(t, err, build.ErrInvalidNodePodUsageRequest)
	assert.Contains(t, err.Error(), "minimum lookback")
}

// Instants with a monotonic reading are compared on the wall clock, and no
// reading reaches the result or the issued queries.
func TestResolveNodePodUsage_MonotonicReadingIsDropped(t *testing.T) {
	u := fullUpstream()
	// Add keeps the monotonic reading; Round(0) or In would strip it.
	now := time.Now()
	end := now.Add(-time.Duration(now.UnixNano() % int64(time.Minute)))
	start := end.Add(-time.Hour)
	require.Contains(t, start.String(), "m=", "precondition: the input carries a monotonic reading")
	require.Contains(t, end.String(), "m=")

	req := usageRequest()
	req.Start, req.End = start, end
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), req)
	require.NoError(t, err)
	assert.NotContains(t, got.Start.String(), "m=")
	assert.NotContains(t, got.End.String(), "m=")
	assert.True(t, got.Start.Equal(start))
	assert.True(t, got.End.Equal(end))
	require.Len(t, u.labels, 1)
	assert.NotContains(t, u.labels[0].At.String(), "m=")
	require.NotEmpty(t, u.ranges)
	assert.NotContains(t, u.ranges[0].Range.Start.String(), "m=")
	assert.NotContains(t, u.ranges[0].Range.End.String(), "m=")
}

func TestResolveNodePodUsage_PointBoundIsInclusive(t *testing.T) {
	u := fullUpstream()
	req := usageRequest()
	req.End = req.Start.Add(10999 * time.Minute)
	_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), req)
	require.NoError(t, err, "10999 steps are 11000 points")
}

// The pod set is the union of discovery and usage. A discovered pod without
// samples is listed with empty series; a pod only cAdvisor names gets no UIDs
// and no network, because its host-network status is unknown.
func TestResolveNodePodUsage_UnionOfDiscoveryAndUsage(t *testing.T) {
	u := &usageUpstream{
		rows: []map[string]string{podRow("ns", "job-1", "u1", false), podRow("ns", "web", "u2", false)},
		mats: map[promql.Query]model.Matrix{
			promql.QContainerCPUUsage:         {podSeries("ns", "web", 1), podSeries("ns", "seen-only", 2)},
			promql.QContainerMemoryWorkingSet: {podSeries("ns", "web", 10)},
			promql.QContainerNetworkReceive:   {podSeries("ns", "seen-only", 5)},
		},
	}
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.NoError(t, err)
	require.Len(t, got.Pods, 3)

	job, seenOnly, web := got.Pods[0], got.Pods[1], got.Pods[2]
	assert.Equal(t, "job-1", job.Pod)
	assert.Empty(t, job.CPUCores)
	assert.Empty(t, job.MemoryWorkingSetBytes)
	assert.Empty(t, job.NetworkReceiveBytesPerSecond)
	assert.Equal(t, []string{"u1"}, job.UIDs)

	assert.Equal(t, "seen-only", seenOnly.Pod)
	assert.Equal(t, []float64{2}, values(seenOnly.CPUCores))
	assert.NotNil(t, seenOnly.UIDs)
	assert.Empty(t, seenOnly.UIDs)
	assert.False(t, seenOnly.HostNetwork)
	assert.Empty(t, seenOnly.NetworkReceiveBytesPerSecond, "network withheld for an unknown host-network status")

	assert.Equal(t, []float64{1}, values(web.CPUCores))
	assert.Equal(t, []float64{10}, values(web.MemoryWorkingSetBytes))
}

// Incarnations that disagree on the host network flag the pod whichever row
// comes first: the flag is "any row", never "the last row".
func TestResolveNodePodUsage_DiscoveryRows(t *testing.T) {
	hostFirst := []map[string]string{
		podRow("ns", "p", "u1", true),
		podRow("ns", "p", "u1", true),
		podRow("ns", "p", "u2", false),
		podRow("ns", "q", "", false), // no uid: ignored
	}
	hostLast := []map[string]string{
		podRow("ns", "p", "u2", false),
		podRow("ns", "q", "", false),
		podRow("ns", "p", "u1", true),
		podRow("ns", "p", "u1", true),
	}
	for name, rows := range map[string][]map[string]string{"host network first": hostFirst, "host network last": hostLast} {
		t.Run(name, func(t *testing.T) {
			u := &usageUpstream{
				rows: rows,
				mats: map[promql.Query]model.Matrix{
					promql.QContainerCPUUsage:       {podSeries("ns", "p", 1)},
					promql.QContainerNetworkReceive: {podSeries("ns", "p", 9)},
				},
			}
			got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
			require.NoError(t, err)
			require.Len(t, got.Pods, 1, "a row without a uid creates no pod")
			p := got.Pods[0]
			assert.Equal(t, []string{"u1", "u2"}, p.UIDs, "distinct, ascending")
			assert.True(t, p.HostNetwork, "any incarnation on the host network flags the pod")
			assert.Empty(t, p.NetworkReceiveBytesPerSecond)
		})
	}
}

func TestResolveNodePodUsage_StreamWithoutPodIsDropped(t *testing.T) {
	u := &usageUpstream{
		rows: []map[string]string{podRow("ns", "p", "u1", false)},
		mats: map[promql.Query]model.Matrix{
			promql.QContainerCPUUsage: {podSeries("ns", "p", 1), podSeries("ns", "", 7), podSeries("", "orphan", 7)},
		},
	}
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.NoError(t, err)
	require.Len(t, got.Pods, 1)
	assert.Equal(t, "p", got.Pods[0].Pod)
}

// A non-finite point is a gap. The series still counts as matched, so an
// all-NaN memory series alone does not trigger the missing-usage error.
func TestResolveNodePodUsage_NonFinitePointsAreGaps(t *testing.T) {
	u := &usageUpstream{
		rows: []map[string]string{podRow("ns", "p", "u1", false)},
		mats: map[promql.Query]model.Matrix{
			promql.QContainerMemoryWorkingSet: {podSeries("ns", "p", math.NaN(), 5, math.Inf(1))},
		},
	}
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.NoError(t, err)
	require.Len(t, got.Pods, 1)
	pts := got.Pods[0].MemoryWorkingSetBytes
	require.Len(t, pts, 1)
	assert.InDelta(t, 5.0, pts[0].Value, 0)
	assert.Equal(t, usageStart.Add(time.Minute), pts[0].At)

	u.mats[promql.QContainerMemoryWorkingSet] = model.Matrix{podSeries("ns", "p", math.NaN())}
	_, err = build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.NoError(t, err, "a matched series counts even when every point is dropped")
}

func TestResolveNodePodUsage_NodeNotObserved(t *testing.T) {
	u := &usageUpstream{}
	_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.ErrorIs(t, err, build.ErrNodeNotObserved)
	for _, want := range []string{`"c1"`, `"a"`, `"prod"`, `"n1"`} {
		assert.Contains(t, err.Error(), want)
	}
}

func TestResolveNodePodUsage_NoUsageSeries(t *testing.T) {
	u := &usageUpstream{
		rows: []map[string]string{podRow("ns", "job-1", "u1", false)},
		mats: map[promql.Query]model.Matrix{
			// Network and node series take no part in the check.
			promql.QContainerNetworkReceive: {podSeries("ns", "job-1", 1)},
			promql.QNodeRootCPUUsage:        {nodeSeries(1)},
		},
	}
	_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.ErrorIs(t, err, build.ErrNoUsageSeries)
	assert.NotErrorIs(t, err, build.ErrNodeNotObserved)
}

func TestResolveNodePodUsage_NetworkMissingAloneIsFine(t *testing.T) {
	u := fullUpstream()
	delete(u.mats, promql.QContainerNetworkReceive)
	delete(u.mats, promql.QContainerNetworkTransmit)
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.NoError(t, err)
	assert.Empty(t, got.Pods[1].NetworkReceiveBytesPerSecond)
}

func TestResolveNodePodUsage_IdleNodeWithRootSeries(t *testing.T) {
	u := &usageUpstream{mats: map[promql.Query]model.Matrix{promql.QNodeRootCPUUsage: {nodeSeries(0.3)}}}
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.NoError(t, err)
	assert.NotNil(t, got.Pods)
	assert.Empty(t, got.Pods)
	assert.Equal(t, []float64{0.3}, values(got.NodeUsage.CPUCores))
	assert.Empty(t, got.NodeUsage.Interfaces)
}

func TestResolveNodePodUsage_RootCgroupAbsentDegrades(t *testing.T) {
	u := fullUpstream()
	for _, q := range []promql.Query{promql.QNodeRootCPUUsage, promql.QNodeRootMemoryWorkingSet, promql.QNodeRootNetworkReceive, promql.QNodeRootNetworkTransmit} {
		delete(u.mats, q)
	}
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.NoError(t, err)
	assert.Empty(t, got.NodeUsage.CPUCores)
	assert.Empty(t, got.NodeUsage.MemoryWorkingSetBytes)
	assert.Empty(t, got.NodeUsage.Interfaces)
	assert.Len(t, got.Pods, 2)
}

// A failed usage leg wins over ErrNoUsageSeries too: the pod is discovered,
// CPU fails and memory is empty.
func TestResolveNodePodUsage_QueryFailureWinsOverNoUsageSeries(t *testing.T) {
	u := &usageUpstream{
		rows: []map[string]string{podRow("ns", "p", "u1", false)},
		errs: map[promql.Query]error{promql.QContainerCPUUsage: errors.New("boom")},
	}
	_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.Error(t, err)
	require.NotErrorIs(t, err, build.ErrNoUsageSeries)
	require.NotErrorIs(t, err, build.ErrNodeNotObserved)
	assert.Contains(t, err.Error(), string(promql.QContainerCPUUsage))
}

// A failed discovery query fails the request and says it was discovery.
func TestResolveNodePodUsage_DiscoveryFailureFailsTheRequest(t *testing.T) {
	u := fullUpstream()
	u.labelErr = errors.New("boom")
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.Error(t, err)
	require.NotErrorIs(t, err, build.ErrNodeNotObserved)
	assert.Contains(t, err.Error(), "pod discovery")
	assert.Contains(t, err.Error(), "boom")
	assert.Empty(t, got.Pods)
}

// A query error wins over every empty-data outcome and names the query.
func TestResolveNodePodUsage_QueryFailureFailsTheRequest(t *testing.T) {
	for _, q := range []promql.Query{promql.QContainerCPUUsage, promql.QContainerMemoryWorkingSet, promql.QNodeRootCPUUsage} {
		t.Run(string(q), func(t *testing.T) {
			u := &usageUpstream{errs: map[promql.Query]error{q: errors.New("boom")}}
			_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
			require.Error(t, err)
			require.NotErrorIs(t, err, build.ErrNodeNotObserved)
			assert.Contains(t, err.Error(), string(q))
			assert.Contains(t, err.Error(), "boom")
		})
	}
}

// A failed leg returns no result at all, even when every other leg carries
// data that would assemble into pods and node series.
func TestResolveNodePodUsage_QueryFailureReturnsNoPartialResult(t *testing.T) {
	for _, q := range []promql.Query{promql.QContainerMemoryWorkingSet, promql.QNodeRootNetworkReceive} {
		t.Run(string(q), func(t *testing.T) {
			u := fullUpstream()
			u.errs = map[promql.Query]error{q: errors.New("boom")}
			got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
			require.Error(t, err)
			assert.Contains(t, err.Error(), string(q))
			assert.Equal(t, build.NodePodUsage{}, got, "no partial result")
		})
	}
}

func TestResolveNodePodUsage_SeriesBound(t *testing.T) {
	many := func(n int) model.Matrix {
		m := make(model.Matrix, n)
		for i := range m {
			m[i] = podSeries("ns", "pod-"+strconv.Itoa(i), 1)
		}
		return m
	}
	// Pod churn: each stream has a single point at its own step, so no step
	// has more than about 17 streams alive; every distinct stream still counts.
	churn := func(n int) model.Matrix {
		m := make(model.Matrix, n)
		for i := range m {
			at := usageStart.Add(time.Duration(i%61) * time.Minute)
			m[i] = &model.SampleStream{
				Metric: model.Metric{"namespace": "ns", "pod": model.LabelValue("job-" + strconv.Itoa(i))},
				Values: []model.SamplePair{{Timestamp: model.TimeFromUnixNano(at.UnixNano()), Value: 1}},
			}
		}
		return m
	}
	u := &usageUpstream{
		rows: []map[string]string{podRow("ns", "p", "u1", false)},
		mats: map[promql.Query]model.Matrix{promql.QContainerCPUUsage: churn(1001)},
	}
	_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "1001 series, above the 1000 bound")

	// Calico: the node network legs count one cali* interface per pod plus
	// the host's own. The pod CPU leg is checked first whichever leg returned
	// first, so the error is the same every time.
	ifaces := make(model.Matrix, 0, 1002)
	for i := range 999 {
		ifaces = append(ifaces, ifaceSeries("cali"+strconv.Itoa(i), 1))
	}
	ifaces = append(ifaces, ifaceSeries("eth0", 1), ifaceSeries("tunl0", 1), ifaceSeries("vxlan.calico", 1))
	u.mats[promql.QNodeRootNetworkReceive] = ifaces
	u.mats[promql.QNodeRootNetworkTransmit] = ifaces
	for range 20 {
		_, err = build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
		require.Error(t, err)
		assert.Contains(t, err.Error(), string(promql.QContainerCPUUsage)+" returned 1001 series, above the 1000 bound")
	}

	u.mats[promql.QContainerCPUUsage] = many(999)
	_, err = build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.Error(t, err)
	assert.Contains(t, err.Error(), string(promql.QNodeRootNetworkReceive)+" returned 1002 series", "interfaces count toward the bound")

	delete(u.mats, promql.QNodeRootNetworkReceive)
	delete(u.mats, promql.QNodeRootNetworkTransmit)
	u.mats[promql.QContainerCPUUsage] = many(1500)
	req := usageRequest()
	req.MaxSeries = 2000
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), req)
	require.NoError(t, err)
	assert.Len(t, got.Pods, 1501)
}

// An exceeded series bound wins over ErrNoUsageSeries: the pod is discovered
// and has no CPU or memory series, so only the bound being checked first
// keeps the error from reading as missing usage.
func TestResolveNodePodUsage_SeriesBoundWinsOverNoUsageSeries(t *testing.T) {
	ifaces := make(model.Matrix, 1001)
	for i := range ifaces {
		ifaces[i] = ifaceSeries("cali"+strconv.Itoa(i), 1)
	}
	u := &usageUpstream{
		rows: []map[string]string{podRow("ns", "p", "u1", false)},
		mats: map[promql.Query]model.Matrix{promql.QNodeRootNetworkReceive: ifaces},
	}
	_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.Error(t, err)
	require.NotErrorIs(t, err, build.ErrNoUsageSeries)
	assert.Contains(t, err.Error(), string(promql.QNodeRootNetworkReceive)+" returned 1001 series, above the 1000 bound")

	delete(u.mats, promql.QNodeRootNetworkReceive)
	_, err = build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.ErrorIs(t, err, build.ErrNoUsageSeries, "precondition: without the bound the outcome is missing usage")
}

// The result is a pure function of the upstream data: series order and point
// order do not change it, and it aliases nothing the querier returned.
func TestResolveNodePodUsage_Deterministic(t *testing.T) {
	a, err := build.ResolveNodePodUsage(t.Context(), fullUpstream().querier(t), usageRequest())
	require.NoError(t, err)

	shuffled := fullUpstream()
	for q, m := range shuffled.mats {
		slices.Reverse(m)
		for _, s := range m {
			slices.Reverse(s.Values)
		}
		shuffled.mats[q] = m
	}
	slices.Reverse(shuffled.rows)
	b, err := build.ResolveNodePodUsage(t.Context(), shuffled.querier(t), usageRequest())
	require.NoError(t, err)
	assert.Equal(t, a, b)
}

func TestResolveNodePodUsage_CallerMutationIsIsolated(t *testing.T) {
	u := fullUpstream()
	q := u.querier(t)
	first, err := build.ResolveNodePodUsage(t.Context(), q, usageRequest())
	require.NoError(t, err)
	first.Pods[1].CPUCores[0].Value = 99
	first.Pods[1].UIDs[0] = "mutated"

	second, err := build.ResolveNodePodUsage(t.Context(), q, usageRequest())
	require.NoError(t, err)
	assert.InDelta(t, 0.5, second.Pods[1].CPUCores[0].Value, 0)
	assert.Equal(t, []string{"u1"}, second.Pods[1].UIDs)
	assert.InDelta(t, 0.5, float64(u.mats[promql.QContainerCPUUsage][0].Values[0].Value), 0, "the upstream stream is untouched")
}

func TestResolveNodePodUsage_CallerCancels(t *testing.T) {
	u := &usageUpstream{block: true}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := build.ResolveNodePodUsage(ctx, u.querier(t), usageRequest())
		done <- err
	}()
	require.Eventually(t, func() bool { u.mu.Lock(); defer u.mu.Unlock(); return len(u.ranges) == 8 }, time.Second, time.Millisecond)
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("request did not return after cancellation")
	}
}

// Rows that lose their uid, namespace or pod list no pod, so an otherwise
// silent node is unobserved rather than missing usage.
func TestResolveNodePodUsage_IncompleteRowsListNoPod(t *testing.T) {
	u := &usageUpstream{rows: []map[string]string{
		podRow("ns", "p", "", false),
		podRow("", "q", "u1", false),
	}}
	_, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.ErrorIs(t, err, build.ErrNodeNotObserved)

	// The same rows beside a root-cgroup series: the node is observed, and
	// since the rows list no pod there is no pod to lack usage, so the
	// result is an idle node rather than ErrNoUsageSeries.
	u.mats = map[promql.Query]model.Matrix{promql.QNodeRootCPUUsage: {nodeSeries(0.3)}}
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.NoError(t, err)
	assert.NotNil(t, got.Pods)
	assert.Empty(t, got.Pods)
	assert.Equal(t, []float64{0.3}, values(got.NodeUsage.CPUCores))
}

// A node with no discovered pod and no root-cgroup series is still observed
// when a pod usage series names it.
func TestResolveNodePodUsage_UsageOnlyPodObservesTheNode(t *testing.T) {
	u := &usageUpstream{mats: map[promql.Query]model.Matrix{
		promql.QContainerCPUUsage: {podSeries("ns", "seen-only", 1)},
	}}
	got, err := build.ResolveNodePodUsage(t.Context(), u.querier(t), usageRequest())
	require.NoError(t, err)
	require.Len(t, got.Pods, 1)
	assert.Equal(t, "seen-only", got.Pods[0].Pod)
	assert.Empty(t, got.NodeUsage.CPUCores)
}

// namingClient is an upstream client that records the query name each call
// carries: the name is the self-metric label, so it must be a fixed name.
type namingClient struct {
	mu    sync.Mutex
	names map[string]int
}

func (c *namingClient) record(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.names[name]++
}

func (c *namingClient) Instant(_ context.Context, name, _ string, _ time.Time) (model.Vector, error) {
	c.record(name)
	return model.Vector{}, nil
}

func (c *namingClient) QueryRange(_ context.Context, name, _ string, _ promql.Range) (model.Matrix, error) {
	c.record(name)
	return model.Matrix{nodeSeries(1)}, nil
}

// Through a real Router, a request reaches the upstream under the eight
// fixed usage names and the label query's name only: never a rendered
// statement, so no node or cluster value becomes a metric label.
func TestResolveNodePodUsage_SelfMetricNamesAreFixed(t *testing.T) {
	tbl, err := promql.SingleBackendTable("http://vm:8428", "", "")
	require.NoError(t, err)
	c := &namingClient{names: map[string]int{}}
	router, err := promql.NewRouter(tbl, nil, func(promql.Backend) (promql.Querier, error) { return c, nil })
	require.NoError(t, err)

	_, err = build.ResolveNodePodUsage(t.Context(), router, usageRequest())
	require.NoError(t, err)

	want := map[string]int{promql.QueryNameLabelQuery: 1}
	for _, q := range []promql.Query{
		promql.QContainerCPUUsage, promql.QContainerMemoryWorkingSet,
		promql.QContainerNetworkReceive, promql.QContainerNetworkTransmit,
		promql.QNodeRootCPUUsage, promql.QNodeRootMemoryWorkingSet,
		promql.QNodeRootNetworkReceive, promql.QNodeRootNetworkTransmit,
	} {
		want[string(q)] = 1
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	assert.Equal(t, want, c.names)
}

// A zone no backend declares reads nothing: through a real Router every leg
// is empty with a Warn, so the request ends as ErrNodeNotObserved.
func TestResolveNodePodUsage_UndeclaredZoneIsNotObserved(t *testing.T) {
	buf := testlog.Capture(t)
	tbl, err := promql.NewTable([]promql.Backend{
		promql.NewBackend("zone-a", "http://vm-a:8428", promql.Families, []string{"zone-a"}, "", ""),
	})
	require.NoError(t, err)
	c := &namingClient{names: map[string]int{}}
	router, err := promql.NewRouter(tbl, nil, func(promql.Backend) (promql.Querier, error) { return c, nil })
	require.NoError(t, err)

	req := usageRequest()
	req.AZ = "zone-z"
	_, err = build.ResolveNodePodUsage(t.Context(), router, req)
	require.ErrorIs(t, err, build.ErrNodeNotObserved)
	c.mu.Lock()
	assert.Empty(t, c.names, "no backend was asked")
	c.mu.Unlock()
	out := buf.String()
	assert.Contains(t, out, "zone-z")
	assert.Contains(t, out, "family=kubelet", "the range legs warn, not only discovery")
	assert.Equal(t, 9, strings.Count(out, "level=WARN"), "one Warn for discovery and one per usage leg")
}
