package promql

import "fmt"

// allResources is the order a query lists the resources in.
var allResources = [...]string{ResourceCPU, ResourceMemory, ResourceIO}

// nodeDetailExpr holds what every expression of one node detail query shares.
type nodeDetailExpr struct {
	scoped   string // request and node matchers
	window   string
	step     string
	lookback string
	seconds  int64 // the lookback, as a divisor
}

// nodeDetailRenders is the closed set QueryNodeDetail accepts.
//
// The kubelet queries are subqueries: the store sums each step's value (and,
// under pressure, the value weighted by the node's waiting) and the reader
// divides by `steps` or `weight`. Figures are merged by signal inside the
// subquery, so the gate and the weight appear once per resource.
var nodeDetailRenders = map[Query]func(nodeDetailExpr) string{
	QNodeDetailPodCPU: func(e nodeDetailExpr) string {
		return anyOf(e.observedSum(e.podCPU()), e.ownSteps(e.selector(string(QContainerCPUUsage), podContainerSelector)))
	},
	QNodeDetailPodMemory: func(e nodeDetailExpr) string {
		return anyOf(e.observedSum(e.podMemory()), e.ownSteps(e.selector(string(QContainerMemoryWorkingSet), podContainerSelector)))
	},
	QNodeDetailNodeUsage: func(e nodeDetailExpr) string {
		return e.observedSum(anyOf(
			withSignal(e.nodeCPU(), ResourceCPU),
			withSignal(e.nodeMemory(), ResourceMemory),
			withSignal("vector(1)", SignalSteps),
		))
	},
	QNodeDetailNodePressure:           nodeDetailExpr.nodePressure,
	QNodeDetailPodPressure:            func(e nodeDetailExpr) string { return e.pressureSums(e.podPressure, podCgroupSelector) },
	QNodeDetailContainerPressure:      func(e nodeDetailExpr) string { return e.pressureSums(e.containerPressure, podContainerSelector) },
	QNodeDetailContainerUnderPressure: nodeDetailExpr.containerUnderPressure,
	QNodeDetailCPUUnderPressure:       nodeDetailExpr.cpuUnderPressure,
	QNodeDetailMemoryUnderPressure: func(e nodeDetailExpr) string {
		return e.underPressure(ResourceMemory,
			withSignal(e.podMemory(), SignalUsage),
			withSignal(e.podPressure(ResourceMemory, SignalWaiting), SignalWaiting),
			withSignal(e.podPressure(ResourceMemory, SignalStalled), SignalStalled),
			withSignal(e.nodeMemory(), SignalNodeUsage),
		)
	},
	QNodeDetailIOUnderPressure: func(e nodeDetailExpr) string {
		return e.underPressure(ResourceIO,
			withSignal(e.podPressure(ResourceIO, SignalWaiting), SignalWaiting),
			withSignal(e.podPressure(ResourceIO, SignalStalled), SignalStalled),
		)
	},
	QNodeDetailCapacity: func(e nodeDetailExpr) string {
		return fmt.Sprintf(`max by (resource) (last_over_time(%s[%s]))`,
			e.selector(metricNodeCapacity, capacitySelector), e.window)
	},
}

func (e nodeDetailExpr) selector(metric, fixed string) string {
	return matchedSelector(metric, fixed, e.scoped)
}

// increase is a counter's growth per second of the lookback. It is not rate,
// which divides by the time between a series' own samples and so counts a
// container that ran for part of a lookback as running for all of it.
func (e nodeDetailExpr) increase(metric, fixed string) string {
	return fmt.Sprintf(`increase(%s[%s]) / %d`, e.selector(metric, fixed), e.lookback, e.seconds)
}

// seen is non-empty at a step only when some cAdvisor CPU series of the node
// had a sample at both ends of the lookback: the first step after a scrape gap
// has no earlier sample to measure from.
func (e nodeDetailExpr) seen() string {
	cpu := e.selector(string(QContainerCPUUsage), "") + "[" + observedProbe + "]"
	return fmt.Sprintf(`(count(last_over_time(%s)) and on() count(last_over_time(%s offset %s)))`, cpu, cpu, e.lookback)
}

