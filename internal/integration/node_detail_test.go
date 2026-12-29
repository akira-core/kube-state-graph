package integration

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/nodedetail"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// nodeDetailSuite serves GET /v1/node-detail from a Router with its default
// cache over a real VictoriaMetrics, and checks every figure against the rates
// the fixture was written from. It owns its container so its series cannot
// meet another suite's.
type nodeDetailSuite struct {
	VMSuite
	model *ndModel
}

func TestNodeDetail(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(nodeDetailSuite))
}

func (s *nodeDetailSuite) SetupSuite() {
	s.VMSuite.SetupSuite()
	s.model = newNodeDetailModel()
	s.IngestExpFmt(s.model.exposition.String())
	for _, q := range []string{
		`kube_pod_info{node="worker-1",pod="lim"}`,
		`container_cpu_usage_seconds_total{node="worker-1",id="/"}`,
		`node_pressure_io_stalled_seconds_total{node="worker-1"}`,
	} {
		s.Require().True(s.WaitForSeries(q, ndEnd, 30*time.Second), "VM did not observe %s", q)
	}
}

// store is a proxy in front of the container that counts the requests reaching
// it. With only, a series selector, it answers as a store that holds nothing
// else.
func (s *nodeDetailSuite) store(requests *atomic.Int64, only string) string {
	s.T().Helper()
	container, err := url.Parse(s.VMURL())
	s.Require().NoError(err)
	forward := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(container)
		if only != "" {
			q := r.Out.URL.Query()
			q.Set("extra_filters[]", only)
			r.Out.URL.RawQuery = q.Encode()
		}
	}}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		forward.ServeHTTP(w, r)
	}))
	s.T().Cleanup(proxy.Close)
	return proxy.URL
}

// router is a Router with the default guard over one store.
func (s *nodeDetailSuite) router() (*promql.Router, *atomic.Int64) {
	s.T().Helper()
	requests := new(atomic.Int64)
	return s.routerOver(promql.NewBackend("vm", s.store(requests, ""), promql.Families, nil, "", "")), requests
}

func (s *nodeDetailSuite) routerOver(backends ...promql.Backend) *promql.Router {
	s.T().Helper()
	table, err := promql.NewTable(backends)
	s.Require().NoError(err)
	router, err := promql.NewRouter(table, nil, nil)
	s.Require().NoError(err)
	return router
}

func (s *nodeDetailSuite) get(api *httptest.Server) []byte {
	s.T().Helper()
	return s.getEndingAt(api, ndEnd)
}

func (s *nodeDetailSuite) getEndingAt(api *httptest.Server, end time.Time) []byte {
	s.T().Helper()
	return s.getNode(api, ndNode, end.Add(-ndWindow), end)
}

