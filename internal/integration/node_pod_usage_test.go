package integration

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// nodePodUsageSuite runs build.ResolveNodePodUsage against a real
// VictoriaMetrics through the real Router and Client, so the rendered
// expressions, the range client and the assembly are checked together. It
// owns its container so its cAdvisor series cannot meet another suite's.
type nodePodUsageSuite struct {
	VMSuite
	router *promql.Router
}

func TestNodePodUsage(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(nodePodUsageSuite))
}

func (s *nodePodUsageSuite) SetupSuite() {
	s.VMSuite.SetupSuite()
	table, err := promql.SingleBackendTable(s.VMURL(), "", "")
	s.Require().NoError(err)
	s.router, err = promql.NewRouter(table, nil, nil)
	s.Require().NoError(err)
}

func (s *nodePodUsageSuite) TearDownSuite() { s.VMSuite.TearDownSuite() }

// The request range is [usageEnd-30m, usageEnd] at a 60 s step under the
// default 2 m lookback. Samples are scraped every 30 s from 5 minutes before
// the start, so every point's lookback is full.
var (
	usageEnd   = fixedNow
	usageStart = fixedNow.Add(-30 * time.Minute)
	scrape     = 30 * time.Second
)

const usageLabels = `cluster="c1",az="zone-a",env="prod"`

// counter writes one counter series rising by perSecond, sampled every scrape
// from from to to inclusive, starting at base.
func counter(b *strings.Builder, metric, labels string, perSecond, base float64, from, to time.Time) {
	counterEvery(b, metric, labels, perSecond, base, from, to, scrape)
}

// counterEvery is counter at another scrape interval; a sample at any of
// missed is left out, as a failed scrape would be, while the counter keeps
// rising.
func counterEvery(b *strings.Builder, metric, labels string, perSecond, base float64, from, to time.Time, every time.Duration, missed ...time.Time) {
	v := base
	for t := from; !t.After(to); t = t.Add(every) {
		if !slices.ContainsFunc(missed, t.Equal) {
			fmt.Fprintf(b, "%s{%s,%s} %g %d\n", metric, usageLabels, labels, v, t.UnixMilli())
		}
		v += perSecond * every.Seconds()
	}
}

// gauge writes one constant gauge series sampled every scrape.
func gauge(b *strings.Builder, metric, labels string, value float64, from, to time.Time) {
	for t := from; !t.After(to); t = t.Add(scrape) {
		fmt.Fprintf(b, "%s{%s,%s} %g %d\n", metric, usageLabels, labels, value, t.UnixMilli())
	}
}

func (s *nodePodUsageSuite) request(node string) build.NodePodUsageRequest {
	return build.NodePodUsageRequest{
		Cluster: "c1", AZ: "zone-a", Env: "prod", Node: node,
		Start: usageStart, End: usageEnd, Step: time.Minute,
	}
}

func (s *nodePodUsageSuite) ingest(b *strings.Builder, waitFor ...string) {
	s.IngestExpFmt(b.String())
	for _, q := range waitFor {
		s.Require().True(s.WaitForSeries(q, usageEnd, 30*time.Second), "VM did not observe %s", q)
	}
}

func approxAll(s *nodePodUsageSuite, points []build.UsagePoint, want float64, what string) {
	s.T().Helper()
	s.Require().NotEmpty(points, what)
	for _, p := range points {
		s.InDelta(want, p.Value, 1e-6, "%s at %s", what, p.At)
	}
}

