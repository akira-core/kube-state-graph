package integration

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// The node detail fixture is a model of rates, one per cgroup and signal every
// scrape. The exposition is written from it, and the expected figures are
// computed from it by the definitions of the figures, so no expectation comes
// from a query or from the code under test.
//
// The window is 12 hours, which is read in 5-minute steps over 5-minute
// lookbacks. The lookbacks then tile the window, and the cAdvisor gap starts
// and ends on a step, so every step either has a sample at both ends of its
// lookback or none near one end. That makes the store's answers exact, which a
// lookback longer than the step would not.
const (
	ndNode   = "worker-1"
	ndWindow = 12 * time.Hour
	ndStep   = 5 * time.Minute
	ndPre    = 20 * time.Minute
	// ndTail is scraped after the window's last step.
	ndTail = 2 * time.Minute
	// ndProbe is the range the figures look for a cAdvisor sample in, at each
	// end of a lookback.
	ndProbe = 2 * time.Minute

	ndHotFrom = 5 * time.Hour
	ndHotTo   = 7 * time.Hour
	// The cAdvisor gap (from, to] covers the second half of the incident.
	ndGapFrom = 6 * time.Hour
	ndGapTo   = 7 * time.Hour

	ndCPUCapacity    = 16.0
	ndMemoryCapacity = 64e9
)

var (
	ndEnd   = fixedNow
	ndStart = fixedNow.Add(-ndWindow)

	ndResources = []string{"cpu", "memory", "io"}
	ndKinds     = []string{"waiting", "stalled"}
)

// The sample i is taken at ndStart-ndPre+i*scrape and stands for the scrape
// interval ending there.
var ndSamples = int((ndPre + ndWindow + ndTail) / scrape)

func ndOffset(i int) time.Duration { return time.Duration(i)*scrape - ndPre }

func ndIndex(offset time.Duration) int { return int((offset + ndPre) / scrape) }

func ndScraped(offset time.Duration) bool { return offset <= ndGapFrom || offset > ndGapTo }

// ndHot is true again after the last step, so a figure that took in anything
// after it would show.
func ndHot(offset time.Duration) bool {
	return offset > ndHotFrom && offset <= ndHotTo || offset > ndWindow
}

// pick is hot during the incident and calm otherwise.
func pick(offset time.Duration, hot, calm float64) float64 {
	if ndHot(offset) {
		return hot
	}
	return calm
}

// ndRatio is the share of time a cgroup waited and stood still.
type ndRatio struct{ waiting, stalled float64 }

// ndValues is what one cgroup did during one scrape interval, by signal: cpu
// (cores), mem (bytes), periods and throttled (CFS periods per second) and
// <resource>_<kind> (PSI ratios).
type ndValues map[string]float64

func ndPSI(cpu, memory, io ndRatio) ndValues {
	out := ndValues{}
	for i, r := range []ndRatio{cpu, memory, io} {
		out[ndResources[i]+"_waiting"] = r.waiting
		out[ndResources[i]+"_stalled"] = r.stalled
	}
	return out
}

func (v ndValues) with(kv ndValues) ndValues {
	out := maps.Clone(v)
	maps.Copy(out, kv)
	return out
}

func ndUse(cpu, mem float64) ndValues { return ndValues{"cpu": cpu, "mem": mem} }

// ndCgroup is one cgroup as scraped at one instant. An empty container is the
// pod's own cgroup; another run is another series.
type ndCgroup struct {
	container, run string
	values         ndValues
}

type ndPod struct {
	namespace, name string
	// pause also exports pressure for the pod's pause container, the way
	// containerd (no container name, an image) and others (POD) name it.
	pause bool
	// uids are the UIDs kube-state-metrics reports, each for an equal part of
	// the window. None means kube-state-metrics never saw the pod.
	uids    []string
	cgroups func(offset time.Duration) []ndCgroup
}

// ndRuns tells whether a container that runs for a minute every period is up at
// offset, and which run that is.
func ndRuns(offset, period time.Duration) (string, bool) {
	o := offset + 24*time.Hour - scrape // keeps the division of a negative offset out
	return fmt.Sprint(int(o / period)), o%period < time.Minute
}