func (s *nodeDetailSuite) getNode(api *httptest.Server, node string, start, end time.Time) []byte {
	s.T().Helper()
	query := url.Values{
		"cluster": {"c1"}, "az": {"zone-a"}, "env": {"prod"}, "node": {node},
		"start": {start.Format(time.RFC3339)}, "end": {end.Format(time.RFC3339)},
	}
	req, err := http.NewRequestWithContext(s.T().Context(), http.MethodGet, api.URL+"/v1/node-detail?"+query.Encode(), nil)
	s.Require().NoError(err)
	resp, err := http.DefaultClient.Do(req)
	s.Require().NoError(err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	s.Require().NoError(err)
	s.Require().Equal(http.StatusOK, resp.StatusCode, string(body))
	return body
}

func (s *nodeDetailSuite) TestRouteFigures() {
	router, _ := s.router()
	raw := s.get(s.StartAPIServer(nil, WithNodeDetailQuerier(router)))
	s.NotContains(string(raw), "null", "an unknown figure is absent")
	var body nodedetail.Body
	s.Require().NoError(json.Unmarshal(raw, &body))

	s.Equal("v1", body.APIVersion)
	s.Equal("available", body.PodPSIStatus)
	s.Equal("available", body.ContainerPSIStatus)
	s.InDelta(build.NodeDetailWaitingThreshold, body.WaitingThreshold, 0)
	s.Empty(body.FailedInputs)
	s.node(body.Node)
	s.pods(body.Pods)
	s.scenarios(body)
}

// figure compares one figure, which the body rounds to 6 significant digits.
// The fixture's lookbacks tile the window and its gap lies on steps, so nothing
// else separates the store's answer from the model's.
func (s *nodeDetailSuite) figure(want float64, got *float64, what string) {
	s.T().Helper()
	if s.NotNil(got, what) {
		s.InDelta(want, *got, max(1e-9, 1e-5*math.Abs(want)), what)
	}
}

func (s *nodeDetailSuite) node(n nodedetail.Node) {
	s.T().Helper()
	m := s.model
	s.Equal("zone-a-prod-c1", n.Cluster)
	s.Equal(ndNode, n.Name)
	s.Equal("available", n.PSIStatus)
	for _, r := range []struct {
		name            string
		got             nodedetail.NodeResource
		usage, capacity float64
	}{
		{"cpu", n.CPU, m.mean(ndSeries{signal: "cpu"}), ndCPUCapacity},
		{"memory", n.Memory, m.mean(ndSeries{signal: "mem"}), ndMemoryCapacity},
		{name: "io", got: n.IO},
	} {
		what := "node " + r.name
		s.Require().NotNil(r.got.PSI, what)
		mean, peak := m.nodeRatio(r.name + "_waiting")
		s.figure(mean, r.got.PSI.Waiting, what+" waiting")
		s.figure(peak, r.got.PSI.WaitingPeak, what+" waiting_peak")
		if r.name == "cpu" {
			s.Nil(r.got.PSI.Stalled, "the kernel defines no stalled ratio for a machine's CPU")
		} else {
			stalled, _ := m.nodeRatio(r.name + "_stalled")
			s.figure(stalled, r.got.PSI.Stalled, what+" stalled")
		}
		if r.name == "io" {
			s.Equal(nodedetail.NodeResource{PSI: r.got.PSI}, r.got, "I/O is pressure only")
			continue
		}
		under := m.under(ndSeries{signal: ndUsageSignal(r.name)}, r.name)
		s.figure(r.usage, r.got.Usage, what+" usage")
		s.figure(under, r.got.UsageUnderPressure, what+" usage_under_pressure")
		s.figure(r.capacity, r.got.Capacity, what+" capacity")
		s.figure(under/r.capacity, r.got.UtilizationUnderPressure, what+" utilization_under_pressure")
		s.Require().NotNil(r.got.UnattributedShare, what)
		s.InDelta(m.unattributed(r.name), *r.got.UnattributedShare, 1e-5, what+" unattributed_share")
	}
}

func ndUsageSignal(resource string) string {
	if resource == "memory" {
		return "mem"
	}
	return "cpu"
}

// podUsage is the pod's usage of a resource: the sum of its containers'.
func (m *ndModel) podUsage(pod, resource string) (mean, under float64) {
	for _, c := range m.containers(pod) {
		key := ndSeries{pod, c, ndUsageSignal(resource)}
		mean += m.mean(key)
		under += m.under(key, resource)
	}
	return mean, under
}

func (m *ndModel) share(pod, resource string) float64 {
	_, under := m.podUsage(pod, resource)
	return under / m.under(ndSeries{signal: ndUsageSignal(resource)}, resource)
}

func (m *ndModel) unattributed(resource string) float64 {
	sum := 0.0
	for _, p := range m.pods {
		sum += m.share(p.name, resource)
	}
	return max(0, 1-sum)
}

// waited reports whether the pod counts as waiting for resource.
func (m *ndModel) waited(pod, resource string) bool {
	return len(m.containers(pod)) > 0 &&
		m.under(ndSeries{pod: pod, signal: resource + "_waiting"}, resource) >= build.NodeDetailWaitingThreshold
}

func (m *ndModel) otherWaiting(pod, resource string) int {
	others := 0
	for _, p := range m.pods {
		if p.name != pod && m.waited(p.name, resource) {
			others++
		}
	}
	return others
}

// psi compares the four ratios of one cgroup.
func (s *nodeDetailSuite) psi(key ndSeries, resource string, got *nodedetail.PSI, what string) {
	s.T().Helper()
	if !s.NotNil(got, what) {
		return
	}
	waiting := ndSeries{key.pod, key.container, resource + "_waiting"}
	stalled := ndSeries{key.pod, key.container, resource + "_stalled"}
	s.figure(s.model.mean(waiting), got.Waiting, what+" waiting")
	s.figure(s.model.under(waiting, resource), got.WaitingUnderPressure, what+" waiting_under_pressure")
	s.figure(s.model.mean(stalled), got.Stalled, what+" stalled")
	s.figure(s.model.under(stalled, resource), got.StalledUnderPressure, what+" stalled_under_pressure")
}

func (s *nodeDetailSuite) pods(got []nodedetail.Pod) {
	s.T().Helper()
	s.Require().Len(got, len(s.model.pods))
	for i, want := range s.model.pods {
		p, name := got[i], want.namespace+"/"+want.name
		s.Require().Equal(name, p.Namespace+"/"+p.Name, "pods are ordered by name")
		s.ElementsMatch(want.uids, p.UIDs, name)
		s.IsNonDecreasing(p.UIDs, name)
		s.False(p.HostNetwork, name)
		for _, r := range []struct {
			resource string
			got      nodedetail.PodResource
		}{{"cpu", p.CPU}, {"memory", p.Memory}, {"io", p.IO}} {
			s.podResource(want.name, r.resource, r.got, name+" "+r.resource)
		}
		s.containers(want.name, p.Containers, name)
	}
}

func (s *nodeDetailSuite) podResource(pod, resource string, got nodedetail.PodResource, what string) {
	s.T().Helper()
	m := s.model
	s.Require().NotNil(got.OtherWaitingPods, what)
	s.Equal(m.otherWaiting(pod, resource), *got.OtherWaitingPods, what+" other_waiting_pods")

	share, limited := m.throttled(pod)
	if resource == "cpu" && limited {
		s.figure(share, got.ThrottledUnderPressure, what+" throttled_under_pressure")
	} else {
		s.Nil(got.ThrottledUnderPressure, what+" has no limit to be throttled by")
	}
	// A pod only kube-state-metrics lists has nothing but the count.
	if len(m.containers(pod)) == 0 {
		s.Equal(nodedetail.PodResource{OtherWaitingPods: got.OtherWaitingPods}, got, what)
		return
	}
	s.psi(ndSeries{pod: pod}, resource, got.PSI, what)
	if resource == "io" {
		s.Nil(got.Usage, what)
		s.Nil(got.UsageUnderPressure, what)
		s.Nil(got.Share, what)
		return
	}
	mean, under := m.podUsage(pod, resource)
	s.figure(mean, got.Usage, what+" usage")
	s.figure(under, got.UsageUnderPressure, what+" usage_under_pressure")
	s.figure(m.share(pod, resource), got.Share, what+" share")
}

func (s *nodeDetailSuite) containers(pod string, got []nodedetail.Container, what string) {
	s.T().Helper()
	names := make([]string, 0, len(got))
	for _, c := range got {
		names = append(names, c.Name)
	}
	// No entry for the pause container, however it is named.
	s.Require().Equal(append([]string{}, s.model.containers(pod)...), names, what)
	for _, c := range got {
		key := ndSeries{pod: pod, container: c.Name}
		for _, r := range []struct {
			resource string
			got      nodedetail.ContainerResource
		}{{"cpu", c.CPU}, {"memory", c.Memory}, {"io", c.IO}} {
			s.psi(key, r.resource, r.got.PSI, what+"/"+c.Name+" "+r.resource)
		}
	}
}

// scenarios states what the fixture's pods are there to show, in round numbers,
// so that a mistake shared by the model and the store's queries would still
// show.
func (s *nodeDetailSuite) scenarios(body nodedetail.Body) {
	s.T().Helper()
	pods := map[string]nodedetail.Pod{}
	for _, p := range body.Pods {
		pods[p.Name] = p
	}
	near := func(want, delta float64, got *float64, what string) {
		s.T().Helper()
		if s.NotNil(got, what) {
			s.InDelta(want, *got, delta, what)
		}
	}
	near(0.8, 0.01, pods["flap"].CPU.Usage, "a container up one minute in five at 4 cores")
	near(0.2, 0.01, pods["loop"].CPU.PSI.Waiting, "waits 40% of a container up every other minute")
	near(0.2, 0.01, pods["sts"].CPU.PSI.Waiting, "successive pod cgroups add up")
	near(2.0/12, 0.02, pods["cron"].CPU.Usage, "2 cores for a twelfth of the window")
	near(0.95, 1e-6, pods["lim"].CPU.ThrottledUnderPressure, "the sidecar does not halve the figure")
	near(0.8, 1e-6, pods["plim"].CPU.ThrottledUnderPressure, "the pod's own limit stops neither container's cgroup")
	s.Greater(*pods["hog"].CPU.UsageUnderPressure, 2**pods["hog"].CPU.Usage, "bursts while the node waits")
	s.Less(*pods["api"].CPU.UsageUnderPressure, *pods["api"].CPU.Usage, "pushed aside")
	// The pod's own ratio, which neither adding nor picking from its containers'
	// would give.
	ioB := pods["io-b"]
	s.Require().Len(ioB.Containers, 2)
	s.Greater(*ioB.IO.PSI.WaitingUnderPressure,
		*ioB.Containers[0].IO.PSI.WaitingUnderPressure+*ioB.Containers[1].IO.PSI.WaitingUnderPressure)
}

// Two identical calls inside one cache lifetime reach the store once.
func (s *nodeDetailSuite) TestRepeatedCallAddsNoStoreRequest() {
	router, requests := s.router()
	api := s.StartAPIServer(nil, WithNodeDetailQuerier(router))

	first := s.get(api)
	s.Require().EqualValues(13, requests.Load(), "one label query and twelve instant queries")
	s.Equal(string(first), string(s.get(api)))
	s.EqualValues(13, requests.Load())
}

// The fixture has a cAdvisor gap, which the figures leave out by time when the
// store lists the missing steps and by the series themselves when it does not.
// Both give the same body.
func (s *nodeDetailSuite) TestMissingStepsReadFails() {
	container, err := url.Parse(s.VMURL())
	s.Require().NoError(err)
	forward := httputil.NewSingleHostReverseProxy(container)
	var refused, bySeries atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		form, _ := url.ParseQuery(string(body))
		switch query := form.Get("query"); {
		case strings.Contains(query, "count_values("):
			refused.Add(1)
			http.Error(w, "refused", http.StatusUnprocessableEntity)
			return
		case strings.Contains(query, " offset "):
			bySeries.Add(1)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		forward.ServeHTTP(w, r)
	}))
	s.T().Cleanup(proxy.Close)

	router, _ := s.router()
	want := s.get(s.StartAPIServer(nil, WithNodeDetailQuerier(router)))
	without := s.routerOver(promql.NewBackend("vm", proxy.URL, promql.Families, nil, "", ""))
	s.Equal(string(want), string(s.get(s.StartAPIServer(nil, WithNodeDetailQuerier(without)))))
	s.EqualValues(1, refused.Load())
	s.EqualValues(9, bySeries.Load())
}