// One ordinary pod (application, pod-level and pause cgroups, network on the
// containerd sandbox with two interfaces), a CRI-O pod (network on
// container="POD"), a host-network pod, and the node's root cgroup on a
// physical and a CNI interface.
func (s *nodePodUsageSuite) TestAttributionAndRates() {
	from, to := usageStart.Add(-5*time.Minute), usageEnd
	var b strings.Builder
	node := `node="worker-a"`
	for _, row := range []string{
		`namespace="shop",pod="web",uid="u-web",host_network="false"`,
		`namespace="shop",pod="crio",uid="u-crio",host_network="false"`,
		`namespace="kube-system",pod="kube-proxy-x",uid="u-kp",host_network="true"`,
	} {
		gauge(&b, "kube_pod_info", node+","+row, 1, from, to)
	}

	web := node + `,namespace="shop",pod="web"`
	counter(&b, "container_cpu_usage_seconds_total", web+`,container="app",id="/kubepods/pod-web/app"`, 0.5, 100, from, to)
	counter(&b, "container_cpu_usage_seconds_total", web+`,container="",id="/kubepods/pod-web"`, 0.5, 100, from, to)
	counter(&b, "container_cpu_usage_seconds_total", web+`,container="POD",id="/kubepods/pod-web/pause"`, 0.01, 1, from, to)
	gauge(&b, "container_memory_working_set_bytes", web+`,container="app",id="/kubepods/pod-web/app"`, 100, from, to)
	gauge(&b, "container_memory_working_set_bytes", web+`,container="",id="/kubepods/pod-web"`, 150, from, to)
	counter(&b, "container_network_receive_bytes_total", web+`,container="",id="/kubepods/pod-web",interface="eth0"`, 100, 0, from, to)
	counter(&b, "container_network_receive_bytes_total", web+`,container="",id="/kubepods/pod-web",interface="net1"`, 50, 0, from, to)
	counter(&b, "container_network_transmit_bytes_total", web+`,container="",id="/kubepods/pod-web",interface="eth0"`, 30, 0, from, to)

	crio := node + `,namespace="shop",pod="crio"`
	counter(&b, "container_cpu_usage_seconds_total", crio+`,container="app",id="/kubepods/pod-crio/app"`, 0.25, 0, from, to)
	gauge(&b, "container_memory_working_set_bytes", crio+`,container="app",id="/kubepods/pod-crio/app"`, 64, from, to)
	counter(&b, "container_network_receive_bytes_total", crio+`,container="POD",id="/kubepods/pod-crio/pause",interface="eth0"`, 20, 0, from, to)

	kp := node + `,namespace="kube-system",pod="kube-proxy-x"`
	counter(&b, "container_cpu_usage_seconds_total", kp+`,container="kube-proxy",id="/kubepods/pod-kp/kp"`, 0.1, 0, from, to)
	gauge(&b, "container_memory_working_set_bytes", kp+`,container="kube-proxy",id="/kubepods/pod-kp/kp"`, 50, from, to)
	counter(&b, "container_network_receive_bytes_total", kp+`,container="",id="/kubepods/pod-kp",interface="eth0"`, 1000, 0, from, to)

	root := node + `,id="/"`
	counter(&b, "container_cpu_usage_seconds_total", root, 2.0, 1e6, from, to)
	gauge(&b, "container_memory_working_set_bytes", root, 4096, from, to)
	counter(&b, "container_network_receive_bytes_total", root+`,interface="eth0"`, 1000, 0, from, to)
	counter(&b, "container_network_receive_bytes_total", root+`,interface="cali1234"`, 400, 0, from, to)
	counter(&b, "container_network_transmit_bytes_total", root+`,interface="eth0"`, 800, 0, from, to)

	s.ingest(&b,
		`kube_pod_info{node="worker-a",pod="kube-proxy-x"}`,
		`container_cpu_usage_seconds_total{node="worker-a",id="/"}`,
		`container_network_transmit_bytes_total{node="worker-a",id="/"}`,
		`container_network_receive_bytes_total{node="worker-a",pod="crio"}`,
	)

	got, err := build.ResolveNodePodUsage(s.T().Context(), s.router, s.request("worker-a"))
	s.Require().NoError(err)
	s.Equal("zone-a-prod-c1", got.Cluster)
	s.Require().Len(got.Pods, 3)
	kpu, crioU, webU := got.Pods[0], got.Pods[1], got.Pods[2]

	s.Equal("kube-proxy-x", kpu.Pod)
	s.True(kpu.HostNetwork)
	s.Empty(kpu.NetworkReceiveBytesPerSecond, "host-network traffic is withheld")
	approxAll(s, kpu.CPUCores, 0.1, "kube-proxy cpu")

	s.Equal("crio", crioU.Pod)
	approxAll(s, crioU.CPUCores, 0.25, "crio cpu")
	approxAll(s, crioU.NetworkReceiveBytesPerSecond, 20, "network on the CRI-O sandbox series")

	s.Equal("web", webU.Pod)
	s.Equal([]string{"u-web"}, webU.UIDs)
	s.Len(webU.CPUCores, 31, "a point at every step of [start, end]")
	approxAll(s, webU.CPUCores, 0.5, "web cpu excludes the pod-level and pause cgroups")
	approxAll(s, webU.MemoryWorkingSetBytes, 100, "web memory excludes the pod-level cgroup")
	approxAll(s, webU.NetworkReceiveBytesPerSecond, 150, "web receive sums eth0 and net1")
	approxAll(s, webU.NetworkTransmitBytesPerSecond, 30, "web transmit")
	s.Equal(usageStart, webU.CPUCores[0].At)
	s.Equal(usageEnd, webU.CPUCores[30].At)

	approxAll(s, got.NodeUsage.CPUCores, 2.0, "node cpu")
	approxAll(s, got.NodeUsage.MemoryWorkingSetBytes, 4096, "node memory")
	s.Require().Len(got.NodeUsage.Interfaces, 2)
	cali, eth0 := got.NodeUsage.Interfaces[0], got.NodeUsage.Interfaces[1]
	s.Equal("cali1234", cali.Interface)
	approxAll(s, cali.ReceiveBytesPerSecond, 400, "cali1234 receive")
	s.Empty(cali.TransmitBytesPerSecond)
	s.Equal("eth0", eth0.Interface)
	approxAll(s, eth0.ReceiveBytesPerSecond, 1000, "eth0 receive")
	approxAll(s, eth0.TransmitBytesPerSecond, 800, "eth0 transmit")
}