// ndPods are the pods of the node, in the order a node detail lists them.
func ndPods() []ndPod {
	return []ndPod{
		ndHog(),
		ndIOPod("io-a", ndRatio{0.05, 0.02}),
		ndIOTwoContainers(),
		ndIOPod("io-c", ndRatio{0.5, 0.2}),
		ndRecreated(),
		ndShortLived(),
		ndRestarting(),
		{namespace: "jobs", name: "ghost", uids: []string{"u-ghost"}, cgroups: func(time.Duration) []ndCgroup { return nil }},
		ndLooping(),
		ndDisplaced(),
		ndSelfLimited(),
		ndPodLimited(),
	}
}

// ndHog is the busy pod.
func ndHog() ndPod {
	return ndPod{namespace: "batch", name: "hog", pause: true, uids: []string{"u-hog"}, cgroups: func(o time.Duration) []ndCgroup {
		psi := ndPSI(ndRatio{0.02, 0}, ndRatio{0.01, 0.005}, ndRatio{0.02, 0.01})
		return []ndCgroup{
			{values: psi},
			{container: "app", values: psi.with(ndUse(pick(o, 13, 1), pick(o, 13e9, 2e9)))},
		}
	}}
}

func ndIO(o time.Duration, hot ndRatio) ndValues {
	calm := ndRatio{0.01, 0.004}
	return ndPSI(ndRatio{0.03, 0}, ndRatio{}, ndRatio{pick(o, hot.waiting, calm.waiting), pick(o, hot.stalled, calm.stalled)})
}

func ndIOPod(name string, hot ndRatio) ndPod {
	return ndPod{namespace: "data", name: name, uids: []string{"u-" + name}, cgroups: func(o time.Duration) []ndCgroup {
		return []ndCgroup{
			{values: ndIO(o, hot)},
			{container: "app", values: ndIO(o, hot).with(ndUse(0.2, 1e9))},
		}
	}}
}

// ndIOTwoContainers waits for I/O in its main container and hardly in its
// sidecar; the pod's own ratios are neither their sum nor their maximum.
func ndIOTwoContainers() ndPod {
	return ndPod{namespace: "data", name: "io-b", uids: []string{"u-io-b"}, cgroups: func(o time.Duration) []ndCgroup {
		return []ndCgroup{
			{values: ndIO(o, ndRatio{0.8, 0.65})},
			{container: "app", values: ndIO(o, ndRatio{0.7, 0.55}).with(ndUse(0.2, 1e9))},
			{container: "sidecar", values: ndIO(o, ndRatio{0.02, 0.005}).with(ndUse(0.05, 1e8))},
		}
	}}
}

// ndRecreated is a pod recreated under its name every 2 minutes, with a new
// pod cgroup each time, so several of its runs fall into one lookback.
func ndRecreated() ndPod {
	return ndPod{namespace: "data", name: "sts", uids: []string{"u-sts-b", "u-sts-a"}, cgroups: func(o time.Duration) []ndCgroup {
		run, up := ndRuns(o, 2*time.Minute)
		if !up {
			return nil
		}
		psi := ndPSI(ndRatio{0.4, 0.3}, ndRatio{0.4, 0.3}, ndRatio{0.4, 0.3})
		return []ndCgroup{
			{run: run, values: psi},
			{container: "app", run: run, values: psi.with(ndUse(0.3, 3e8))},
		}
	}}
}

// ndShortLived runs for one twelfth of the window, outside the incident.
func ndShortLived() ndPod {
	return ndPod{namespace: "jobs", name: "cron", uids: []string{"u-cron"}, cgroups: func(o time.Duration) []ndCgroup {
		if o <= 3*time.Hour || o > 4*time.Hour {
			return nil
		}
		psi := ndPSI(ndRatio{0.4, 0.1}, ndRatio{0.02, 0.01}, ndRatio{})
		return []ndCgroup{{values: psi}, {container: "app", values: psi.with(ndUse(2, 2e9))}}
	}}
}

// ndRestarting has a container that restarts every 5 minutes and runs for one.
func ndRestarting() ndPod {
	return ndPod{namespace: "jobs", name: "flap", uids: []string{"u-flap"}, cgroups: func(o time.Duration) []ndCgroup {
		run, up := ndRuns(o, 5*time.Minute)
		if !up {
			return []ndCgroup{{values: ndPSI(ndRatio{}, ndRatio{}, ndRatio{})}}
		}
		psi := ndPSI(ndRatio{0.3, 0.2}, ndRatio{0.05, 0.02}, ndRatio{0.02, 0.01})
		return []ndCgroup{{values: psi}, {container: "app", run: run, values: psi.with(ndUse(4, 4e9))}}
	}}
}