// What happened after the last step before the window's end is in no figure.
func (s *nodeDetailSuite) TestEndBetweenTwoSteps() {
	router, _ := s.router()
	api := s.StartAPIServer(nil, WithNodeDetailQuerier(router))
	s.Equal(string(s.get(api)), string(s.getEndingAt(api, ndEnd.Add(90*time.Second))))
}

// Two kubelet stores of one zone, one with node_exporter's series and one with
// cAdvisor's: every figure under pressure is absent and all others are those of
// a single store.
func (s *nodeDetailSuite) TestPressureAndUsageInDifferentStores() {
	decode := func(router *promql.Router) (body nodedetail.Body) {
		s.T().Helper()
		s.Require().NoError(json.Unmarshal(s.get(s.StartAPIServer(nil, WithNodeDetailQuerier(router))), &body))
		return body
	}
	one, _ := s.router()
	want := decode(one)
	forgetUnderPressure(&want)

	var requests atomic.Int64
	for cadvisor, nodeExporter := range map[string]string{"a": "b", "b": "a"} {
		got := decode(s.routerOver(
			promql.NewBackend(cadvisor, s.store(&requests, `{__name__!~"node_pressure_.+"}`), promql.Families, nil, "", ""),
			promql.NewBackend(nodeExporter, s.store(&requests, `{__name__=~"node_pressure_.+"}`), []promql.Family{promql.FamilyKubelet}, nil, "", ""),
		))
		s.Equal(want, got, "cAdvisor in store %q", cadvisor)
	}
}