// A pod that stops keeps points for at most one lookback past its last
// sample. A restarted container never reads a counter jump; on
// VictoriaMetrics its two incarnations may overlap for up to one lookback.
func (s *nodePodUsageSuite) TestStopAndRestart() {
	from, to := usageStart.Add(-5*time.Minute), usageEnd
	stopAt := usageStart.Add(10 * time.Minute)
	restartAt := usageStart.Add(15 * time.Minute)
	var b strings.Builder
	node := `node="worker-b"`
	gauge(&b, "kube_pod_info", node+`,namespace="ns",pod="stopper",uid="u-s",host_network="false"`, 1, from, stopAt)
	gauge(&b, "kube_pod_info", node+`,namespace="ns",pod="restarter",uid="u-r",host_network="false"`, 1, from, to)

	counter(&b, "container_cpu_usage_seconds_total", node+`,namespace="ns",pod="stopper",container="app",id="/s/app"`, 0.5, 0, from, stopAt)
	counter(&b, "container_cpu_usage_seconds_total", node+`,namespace="ns",pod="restarter",container="app",id="/r/app-1"`, 0.5, 5000, from, restartAt)
	counter(&b, "container_cpu_usage_seconds_total", node+`,namespace="ns",pod="restarter",container="app",id="/r/app-2"`, 0.5, 0, restartAt.Add(scrape), to)
	// Memory of the same restart: 100 B before, 80 B after, beside a 10 B
	// sidecar. The larger incarnation counts once, never both summed.
	gauge(&b, "container_memory_working_set_bytes", node+`,namespace="ns",pod="restarter",container="app",id="/r/app-1"`, 100, from, restartAt)
	gauge(&b, "container_memory_working_set_bytes", node+`,namespace="ns",pod="restarter",container="app",id="/r/app-2"`, 80, restartAt.Add(scrape), to)
	gauge(&b, "container_memory_working_set_bytes", node+`,namespace="ns",pod="restarter",container="side",id="/r/side"`, 10, from, to)
	s.ingest(&b,
		`container_cpu_usage_seconds_total{node="worker-b",id="/r/app-2"}`,
		`container_memory_working_set_bytes{node="worker-b",id="/r/app-2"}`,
		`last_over_time(kube_pod_info{node="worker-b",pod="stopper"}[1h])`,
	)

	got, err := build.ResolveNodePodUsage(s.T().Context(), s.router, s.request("worker-b"))
	s.Require().NoError(err)
	s.Require().Len(got.Pods, 2)
	restarter, stopper := got.Pods[0], got.Pods[1]

	s.Require().NotEmpty(stopper.CPUCores)
	last := stopper.CPUCores[len(stopper.CPUCores)-1].At
	s.False(last.After(stopAt.Add(2*time.Minute)), "points end within one lookback of the last sample, got %s", last)
	s.False(last.Before(stopAt), "points run up to the last sample")

	overlap := 0
	for _, p := range restarter.CPUCores {
		s.LessOrEqual(p.Value, 1.0+1e-6, "at most both incarnations' rates at %s, never a counter jump", p.At)
		switch {
		case !p.At.After(restartAt), p.At.After(restartAt.Add(2 * time.Minute)):
			s.InDelta(0.5, p.Value, 1e-6, "one incarnation at %s", p.At)
		case math.Abs(p.Value-0.5) > 1e-6:
			s.InDelta(1.0, p.Value, 1e-6, "an overlapping step reads both incarnations' rates at %s", p.At)
			overlap++
		}
	}
	s.Positive(overlap, "VictoriaMetrics overlaps the two incarnations within one lookback")

	// While a lookback still holds the first incarnation's last sample the
	// container reads its larger value (100 B); afterwards the later one (80 B).
	// Never both summed (190 B), never the smaller during the overlap.
	s.Require().NotEmpty(restarter.MemoryWorkingSetBytes)
	for _, p := range restarter.MemoryWorkingSetBytes {
		if p.At.After(restartAt.Add(time.Minute)) {
			s.InDelta(90.0, p.Value, 1e-6, "the later incarnation plus the sidecar at %s", p.At)
		} else {
			s.InDelta(110.0, p.Value, 1e-6, "the larger incarnation plus the sidecar at %s", p.At)
		}
	}
}