func (e nodeDetailExpr) nodeRatio(resource, kind string) string {
	return fmt.Sprintf(`max(rate(%s[%s]))`, e.selector(nodePressureMetric(resource, kind), ""), e.lookback)
}

// weight is the node's waiting ratio at the observed steps.
func (e nodeDetailExpr) weight(resource string) string {
	return fmt.Sprintf(`(%s and on() %s)`, e.nodeRatio(resource, SignalWaiting), e.seen())
}

// over applies a range function to expr evaluated at every step of the window.
func (e nodeDetailExpr) over(function, expr string) string {
	return fmt.Sprintf(`%s((%s)[%s:%s])`, function, expr, e.window, e.step)
}

func (e nodeDetailExpr) observedSum(expr string) string {
	return e.over("sum_over_time", fmt.Sprintf(`(%s) and on() %s`, expr, e.seen()))
}

// observedSteps is the number of observed steps, and no row when there is none.
func (e nodeDetailExpr) observedSteps() string { return e.observedSum("vector(1)") }

// ownSteps is the divisor of a query's plain sums, which must come from the
// store that summed them: another one may cover more or fewer steps. A store
// that has steps but none of the summed series returns no row, so it does not
// answer in place of one that has them.
func (e nodeDetailExpr) ownSteps(summed ...string) string {
	held := make([]string, 0, len(summed))
	for _, series := range summed {
		held = append(held, fmt.Sprintf(`count(last_over_time(%s[%s]))`, series, e.window))
	}
	return fmt.Sprintf(`%s and on() (%s)`, withSignal(e.observedSteps(), SignalSteps), anyOf(held...))
}

func (e nodeDetailExpr) weightedSum(expr, resource string) string {
	return e.over("sum_over_time", fmt.Sprintf(`(%s) * on() group_left() %s`, expr, e.weight(resource)))
}

// underPressure sums the figures, and the constant 1 as their `weight`, each
// weighted by the node's waiting for resource.
func (e nodeDetailExpr) underPressure(resource string, figures ...string) string {
	figures = append(figures, withSignal("vector(1)", SignalWeight))
	return e.weightedSum(anyOf(figures...), resource)
}

func (e nodeDetailExpr) podCPU() string {
	return fmt.Sprintf(`sum by (namespace,pod) (%s)`,
		e.increase(string(QContainerCPUUsage), podContainerSelector))
}

func (e nodeDetailExpr) nodeCPU() string {
	return fmt.Sprintf(`sum(%s)`, e.increase(string(QContainerCPUUsage), nodeRootSelector))
}

// podMemory is the pod's mean working set over the lookback: its samples'
// sum divided by the most samples any series of the node has, so that time
// without a sample counts as zero.
func (e nodeDetailExpr) podMemory() string {
	wss := string(QContainerMemoryWorkingSet)
	return fmt.Sprintf(`sum by (namespace,pod) (sum_over_time(%s[%s])) / on() group_left() max(count_over_time(%s[%s]))`,
		e.selector(wss, podContainerSelector), e.lookback, e.selector(wss, ""), e.lookback)
}

func (e nodeDetailExpr) nodeMemory() string {
	return fmt.Sprintf(`max(avg_over_time(%s[%s]))`,
		e.selector(string(QContainerMemoryWorkingSet), nodeRootSelector), e.lookback)
}

// podPressure and containerPressure sum over successive series, which are the
// successive runs of a restarted container or recreated pod and so never wait
// at the same time.
func (e nodeDetailExpr) podPressure(resource, kind string) string {
	return fmt.Sprintf(`sum by (namespace,pod) (%s)`,
		e.increase(podPressureMetric(resource, kind), podCgroupSelector))
}

func (e nodeDetailExpr) containerPressure(resource, kind string) string {
	return fmt.Sprintf(`sum by (namespace,pod,container) (%s)`,
		e.increase(podPressureMetric(resource, kind), podContainerSelector))
}