// The first steps of a window that begins as scraping stops count on samples
// from before it, which is no usage of the window.
func (s *nodeDetailSuite) TestWindowBeginsAsScrapingStops() {
	router, _ := s.router()
	api := s.StartAPIServer(nil, WithNodeDetailQuerier(router))
	start := ndStart.Add(ndGapFrom)
	var body nodedetail.Body
	s.Require().NoError(json.Unmarshal(s.getNode(api, ndNode, start, start.Add(2*time.Minute)), &body))
	s.Require().NotEmpty(body.Pods)
	for _, p := range body.Pods {
		s.Nil(p.CPU.Usage, p.Name)
	}
}

// Two stores hold the same node for different parts of the window. Each query is
// answered by one of them, so a pod's sum must be divided by the steps of the
// store that summed it, and a store too young to have a step must not answer
// for the one that has them all.
func (s *nodeDetailSuite) TestStoresWithUnequalHistory() {
	const node = "worker-2"
	s.ingestCopy(node, "full", ndWindow+ndPre, true, true)
	s.ingestCopy(node, "root-only", ndWindow+ndPre, false, false)
	s.ingestCopy(node, "no-pod-pressure", 2*time.Hour, true, false)
	s.ingestCopy(node, "new", 3*time.Minute, true, true)

	var requests atomic.Int64
	decode := func(copies ...string) (body nodedetail.Body) {
		s.T().Helper()
		backends := make([]promql.Backend, 0, len(copies))
		for i, c := range copies {
			families := []promql.Family{promql.FamilyKubelet}
			if c == "full" {
				families = promql.Families
			}
			backends = append(backends, promql.NewBackend(strconv.Itoa(i), s.store(&requests, `{copy="`+c+`"}`), families, nil, "", ""))
		}
		api := s.StartAPIServer(nil, WithNodeDetailQuerier(s.routerOver(backends...)))
		s.Require().NoError(json.Unmarshal(s.getNode(api, node, ndStart, ndEnd), &body))
		return body
	}

	full := decode("full")
	s.Require().Len(full.Pods, 1)
	s.figure(1, full.Pods[0].CPU.Usage, "usage")
	s.figure(0.25, full.Pods[0].CPU.PSI.Waiting, "waiting")
	s.figure(0.25, full.Pods[0].CPU.PSI.WaitingUnderPressure, "waiting under pressure")
	s.Equal(full, decode("new", "full"), "a store with less than one lookback answers nothing")

	rootFirst := decode("root-only", "full")
	s.Require().Len(rootFirst.Pods, 1)
	s.Require().NotNil(full.Pods[0].Memory.Usage)
	s.Equal(full.Pods[0].CPU.Usage, rootFirst.Pods[0].CPU.Usage, "a store without pod usage answers no pod usage")
	s.Equal(full.Pods[0].Memory.Usage, rootFirst.Pods[0].Memory.Usage)

	mixed := decode("no-pod-pressure", "full")
	s.Require().Len(mixed.Pods, 1)
	web := mixed.Pods[0]
	s.figure(1, web.CPU.Usage, "usage")
	s.figure(0.25, web.CPU.PSI.Waiting, "waiting")
	s.figure(0.25, web.Containers[0].CPU.PSI.Waiting, "container waiting")
	s.Nil(web.CPU.PSI.WaitingUnderPressure, "the store that weighs holds no pod pressure")
	s.Nil(web.CPU.OtherWaitingPods)
}