// Two application containers of one pod are summed, and a recreated sandbox
// (a new cgroup id with its own counter) adds no counter jump: at most both
// sandboxes' rates for one lookback, never less than the live one's. The
// later sandbox's counter starts higher, so summing the counters before
// taking a rate would read the jump.
func (s *nodePodUsageSuite) TestContainersAndSandboxRecreation() {
	from, to := usageStart.Add(-5*time.Minute), usageEnd
	recreateAt := usageStart.Add(15 * time.Minute)
	var b strings.Builder
	node := `node="worker-d"`
	gauge(&b, "kube_pod_info", node+`,namespace="ns",pod="duo",uid="u-d",host_network="false"`, 1, from, to)
	counter(&b, "container_cpu_usage_seconds_total", node+`,namespace="ns",pod="duo",container="app",id="/d/app"`, 0.25, 0, from, to)
	counter(&b, "container_cpu_usage_seconds_total", node+`,namespace="ns",pod="duo",container="side",id="/d/side"`, 0.5, 0, from, to)
	counter(&b, "container_network_receive_bytes_total", node+`,namespace="ns",pod="duo",container="",id="/d/sb-1",interface="eth0"`, 100, 0, from, recreateAt)
	counter(&b, "container_network_receive_bytes_total", node+`,namespace="ns",pod="duo",container="",id="/d/sb-2",interface="eth0"`, 100, 1e9, recreateAt.Add(scrape), to)
	s.ingest(&b,
		`container_cpu_usage_seconds_total{node="worker-d",id="/d/side"}`,
		`container_network_receive_bytes_total{node="worker-d",id="/d/sb-2"}`,
	)

	got, err := build.ResolveNodePodUsage(s.T().Context(), s.router, s.request("worker-d"))
	s.Require().NoError(err)
	s.Require().Len(got.Pods, 1)
	duo := got.Pods[0]
	approxAll(s, duo.CPUCores, 0.75, "two containers summed")
	s.Len(duo.CPUCores, 31)

	s.Require().NotEmpty(duo.NetworkReceiveBytesPerSecond)
	for _, p := range duo.NetworkReceiveBytesPerSecond {
		s.LessOrEqual(p.Value, 200.0+1e-6, "at most both sandboxes' rates at %s, never a counter jump", p.At)
		s.GreaterOrEqual(p.Value, 100.0-1e-6, "at least the live sandbox's rate at %s", p.At)
		if !p.At.After(recreateAt) || p.At.After(recreateAt.Add(2*time.Minute)) {
			s.InDelta(100.0, p.Value, 1e-6, "one sandbox at %s", p.At)
		}
	}
}

