package promql

import "fmt"

// allResources is the order a query lists the resources in.
var allResources = [...]string{ResourceCPU, ResourceMemory, ResourceIO}

// nodeDetailExpr holds what every expression of one node detail query shares.
type nodeDetailExpr struct {
	scoped   string // request and node matchers
	window   string
	reach    string // the window and one lookback before it
	step     string
	lookback string
	seconds  int64 // the lookback, as a divisor
	steps    CountedSteps
}

// nodeDetailRenders is the closed set QueryNodeDetail accepts.
//
// The kubelet queries are subqueries: the store sums each step's value (and,
// under pressure, the value weighted by the node's waiting) and the reader
// divides by `steps` or `weight`. Every figure of a query is a signal of one
// subquery, so what decides which steps count is evaluated once per query.
var nodeDetailRenders = map[Query]func(nodeDetailExpr) string{
	QNodeDetailMissingSteps: nodeDetailExpr.missingSteps,
	QNodeDetailPodCPU: func(e nodeDetailExpr) string {
		return e.sumsHeld([]string{e.selector(string(QContainerCPUUsage), podContainerSelector)}, e.podCPU())
	},
	QNodeDetailPodMemory: func(e nodeDetailExpr) string {
		return e.sumsHeld([]string{e.selector(string(QContainerMemoryWorkingSet), podContainerSelector)}, e.podMemory())
	},
	QNodeDetailNodeUsage: func(e nodeDetailExpr) string {
		return e.sums(
			withSignal(e.nodeCPU(), ResourceCPU),
			withSignal(e.nodeMemory(), ResourceMemory),
		)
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

func (e nodeDetailExpr) nodeRatio(resource, kind string) string {
	return fmt.Sprintf(`max(rate(%s[%s]))`, e.selector(nodePressureMetric(resource, kind), ""), e.lookback)
}

// over applies a range function to expr evaluated at every step of the window.
func (e nodeDetailExpr) over(function, expr string) string {
	return fmt.Sprintf(`%s((%s)[%s:%s])`, function, expr, e.window, e.step)
}

func (e nodeDetailExpr) countedSum(expr string) string {
	return e.over("sum_over_time", e.counted(expr))
}

// sums is the plain sums of the figures beside the number of steps they were
// taken over, their divisor. Both come from one store: another one may cover
// more or fewer steps.
func (e nodeDetailExpr) sums(figures ...string) string {
	return e.countedSum(anyOf(append(figures, withSignal("vector(1)", SignalSteps))...))
}

// sumsHeld is sums without the number of steps when no summed series has a
// sample inside the window. A step counts on samples of the lookback before it,
// so the first steps of a window that begins as scraping stops have sums; a mean
// over them would rest on data from before the window. Without the divisor the
// figures are unknown.
func (e nodeDetailExpr) sumsHeld(summed []string, figures ...string) string {
	held := make([]string, 0, len(summed))
	for _, series := range summed {
		held = append(held, fmt.Sprintf(`count(last_over_time(%s[%s]))`, series, e.window))
	}
	return fmt.Sprintf(`%s unless on(%s) (%s unless on() (%s))`, e.sums(figures...),
		SignalLabel, withSignal("vector(1)", SignalSteps), anyOf(held...))
}

// weighted is the figures, and the constant 1 as the signal weight, each
// multiplied by the node's waiting for resource. The waiting is on the left,
// which VictoriaMetrics evaluates first, so that a node without it costs
// nothing.
func (e nodeDetailExpr) weighted(resource, weight string, figures ...string) string {
	return fmt.Sprintf(`%s * on() group_right() (%s)`, e.nodeRatio(resource, SignalWaiting),
		anyOf(append(figures, withSignal("vector(1)", weight))...))
}

func (e nodeDetailExpr) underPressure(resource string, figures ...string) string {
	return e.countedSum(e.weighted(resource, SignalWeight, figures...))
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

// nodePressure counts every step: node_exporter's data does not depend on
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

// pressureSums is the six pressure sums of pods or containers, beside the
// highest raw CPU waiting counter of the same population, which is read over the
// whole window: a counter that rose only at steps left out still shows that the
// kernel collects pressure.
func (e nodeDetailExpr) pressureSums(figure func(resource, kind string) string, fixed string) string {
	kinds := [...]string{SignalWaiting, SignalStalled}
	figures := make([]string, 0, len(allResources)*len(kinds))
	summed := make([]string, 0, len(allResources))
	for _, r := range allResources {
		summed = append(summed, e.selector(podPressureMetric(r, SignalWaiting), fixed))
		for _, k := range kinds {
			figures = append(figures, withSignal(figure(r, k), ResourceSignal(r, k)))
		}
	}
	counter := fmt.Sprintf(`max(last_over_time(%s[%s]))`,
		e.selector(podPressureMetric(ResourceCPU, SignalWaiting), fixed), e.window)
	return anyOf(e.sumsHeld(summed, figures...), withSignal(counter, SignalCounterMax))
}

// containerUnderPressure weighs each resource by its own waiting.
func (e nodeDetailExpr) containerUnderPressure() string {
	parts := make([]string, 0, len(allResources))
	for _, r := range allResources {
		parts = append(parts, e.weighted(r, ResourceSignal(r, SignalWeight),
			withSignal(e.containerPressure(r, SignalWaiting), ResourceSignal(r, SignalWaiting)),
			withSignal(e.containerPressure(r, SignalStalled), ResourceSignal(r, SignalStalled)),
		))
	}
	return e.countedSum(anyOf(parts...))
}

// cpuUnderPressure also carries both sides of throttling for each cgroup with a
// limit. The reader divides them, because each cgroup has its own quotient.
func (e nodeDetailExpr) cpuUnderPressure() string {
	return e.underPressure(ResourceCPU,
		withSignal(e.podCPU(), SignalUsage),
		withSignal(e.podPressure(ResourceCPU, SignalWaiting), SignalWaiting),
		withSignal(e.podPressure(ResourceCPU, SignalStalled), SignalStalled),
		withSignal(e.nodeCPU(), SignalNodeUsage),
		withSignal(e.limitPeriods(metricThrottledPeriods), SignalThrottled),
		withSignal(e.limitPeriods(metricPeriods), SignalPeriods),
	)
}