// ingestCopy writes the last history of a node as one store holds it: a pod
// that used one core throughout and waited half the time in the first half of
// the window, on a node that waited a fifth of the time.
func (s *nodeDetailSuite) ingestCopy(node, name string, history time.Duration, podUsage, podPressure bool) {
	s.T().Helper()
	var out strings.Builder
	counters := map[string]float64{}
	sample := func(metric, labels string, value float64, offset time.Duration) {
		if offset > ndWindow-history {
			fmt.Fprintf(&out, "%s{az=%q,env=%q,cluster=%q,node=%q,copy=%q%s} %g %d\n",
				metric, "zone-a", "prod", "c1", node, name, labels, value, ndStart.Add(offset).UnixMilli())
		}
	}
	count := func(metric, labels string, rate float64, offset time.Duration) {
		counters[metric+labels] += rate * scrape.Seconds()
		sample(metric, labels, 1000+counters[metric+labels], offset)
	}
	const pod = `,namespace="shop",pod="web"`
	for o := scrape - ndPre; o <= ndWindow; o += scrape {
		sample("kube_pod_info", pod+`,uid="web-0"`, 1, o)
		count("container_cpu_usage_seconds_total", `,id="/"`, 1.5, o)
		if podUsage {
			count("container_cpu_usage_seconds_total", pod+`,container="app",image="i"`, 1, o)
			sample("container_memory_working_set_bytes", pod+`,container="app",image="i"`, 1e8, o)
		}
		waiting := 0.0
		if o > 0 && o <= ndWindow/2 {
			waiting = 0.5
		}
		for _, r := range []string{"cpu", "memory", "io"} {
			count("node_pressure_"+r+"_waiting_seconds_total", "", 0.2, o)
			if !podPressure {
				continue
			}
			for _, kind := range []string{"waiting", "stalled"} {
				metric := "container_pressure_" + r + "_" + kind + "_seconds_total"
				count(metric, pod+`,container="",image=""`, waiting, o)
				count(metric, pod+`,container="app",image="i"`, waiting, o)
			}
		}
	}
	s.IngestExpFmt(out.String())
	s.Require().True(s.WaitForSeries(`node_pressure_io_waiting_seconds_total{copy="`+name+`"}`, ndEnd, 30*time.Second))
}

