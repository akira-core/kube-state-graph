package promql

import (
	"fmt"
	"strings"
)

// podCgroupSelector picks the pod's own cgroup. Pressure is a fraction of
// time, so a pod's figure cannot be folded from its containers'. The pause
// container also has container="" but carries an image.
const podCgroupSelector = `container="",image="",` + podSandboxSelector

// cpuLimitSelector picks every cgroup of a pod that can carry a CPU limit: its
// containers, and the pod's own, which a limit set on the pod as a whole
// throttles while no container is ever stopped. cAdvisor reports periods only
// for a cgroup with a limit, so the pause container has none.
const cpuLimitSelector = `container!="POD",` + podSandboxSelector

// nodePressureRenders is the pressure half of the range path's closed set.
// Each entry takes the matchers that follow a selector's fixed part and the
// rate window literal.
var nodePressureRenders = map[Query]func(scoped, window string) string{
	QNodeUsageCPUPressure: func(scoped, window string) string {
		// The kernel defines no whole-machine stalled ratio for CPU. The raw
		// counter lets a reader tell a kernel that does not collect pressure,
		// whose counters all read zero, from a pod that never waited.
		counter := fmt.Sprintf(`max(max_over_time(%s[%s]))`,
			matchedSelector(podPressureMetric(ResourceCPU, SignalWaiting), podCgroupSelector, scoped), window)
		return anyOf(
			podPressureRate(ResourceCPU, SignalWaiting, scoped, window),
			podPressureRate(ResourceCPU, SignalStalled, scoped, window),
			nodePressureRate(ResourceCPU, SignalWaiting, SignalNodeWaiting, scoped, window),
			withSignal(counter, SignalCounterMax),
		)
	},
	QNodeUsageMemoryPressure: func(scoped, window string) string {
		return pressureRates(ResourceMemory, scoped, window)
	},
	QNodeUsageIOPressure: func(scoped, window string) string {
		return pressureRates(ResourceIO, scoped, window)
	},
	QNodeUsageCPUThrottling: func(scoped, window string) string {
		// Summed per container on both sides, so two runs of one container
		// inside the window weigh into one ratio. The pod takes the most
		// throttled of its containers and its own cgroup, because each has its
		// own limit.
		periods := func(metric string) string {
			return fmt.Sprintf(`sum by (namespace,pod,container) (rate(%s[%s]))`,
				matchedSelector(metric, cpuLimitSelector, scoped), window)
		}
		return fmt.Sprintf(`max by (namespace,pod) (%s / %s)`,
			periods(metricThrottledPeriods), periods(metricPeriods))
	},
}

// pressureRates renders the pod and node, waiting and stalled ratios of one
// resource for which the kernel defines all four.
func pressureRates(resource, scoped, window string) string {
	return anyOf(
		podPressureRate(resource, SignalWaiting, scoped, window),
		podPressureRate(resource, SignalStalled, scoped, window),
		nodePressureRate(resource, SignalWaiting, SignalNodeWaiting, scoped, window),
		nodePressureRate(resource, SignalStalled, SignalNodeStalled, scoped, window),
	)
}

// podPressureRate takes max, not sum: with rate, the two series of a pod
// recreated inside one window would add up to twice its ratio.
func podPressureRate(resource, kind, scoped, window string) string {
	return withSignal(fmt.Sprintf(`max by (namespace,pod) (rate(%s[%s]))`,
		matchedSelector(podPressureMetric(resource, kind), podCgroupSelector, scoped), window), kind)
}

func nodePressureRate(resource, kind, signal, scoped, window string) string {
	return withSignal(fmt.Sprintf(`max by (node) (rate(%s[%s]))`,
		matchedSelector(nodePressureMetric(resource, kind), "", scoped), window), signal)
}

// podPressureMetric and nodePressureMetric name the cAdvisor and node_exporter
// counters of one resource and kind (waiting or stalled).
func podPressureMetric(resource, kind string) string {
	return "container_pressure_" + resource + "_" + kind + "_seconds_total"
}

func nodePressureMetric(resource, kind string) string {
	return "node_pressure_" + resource + "_" + kind + "_seconds_total"
}

// withSignal names the series of expr, so that one query can carry several
// figures.
func withSignal(expr, signal string) string {
	return fmt.Sprintf(`label_replace(%s, "%s", "%s", "", "")`, expr, SignalLabel, signal)
}

// anyOf joins expressions whose signal labels differ, so `or` keeps them all.
func anyOf(exprs ...string) string { return strings.Join(exprs, " or ") }