// Under a one-minute cAdvisor scrape, one scrape missed, the default 2 m
// lookback still gives a point at every step: VictoriaMetrics' rate reads the
// last sample before each window.
func (s *nodePodUsageSuite) TestOneMinuteScrape() {
	from, to := usageStart.Add(-5*time.Minute), usageEnd
	var b strings.Builder
	node := `node="worker-e"`
	gauge(&b, "kube_pod_info", node+`,namespace="ns",pod="slow",uid="u-e",host_network="false"`, 1, from, to)
	counterEvery(&b, "container_cpu_usage_seconds_total", node+`,namespace="ns",pod="slow",container="app",id="/e/app"`,
		0.5, 0, from, to, time.Minute, usageStart.Add(10*time.Minute))
	s.ingest(&b, `container_cpu_usage_seconds_total{node="worker-e",id="/e/app"}`)

	got, err := build.ResolveNodePodUsage(s.T().Context(), s.router, s.request("worker-e"))
	s.Require().NoError(err)
	s.Require().Len(got.Pods, 1)
	slow := got.Pods[0]
	s.Len(slow.CPUCores, 31, "a point at every step of [start, end]")
	approxAll(s, slow.CPUCores, 0.5, "one-minute scrape")
}

// A pod whose last samples, 30 s apart, fall 1 minute before start is still
// discovered with its UIDs and host-network flag, and its rate has a point at
// start: the default 2 m lookback reaches back over both samples. A
// host-network pod that left the same way keeps its flag, so its network
// (the node's NIC) is withheld.
func (s *nodePodUsageSuite) TestPodThatLeftJustBeforeStart() {
	from, last := usageStart.Add(-10*time.Minute), usageStart.Add(-time.Minute)
	var b strings.Builder
	node := `node="worker-c"`
	gauge(&b, "kube_pod_info", node+`,namespace="ns",pod="leaver",uid="u-l",host_network="false"`, 1, from, last)
	counter(&b, "container_cpu_usage_seconds_total", node+`,namespace="ns",pod="leaver",container="app",id="/l/app"`, 0.5, 0, from, last)
	counter(&b, "container_network_receive_bytes_total", node+`,namespace="ns",pod="leaver",container="",id="/l",interface="eth0"`, 100, 0, from, last)
	gauge(&b, "kube_pod_info", node+`,namespace="ns",pod="host-leaver",uid="u-h",host_network="true"`, 1, from, last)
	counter(&b, "container_cpu_usage_seconds_total", node+`,namespace="ns",pod="host-leaver",container="app",id="/h/app"`, 0.25, 0, from, last)
	counter(&b, "container_network_receive_bytes_total", node+`,namespace="ns",pod="host-leaver",container="",id="/h",interface="eth0"`, 5000, 0, from, last)
	s.ingest(&b,
		`last_over_time(kube_pod_info{node="worker-c",pod="leaver"}[1h])`,
		`last_over_time(kube_pod_info{node="worker-c",pod="host-leaver"}[1h])`,
		`last_over_time(container_network_receive_bytes_total{node="worker-c",pod="leaver"}[1h])`,
		`last_over_time(container_network_receive_bytes_total{node="worker-c",pod="host-leaver"}[1h])`,
	)

	got, err := build.ResolveNodePodUsage(s.T().Context(), s.router, s.request("worker-c"))
	s.Require().NoError(err)
	s.Require().Len(got.Pods, 2)
	h, p := got.Pods[0], got.Pods[1]
	s.Equal("host-leaver", h.Pod)
	s.Equal([]string{"u-h"}, h.UIDs)
	s.True(h.HostNetwork, "the flag of a row that ended before start is kept")
	s.Empty(h.NetworkReceiveBytesPerSecond, "host network withheld")
	approxAll(s, h.CPUCores, 0.25, "host-leaver cpu")

	s.Equal("leaver", p.Pod)
	s.Equal([]string{"u-l"}, p.UIDs)
	s.False(p.HostNetwork)
	s.Require().NotEmpty(p.NetworkReceiveBytesPerSecond, "the network series reaches start")
	s.Equal(usageStart, p.NetworkReceiveBytesPerSecond[0].At)
	approxAll(s, p.NetworkReceiveBytesPerSecond, 100, "leaver receive")
	approxAll(s, p.CPUCores, 0.5, "leaver cpu")
}