func forgetUnderPressure(b *nodedetail.Body) {
	for _, n := range []*nodedetail.NodeResource{&b.Node.CPU, &b.Node.Memory} {
		n.UsageUnderPressure, n.UtilizationUnderPressure, n.UnattributedShare = nil, nil, nil
	}
	forget := func(psi *nodedetail.PSI) {
		if psi != nil {
			psi.WaitingUnderPressure, psi.StalledUnderPressure = nil, nil
		}
	}
	for i := range b.Pods {
		p := &b.Pods[i]
		for _, r := range []*nodedetail.PodResource{&p.CPU, &p.Memory, &p.IO} {
			r.UsageUnderPressure, r.Share, r.ThrottledUnderPressure, r.OtherWaitingPods = nil, nil, nil, nil
			forget(r.PSI)
		}
		for _, c := range p.Containers {
			forget(c.CPU.PSI)
			forget(c.Memory.PSI)
			forget(c.IO.PSI)
		}
	}
}

// The series lookup's pressure opt-in reads the same node at every step. Its
// ratios are rates, which match the model wherever both ends of a lookback were
// scraped; the pods compared are the ones that keep one series throughout.
func (s *nodeDetailSuite) TestPressureSeries() {
	router, _ := s.router()
	got, err := build.ResolveNodePodUsage(s.T().Context(), router, build.NodePodUsageRequest{
		Cluster: "c1", AZ: "zone-a", Env: "prod", Node: ndNode,
		Start: ndStart, End: ndEnd, Step: ndStep, ResolvePressure: true,
	})
	s.Require().NoError(err)
	s.Require().Equal(ndStep, got.Lookback)
	s.Equal(build.PressureAvailable, got.NodePressure.Status)
	s.Equal(build.PressureAvailable, got.PodPressureStatus)

	steps := append([]time.Duration{0}, ndSteps()...)
	for signal, points := range map[string][]build.UsagePoint{
		"cpu_waiting":    got.NodePressure.CPUWaiting,
		"memory_waiting": got.NodePressure.MemoryWaiting,
		"memory_stalled": got.NodePressure.MemoryStalled,
		"io_waiting":     got.NodePressure.IOWaiting,
		"io_stalled":     got.NodePressure.IOStalled,
	} {
		s.points(ndSeries{signal: signal}, steps, points)
	}

	var clean []time.Duration
	for _, o := range steps {
		if ndScraped(o) && ndScraped(o-ndStep) {
			clean = append(clean, o)
		}
	}
	checked := 0
	for _, p := range got.Pods {
		switch p.Pod {
		case "hog", "api", "io-a", "io-b", "io-c", "lim", "plim":
		default:
			continue
		}
		checked++
		for signal, points := range map[string][]build.UsagePoint{
			"cpu_waiting":    p.Pressure.CPUWaiting,
			"cpu_stalled":    p.Pressure.CPUStalled,
			"memory_waiting": p.Pressure.MemoryWaiting,
			"memory_stalled": p.Pressure.MemoryStalled,
			"io_waiting":     p.Pressure.IOWaiting,
			"io_stalled":     p.Pressure.IOStalled,
		} {
			s.points(ndSeries{pod: p.Pod, signal: signal}, clean, points)
		}
		s.throttledPoints(p, clean)
	}
	s.Equal(7, checked)
}