// ndLooping has a container that runs several times within one lookback, and no
// kube-state-metrics series.
func ndLooping() ndPod {
	return ndPod{namespace: "jobs", name: "loop", cgroups: func(o time.Duration) []ndCgroup {
		run, up := ndRuns(o, 2*time.Minute)
		if !up {
			return []ndCgroup{{values: ndPSI(ndRatio{}, ndRatio{}, ndRatio{})}}
		}
		psi := ndPSI(ndRatio{0.4, 0.3}, ndRatio{0.4, 0.3}, ndRatio{0.4, 0.3})
		return []ndCgroup{{values: psi}, {container: "app", run: run, values: psi.with(ndUse(0.5, 2e8))}}
	}}
}

// ndDisplaced uses less while the node waits, and its two containers wait
// during the same time.
func ndDisplaced() ndPod {
	return ndPod{namespace: "shop", name: "api", pause: true, uids: []string{"u-api"}, cgroups: func(o time.Duration) []ndCgroup {
		psi := ndPSI(
			ndRatio{pick(o, 0.4, 0.05), pick(o, 0.25, 0.01)},
			ndRatio{pick(o, 0.1, 0.01), pick(o, 0.05, 0)},
			ndRatio{},
		)
		return []ndCgroup{
			{values: psi},
			{container: "app", values: psi.with(ndUse(pick(o, 1.2, 2.4), 1.5e9))},
			{container: "side", values: psi.with(ndUse(pick(o, 0.3, 0.6), 5e8))},
		}
	}}
}

// ndSelfLimited is held back by its own CPU limit, beside a limited sidecar
// that never is.
func ndSelfLimited() ndPod {
	return ndPod{namespace: "shop", name: "lim", uids: []string{"u-lim"}, cgroups: func(time.Duration) []ndCgroup {
		waits := ndPSI(ndRatio{0.75, 0.7}, ndRatio{}, ndRatio{})
		return []ndCgroup{
			{values: waits.with(ndValues{"periods": 10, "throttled": 1})},
			{container: "app", values: waits.with(ndUse(0.5, 5e8)).with(ndValues{"periods": 10, "throttled": 9.5})},
			{container: "sidecar", values: ndPSI(ndRatio{}, ndRatio{}, ndRatio{}).with(ndUse(0.1, 1e8)).with(ndValues{"periods": 10, "throttled": 0})},
		}
	}}
}

// ndPodLimited has one CPU limit for the whole pod, which its two containers use
// up together: the pod's own cgroup is stopped, and neither container's is.
func ndPodLimited() ndPod {
	return ndPod{namespace: "shop", name: "plim", uids: []string{"u-plim"}, cgroups: func(time.Duration) []ndCgroup {
		waits := ndPSI(ndRatio{0.6, 0.5}, ndRatio{}, ndRatio{})
		running := waits.with(ndUse(0.5, 5e8)).with(ndValues{"periods": 10, "throttled": 0})
		return []ndCgroup{
			{values: waits.with(ndValues{"periods": 10, "throttled": 8})},
			{container: "app", values: running},
			{container: "worker", values: running},
		}
	}}
}

// ndSeries names one truth series. The node's has no pod; a pod's own cgroup
// has no container.
type ndSeries struct{ pod, container, signal string }

// ndModel is the fixture: the exposition and the rates it was written from.
type ndModel struct {
	pods []ndPod
	// rates holds one value per sample index; an absent cgroup is 0.
	rates      map[ndSeries][]float64
	exposition strings.Builder
	counters   map[string]float64
}

func newNodeDetailModel() *ndModel {
	m := &ndModel{pods: ndPods(), rates: map[ndSeries][]float64{}, counters: map[string]float64{}}
	for i := 1; i <= ndSamples; i++ {
		m.scrape(i)
		if ndOffset(i)%ndStep == 0 {
			m.stateMetrics(ndOffset(i))
		}
	}
	return m
}

func (m *ndModel) record(key ndSeries, i int, v float64) {
	if m.rates[key] == nil {
		m.rates[key] = make([]float64, ndSamples+1)
	}
	m.rates[key][i] += v
}