// A pod whose samples begin halfway through the range has no point before
// its first sample: nothing is filled in for the steps it did not exist, and
// its trend starts within one lookback of that sample.
func (s *nodePodUsageSuite) TestPodThatStartsMidRange() {
	firstAt := usageStart.Add(15 * time.Minute)
	var b strings.Builder
	node := `node="worker-f"`
	pod := node + `,namespace="ns",pod="late"`
	gauge(&b, "kube_pod_info", pod+`,uid="u-f",host_network="false"`, 1, firstAt, usageEnd)
	counter(&b, "container_cpu_usage_seconds_total", pod+`,container="app",id="/f/app"`, 0.5, 0, firstAt, usageEnd)
	gauge(&b, "container_memory_working_set_bytes", pod+`,container="app",id="/f/app"`, 64, firstAt, usageEnd)
	s.ingest(&b,
		`container_cpu_usage_seconds_total{node="worker-f",id="/f/app"}`,
		`container_memory_working_set_bytes{node="worker-f",id="/f/app"}`,
	)

	got, err := build.ResolveNodePodUsage(s.T().Context(), s.router, s.request("worker-f"))
	s.Require().NoError(err)
	s.Require().Len(got.Pods, 1)
	late := got.Pods[0]
	s.Equal("late", late.Pod)

	for what, points := range map[string][]build.UsagePoint{"cpu": late.CPUCores, "memory": late.MemoryWorkingSetBytes} {
		s.Require().NotEmpty(points, what)
		for _, p := range points {
			s.False(p.At.Before(firstAt), "no %s point before the first sample, got %s", what, p.At)
		}
		s.False(points[0].At.After(firstAt.Add(2*time.Minute)), "%s starts within one lookback of the first sample, got %s", what, points[0].At)
		s.Equal(usageEnd, points[len(points)-1].At, "%s runs to the end", what)
	}
	for _, p := range late.CPUCores {
		if p.At.After(firstAt.Add(2 * time.Minute)) {
			s.InDelta(0.5, p.Value, 1e-6, "cpu at %s", p.At)
		}
	}
	approxAll(s, late.MemoryWorkingSetBytes, 64, "memory")
}

// Cilium's lxc* pod endpoints and lxc_health never leave the store: under a
// series bound of 3 the node network queries return only eth0 and
// cilium_host. Without the node network queries' matcher the receive query
// would return 7 streams and fail the bound, which the reader's own lxc*
// discard cannot prevent.
func (s *nodePodUsageSuite) TestCiliumEndpointsAreNotReported() {
	from, to := usageStart.Add(-5*time.Minute), usageEnd
	var b strings.Builder
	node := `node="worker-h"`
	pod := node + `,namespace="ns",pod="api"`
	gauge(&b, "kube_pod_info", pod+`,uid="u-h",host_network="false"`, 1, from, to)
	counter(&b, "container_cpu_usage_seconds_total", pod+`,container="app",id="/h/app"`, 0.5, 0, from, to)
	gauge(&b, "container_memory_working_set_bytes", pod+`,container="app",id="/h/app"`, 64, from, to)
	counter(&b, "container_network_receive_bytes_total", pod+`,container="",id="/h",interface="eth0"`, 300, 0, from, to)
	counter(&b, "container_network_transmit_bytes_total", pod+`,container="",id="/h",interface="eth0"`, 200, 0, from, to)

	root := node + `,id="/"`
	counter(&b, "container_cpu_usage_seconds_total", root, 2.0, 0, from, to)
	gauge(&b, "container_memory_working_set_bytes", root, 4096, from, to)
	for _, iface := range []string{"eth0", "cilium_host", "lxc_health", "lxc1a2b3c4d5e6f", "lxc0f1e2d3c4b5a", "lxcaaaaaaaaaaaa", "lxcbbbbbbbbbbbb"} {
		counter(&b, "container_network_receive_bytes_total", root+`,interface="`+iface+`"`, 1000, 0, from, to)
		counter(&b, "container_network_transmit_bytes_total", root+`,interface="`+iface+`"`, 800, 0, from, to)
	}
	s.ingest(&b,
		`kube_pod_info{node="worker-h",pod="api"}`,
		`container_network_receive_bytes_total{node="worker-h",id="/",interface="lxcbbbbbbbbbbbb"}`,
		`container_network_transmit_bytes_total{node="worker-h",id="/",interface="lxcbbbbbbbbbbbb"}`,
	)

	req := s.request("worker-h")
	req.MaxSeries = 3
	got, err := build.ResolveNodePodUsage(s.T().Context(), s.router, req)
	s.Require().NoError(err)
	names := make([]string, len(got.NodeUsage.Interfaces))
	for i, iface := range got.NodeUsage.Interfaces {
		names[i] = iface.Interface
	}
	s.Equal([]string{"cilium_host", "eth0"}, names)
	approxAll(s, got.NodeUsage.Interfaces[1].ReceiveBytesPerSecond, 1000, "eth0 receive")
	approxAll(s, got.NodeUsage.Interfaces[1].TransmitBytesPerSecond, 800, "eth0 transmit")
	s.Require().Len(got.Pods, 1)
	approxAll(s, got.Pods[0].NetworkReceiveBytesPerSecond, 300, "the pod's own traffic is still reported")
}