// points requires a point at every one of steps, equal to the model's mean over
// the step's lookback.
func (s *nodeDetailSuite) points(key ndSeries, steps []time.Duration, points []build.UsagePoint) {
	s.T().Helper()
	byOffset := map[time.Duration]float64{}
	for _, p := range points {
		byOffset[p.At.Sub(ndStart)] = p.Value
	}
	for _, o := range steps {
		v, ok := byOffset[o]
		if !s.True(ok, "%v has no point at %s", key, o) || !s.InDelta(s.model.at(key, o), v, 1e-6, "%v at %s", key, o) {
			return
		}
	}
}

func (s *nodeDetailSuite) throttledPoints(p build.PodUsage, steps []time.Duration) {
	s.T().Helper()
	share, limited := s.model.throttled(p.Pod)
	if !limited {
		s.Empty(p.Pressure.CPUThrottledRatio, "%s has no limit", p.Pod)
		return
	}
	s.GreaterOrEqual(len(p.Pressure.CPUThrottledRatio), len(steps))
	for _, point := range p.Pressure.CPUThrottledRatio {
		s.InDelta(share, point.Value, 1e-6, "%s's most throttled cgroup at %s", p.Pod, point.At)
	}
}

// Every check query the operator documentation gives for a node detail matches
// the fixture, whose identity labels are the ones the documentation shows.
func (s *nodeDetailSuite) TestDocumentedCheckQueries() {
	doc, err := os.ReadFile("../../docs/upstream-metrics.md")
	s.Require().NoError(err)
	_, section, found := strings.Cut(string(doc), "\n### Check queries\n")
	s.Require().True(found)
	_, block, found := strings.Cut(section, "```promql\n")
	s.Require().True(found)
	block, _, found = strings.Cut(block, "```")
	s.Require().True(found)

	ran := 0
	for line := range strings.Lines(block) {
		query := strings.TrimSpace(line)
		if query == "" || strings.HasPrefix(query, "#") {
			continue
		}
		ran++
		s.Positive(s.count(query), query)
	}
	s.Equal(25, ran, "2 state, 4 usage, 12 pod and container PSI, 5 node PSI and 2 CPU period queries")
}

// count evaluates a count(...) query at the window's end; 0 is an empty result.
func (s *nodeDetailSuite) count(query string) float64 {
	s.T().Helper()
	v := url.Values{"query": {query}, "time": {strconv.FormatInt(ndEnd.Unix(), 10)}, "nocache": {"1"}}
	resp, err := s.vmGet(s.VMURL() + "/api/v1/query?" + v.Encode())
	s.Require().NoError(err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	s.Require().NoError(err)
	s.Require().Equal(http.StatusOK, resp.StatusCode, string(body))
	var out struct {
		Data struct {
			Result []struct {
				Value [2]any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	s.Require().NoError(json.Unmarshal(body, &out))
	if len(out.Data.Result) == 0 {
		return 0
	}
	text, ok := out.Data.Result[0].Value[1].(string)
	s.Require().True(ok)
	n, err := strconv.ParseFloat(text, 64)
	s.Require().NoError(err)
	return n
}