func (m *ndModel) sample(metric, labels string, value float64, offset time.Duration) {
	fmt.Fprintf(&m.exposition, "%s{%s,node=%q%s} %g %d\n",
		metric, usageLabels, ndNode, labels, value, ndStart.Add(offset).UnixMilli())
}

// count advances a counter by one scrape at rate, and writes it unless the
// scrape failed: the counter keeps rising through a gap.
func (m *ndModel) count(metric, labels string, rate, base float64, offset time.Duration, scraped bool) {
	key := metric + labels
	if _, ok := m.counters[key]; !ok {
		m.counters[key] = base
	}
	m.counters[key] += rate * scrape.Seconds()
	if scraped {
		m.sample(metric, labels, m.counters[key], offset)
	}
}

// scrape writes every cgroup's sample i, then the node's own.
func (m *ndModel) scrape(i int) {
	o := ndOffset(i)
	cores, bytes := 0.4, 2e9 // system daemons, outside every pod
	for _, p := range m.pods {
		for _, c := range p.cgroups(o) {
			m.cgroup(p, c, i)
			cores += c.values["cpu"]
			bytes += c.values["mem"]
		}
		if p.pause {
			m.pauseSeries(p, o)
		}
	}
	m.count("container_cpu_usage_seconds_total", `,id="/"`, cores, 1e5, o, ndScraped(o))
	if ndScraped(o) {
		m.sample("container_memory_working_set_bytes", `,id="/"`, bytes, o)
	}
	m.record(ndSeries{signal: "cpu"}, i, cores)
	m.record(ndSeries{signal: "mem"}, i, bytes)
	m.nodePressure(i)
}

// nodePressure writes node_exporter's sample i, which no cAdvisor gap touches.
func (m *ndModel) nodePressure(i int) {
	o := ndOffset(i)
	waiting := map[string]float64{"cpu": pick(o, 0.6, 0.01), "memory": pick(o, 0.2, 0.003), "io": pick(o, 0.8, 0.02)}
	for _, r := range ndResources {
		for _, kind := range ndKinds {
			if r == "cpu" && kind == "stalled" {
				continue
			}
			v := waiting[r]
			if kind == "stalled" {
				v /= 2
			}
			signal := r + "_" + kind
			m.record(ndSeries{signal: signal}, i, v)
			m.count("node_pressure_"+signal+"_seconds_total", "", v, 5e4, o, true)
		}
	}
}

// ndCounters are the counters a cgroup has beside its pressure ones.
var ndCounters = []struct{ signal, metric string }{
	{"cpu", "container_cpu_usage_seconds_total"},
	{"periods", "container_cpu_cfs_periods_total"},
	{"throttled", "container_cpu_cfs_throttled_periods_total"},
}

func ndCgroupLabels(p ndPod, c ndCgroup) string {
	image := ""
	if c.container != "" {
		image = "registry/app"
	}
	return fmt.Sprintf(`,namespace=%q,pod=%q,container=%q,image=%q,id="/k/%s/%s/%s"`,
		p.namespace, p.name, c.container, image, p.name, c.run, c.container)
}

func (m *ndModel) cgroup(p ndPod, c ndCgroup, i int) {
	o, labels := ndOffset(i), ndCgroupLabels(p, c)
	key := func(signal string) ndSeries { return ndSeries{p.name, c.container, signal} }
	for _, x := range ndCounters {
		if v, ok := c.values[x.signal]; ok {
			m.record(key(x.signal), i, v)
			m.count(x.metric, labels, v, 0, o, ndScraped(o))
		}
	}
	if v, ok := c.values["mem"]; ok { // a gauge, not a counter
		m.record(key("mem"), i, v)
		if ndScraped(o) {
			m.sample("container_memory_working_set_bytes", labels, v, o)
		}
	}
	for _, r := range ndResources {
		for _, kind := range ndKinds {
			signal := r + "_" + kind
			m.record(key(signal), i, c.values[signal])
			m.count("container_pressure_"+signal+"_seconds_total", labels, c.values[signal], 0, o, ndScraped(o))
		}
	}
}

// pauseSeries writes pressure no figure may be read from.
func (m *ndModel) pauseSeries(p ndPod, o time.Duration) {
	for _, name := range []string{"", "POD"} {
		labels := fmt.Sprintf(`,namespace=%q,pod=%q,container=%q,image="pause",id="/k/%s/pause%s"`,
			p.namespace, p.name, name, p.name, name)
		for _, r := range ndResources {
			for _, kind := range ndKinds {
				m.count("container_pressure_"+r+"_"+kind+"_seconds_total", labels, 0.9, 0, o, ndScraped(o))
			}
		}
	}
}