// Series without a cluster label sit in the `unknown` bucket, which the
// lookup cannot address: a request for the raw cluster c1 matches none of
// them exactly, so the node reads as unobserved rather than adopting them.
func (s *nodePodUsageSuite) TestSeriesWithoutClusterLabel() {
	from, to := usageStart.Add(-5*time.Minute), usageEnd
	const noCluster = `az="zone-a",env="prod",node="worker-g"`
	var b strings.Builder
	for t := from; !t.After(to); t = t.Add(scrape) {
		ms := t.UnixMilli()
		fmt.Fprintf(&b, "kube_pod_info{%s,namespace=\"ns\",pod=\"orphan\",uid=\"u-g\",host_network=\"false\"} 1 %d\n", noCluster, ms)
		fmt.Fprintf(&b, "container_cpu_usage_seconds_total{%s,namespace=\"ns\",pod=\"orphan\",container=\"app\",id=\"/g/app\"} %g %d\n", noCluster, 0.5*t.Sub(from).Seconds(), ms)
		fmt.Fprintf(&b, "container_cpu_usage_seconds_total{%s,id=\"/\"} %g %d\n", noCluster, 2*t.Sub(from).Seconds(), ms)
	}
	s.ingest(&b,
		`kube_pod_info{node="worker-g",pod="orphan"}`,
		`container_cpu_usage_seconds_total{node="worker-g",id="/"}`,
	)

	_, err := build.ResolveNodePodUsage(s.T().Context(), s.router, s.request("worker-g"))
	s.Require().ErrorIs(err, build.ErrNodeNotObserved)
}

func (s *nodePodUsageSuite) TestUnobservedNode() {
	_, err := build.ResolveNodePodUsage(s.T().Context(), s.router, s.request("worker-nowhere"))
	s.Require().ErrorIs(err, build.ErrNodeNotObserved)
}