// limitPeriods keeps the pod's own cgroup as a row with an empty container.
func (e nodeDetailExpr) limitPeriods(metric string) string {
	return fmt.Sprintf(`sum by (namespace,pod,container) (%s)`, e.increase(metric, cpuLimitSelector))
}

// nodePressure has no observed gate: node_exporter's data does not depend on
// cAdvisor.
func (e nodeDetailExpr) nodePressure() string {
	means := make([]string, 0, len(allResources)+2)
	peaks := make([]string, 0, len(allResources))
	for _, r := range allResources {
		means = append(means, withSignal(e.nodeRatio(r, SignalWaiting), ResourceSignal(r, SignalWaiting)))
		peaks = append(peaks, withSignal(e.nodeRatio(r, SignalWaiting), ResourceSignal(r, SignalWaitingPeak)))
	}
	for _, r := range []string{ResourceMemory, ResourceIO} {
		means = append(means, withSignal(e.nodeRatio(r, SignalStalled), ResourceSignal(r, SignalStalled)))
	}
	return anyOf(e.over("avg_over_time", anyOf(means...)), e.over("max_over_time", anyOf(peaks...)))
}

// pressureSums is the six observed pressure sums of pods or containers, beside
// the highest raw CPU waiting counter of the same population. The counter is
// left out when no step was observed, as the sums are.
func (e nodeDetailExpr) pressureSums(figure func(resource, kind string) string, fixed string) string {
	kinds := [...]string{SignalWaiting, SignalStalled}
	sums := make([]string, 0, len(allResources)*len(kinds))
	summed := make([]string, 0, len(allResources))
	for _, r := range allResources {
		summed = append(summed, e.selector(podPressureMetric(r, SignalWaiting), fixed))
		for _, k := range kinds {
			sums = append(sums, withSignal(figure(r, k), ResourceSignal(r, k)))
		}
	}
	counter := fmt.Sprintf(`max(last_over_time(%s[%s]))`,
		e.selector(podPressureMetric(ResourceCPU, SignalWaiting), fixed), e.window)
	return anyOf(
		e.observedSum(anyOf(sums...)),
		fmt.Sprintf(`%s and on() %s`, withSignal(counter, SignalCounterMax), e.observedSteps()),
		e.ownSteps(summed...),
	)
}

// containerUnderPressure weighs each resource by its own waiting, then
// prefixes the signals with the resource.
func (e nodeDetailExpr) containerUnderPressure() string {
	parts := make([]string, 0, len(allResources))
	for _, r := range allResources {
		sums := e.underPressure(r,
			withSignal(e.containerPressure(r, SignalWaiting), SignalWaiting),
			withSignal(e.containerPressure(r, SignalStalled), SignalStalled),
		)
		parts = append(parts, fmt.Sprintf(`label_replace(%s, "%s", "%s", "%s", "(.+)")`,
			sums, SignalLabel, ResourceSignal(r, "$1"), SignalLabel))
	}
	return anyOf(parts...)
}

// cpuUnderPressure also carries throttling: the quotient of two weighted sums
// for each cgroup with a limit, of which the pod keeps the highest.
func (e nodeDetailExpr) cpuUnderPressure() string {
	sums := e.underPressure(ResourceCPU,
		withSignal(e.podCPU(), SignalUsage),
		withSignal(e.podPressure(ResourceCPU, SignalWaiting), SignalWaiting),
		withSignal(e.podPressure(ResourceCPU, SignalStalled), SignalStalled),
		withSignal(e.nodeCPU(), SignalNodeUsage),
	)
	throttled := fmt.Sprintf(`max by (namespace,pod) (%s / %s)`,
		e.weightedSum(e.limitPeriods(metricThrottledPeriods), ResourceCPU),
		e.weightedSum(e.limitPeriods(metricPeriods), ResourceCPU))
	return anyOf(sums, withSignal(throttled, SignalThrottled))
}