// stateMetrics writes the kube-state-metrics series; one sample per step is
// enough for reads over the whole window.
func (m *ndModel) stateMetrics(o time.Duration) {
	m.sample("kube_node_status_capacity", `,resource="cpu",unit="core"`, ndCPUCapacity, o)
	m.sample("kube_node_status_capacity", `,resource="memory",unit="byte"`, ndMemoryCapacity, o)
	for _, p := range m.pods {
		if len(p.uids) == 0 {
			continue
		}
		part := max(0, min(len(p.uids)-1, int(int64(o)*int64(len(p.uids))/int64(ndWindow))))
		m.sample("kube_pod_info", fmt.Sprintf(`,namespace=%q,pod=%q,uid=%q,host_network="false"`,
			p.namespace, p.name, p.uids[part]), 1, o)
	}
}

// containers are the names a pod's pressure series carry inside the window.
func (m *ndModel) containers(pod string) []string {
	var out []string
	for k := range m.rates {
		if k.pod == pod && k.container != "" && k.signal == "cpu_waiting" {
			out = append(out, k.container)
		}
	}
	slices.Sort(out)
	return out
}

// at is the series' mean over the lookback ending at offset: a sample the
// cgroup did not exist for counts as zero.
func (m *ndModel) at(key ndSeries, offset time.Duration) float64 {
	sum := 0.0
	for i := ndIndex(offset-ndStep) + 1; i <= ndIndex(offset); i++ {
		if r := m.rates[key]; r != nil {
			sum += r[i]
		}
	}
	return sum / (ndStep.Seconds() / scrape.Seconds())
}

// ndSteps are the steps of the window, those of no node data included.
func ndSteps() []time.Duration {
	var out []time.Duration
	for o := ndStep; o <= ndWindow; o += ndStep {
		out = append(out, o)
	}
	return out
}

// ndProbed reports a cAdvisor sample within the probe ending at offset.
func ndProbed(offset time.Duration) bool {
	for i := ndIndex(offset-ndProbe) + 1; i <= ndIndex(offset); i++ {
		if ndScraped(ndOffset(i)) {
			return true
		}
	}
	return false
}

// ndCounted are the steps that have node data at both ends of their lookback.
func ndCounted() []time.Duration {
	return slices.DeleteFunc(ndSteps(), func(o time.Duration) bool {
		return !ndProbed(o) || !ndProbed(o-ndStep)
	})
}

// mean is the plain mean over the counted steps.
func (m *ndModel) mean(key ndSeries) float64 {
	counted := ndCounted()
	sum := 0.0
	for _, o := range counted {
		sum += m.at(key, o)
	}
	return sum / float64(len(counted))
}

// weighted is the sum over the counted steps of the series, each weighted by
// the node's waiting for resource, beside the sum of the weights.
func (m *ndModel) weighted(key ndSeries, resource string) (sum, weight float64) {
	for _, o := range ndCounted() {
		p := m.at(ndSeries{signal: resource + "_waiting"}, o)
		sum += p * m.at(key, o)
		weight += p
	}
	return sum, weight
}

func (m *ndModel) under(key ndSeries, resource string) float64 {
	sum, weight := m.weighted(key, resource)
	return sum / weight
}

// throttled is the weighted share of throttled periods of the most throttled of
// the pod's own cgroup and its containers; ok is false for a pod without a limit.
func (m *ndModel) throttled(pod string) (share float64, ok bool) {
	for _, c := range append([]string{""}, m.containers(pod)...) {
		periods, _ := m.weighted(ndSeries{pod, c, "periods"}, "cpu")
		if periods <= 0 {
			continue
		}
		throttled, _ := m.weighted(ndSeries{pod, c, "throttled"}, "cpu")
		share, ok = max(share, throttled/periods), true
	}
	return share, ok
}

// nodeRatio is the mean and the peak of one of node_exporter's ratios over
// every step, node data or not.
func (m *ndModel) nodeRatio(signal string) (mean, peak float64) {
	for _, o := range ndSteps() {
		v := m.at(ndSeries{signal: signal}, o)
		mean += v
		peak = max(peak, v)
	}
	return mean / float64(len(ndSteps())), peak
}