// ArgoCD Applications through the controller-annotation chain, beside the
// usage: a Deployment pod (ReplicaSet collapsed to its Deployment), a CronJob
// pod that left mid-range (its Job carries no annotation of its own), a Job
// pod that left mid-range with its Job's own tracking-id ending with it, and an
// ownerless pod. The opt-in and a direct ResolvePodApplications call on the
// same data must agree.
func (s *nodePodUsageSuite) TestApplications() {
	from, left := usageStart.Add(-5*time.Minute), usageStart.Add(10*time.Minute)
	var b strings.Builder
	node := `node="worker-app"`
	for _, p := range []struct {
		pod, uid string
		until    time.Time
	}{{"web-abc", "u-w", usageEnd}, {"cron-1", "u-c", left}, {"job-1", "u-j", left}, {"solo-1", "u-s", usageEnd}} {
		labels := node + `,namespace="shop",pod="` + p.pod + `"`
		gauge(&b, "kube_pod_info", labels+`,uid="`+p.uid+`",host_network="false"`, 1, from, p.until)
		counter(&b, "container_cpu_usage_seconds_total", labels+`,container="app",id="/`+p.uid+`/app"`, 0.5, 0, from, p.until)
	}
	gauge(&b, "kube_pod_owner", `namespace="shop",pod="web-abc",owner_kind="ReplicaSet",owner_name="web-7d9",owner_is_controller="true"`, 1, from, usageEnd)
	gauge(&b, "kube_pod_owner", `namespace="shop",pod="cron-1",owner_kind="Job",owner_name="nightly-29000",owner_is_controller="true"`, 1, from, left)
	gauge(&b, "kube_replicaset_owner", `namespace="shop",replicaset="web-7d9",owner_kind="Deployment",owner_name="web",owner_is_controller="true"`, 1, from, usageEnd)
	gauge(&b, "kube_deployment_annotations", `namespace="shop",deployment="web",annotation_argocd_argoproj_io_tracking_id="web-app:apps/Deployment:shop/web"`, 1, from, usageEnd)
	gauge(&b, "kube_job_owner", `namespace="shop",job_name="nightly-29000",owner_kind="CronJob",owner_name="nightly",owner_is_controller="true"`, 1, from, left)
	gauge(&b, "kube_job_annotations", `namespace="shop",job_name="other-job",annotation_argocd_argoproj_io_tracking_id="other-app"`, 1, from, usageEnd)
	gauge(&b, "kube_pod_owner", `namespace="shop",pod="job-1",owner_kind="Job",owner_name="own-job",owner_is_controller="true"`, 1, from, left)
	gauge(&b, "kube_job_annotations", `namespace="shop",job_name="own-job",annotation_argocd_argoproj_io_tracking_id="job-app:batch/Job:shop/own-job"`, 1, from, left)
	gauge(&b, "kube_job_owner", `namespace="shop",job_name="own-job",owner_kind="CronJob",owner_name="nightly",owner_is_controller="true"`, 1, from, left)
	gauge(&b, "kube_cronjob_annotations", `namespace="shop",cronjob="nightly",annotation_argocd_argoproj_io_tracking_id="batch-app:batch/CronJob:shop/nightly"`, 1, from, usageEnd)
	s.ingest(&b,
		`last_over_time(kube_pod_info{node="worker-app",pod="cron-1"}[1h])`,
		`last_over_time(kube_pod_owner{pod="cron-1"}[1h])`,
		`last_over_time(kube_job_owner{job_name="nightly-29000"}[1h])`,
		`last_over_time(kube_job_annotations{job_name="own-job"}[1h])`,
		`last_over_time(kube_pod_owner{pod="job-1"}[1h])`,
		`kube_pod_owner{pod="web-abc"}`,
		`kube_replicaset_owner{replicaset="web-7d9"}`,
		`kube_deployment_annotations{deployment="web"}`,
		`kube_job_annotations{job_name="other-job"}`,
		`kube_cronjob_annotations{cronjob="nightly"}`,
		`container_cpu_usage_seconds_total{node="worker-app",pod="solo-1"}`,
	)
	want := map[string]string{"web-abc": "web-app", "cron-1": "batch-app", "job-1": "job-app", "solo-1": ""}

	req := s.request("worker-app")
	req.ResolveApplications = true
	got, err := build.ResolveNodePodUsage(s.T().Context(), s.router, req)
	s.Require().NoError(err)
	s.False(got.ApplicationsDegraded)
	s.Require().Len(got.Pods, 4)
	apps := map[string]string{}
	pairs := make([]promql.NamePair, 0, len(got.Pods))
	for _, p := range got.Pods {
		apps[p.Pod] = p.Application
		pairs = append(pairs, promql.NamePair{Namespace: p.Namespace, Name: p.Pod})
	}
	s.Equal(want, apps)

	direct, err := build.ResolvePodApplications(s.T().Context(), s.router, build.PodApplicationsRequest{
		Cluster: "c1", AZ: "zone-a", Env: "prod", Pods: pairs,
		At: usageEnd, Window: usageEnd.Sub(usageStart) + got.Lookback,
	})
	s.Require().NoError(err)
	s.Equal(map[promql.NamePair]string{
		{Namespace: "shop", Name: "web-abc"}: "web-app",
		{Namespace: "shop", Name: "cron-1"}:  "batch-app",
		{Namespace: "shop", Name: "job-1"}:   "job-app",
	}, direct)
}
