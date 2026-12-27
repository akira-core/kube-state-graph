package build

import (
	"slices"

	"github.com/prometheus/common/model"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// podSignals keys the pod series of the pressure matrices by signal, then pod.
type podSignals map[string]map[usagePodKey][]UsagePoint

// bySignal splits a merged pressure matrix into one matrix per signal.
func bySignal(m model.Matrix) map[string]model.Matrix {
	out := map[string]model.Matrix{}
	for _, s := range m {
		if s != nil {
			signal := string(s.Metric[promql.SignalLabel])
			out[signal] = append(out[signal], s)
		}
	}
	return out
}

// assemblePressure fills the result's pressure fields. It runs after the pod
// list is complete and only looks pods up, so a pressure series adds no pod.
// Without the opt-in the result is left as it is.
func assemblePressure(out *NodePodUsage, reads *nodePressureReads) {
	if !reads.requested {
		return
	}
	var (
		legs  [pressureIO + 1]map[string]model.Matrix
		pods  [pressureIO + 1]podSignals
		found bool
	)
	for i := range legs {
		legs[i] = bySignal(reads.mats[i])
		pods[i] = podSignals{}
		for _, signal := range []string{promql.SignalWaiting, promql.SignalStalled} {
			pods[i][signal] = seriesByPod(legs[i][signal])
			found = found || len(pods[i][signal]) > 0
		}
	}
	out.NodePressure = assembleNodePressure(reads, legs)
	out.PodPressureStatus = podPressureStatus(reads, found, legs[pressureCPU][promql.SignalCounterMax])

	throttled := seriesByPod(reads.mats[pressureThrottling])
	for i := range out.Pods {
		k := usagePodKey{out.Pods[i].Namespace, out.Pods[i].Pod}
		series := func(leg int, signal string) []UsagePoint { return pointsOrEmpty(pods[leg][signal][k]) }
		out.Pods[i].Pressure = PodPressure{
			CPUWaiting:        series(pressureCPU, promql.SignalWaiting),
			CPUStalled:        series(pressureCPU, promql.SignalStalled),
			MemoryWaiting:     series(pressureMemory, promql.SignalWaiting),
			MemoryStalled:     series(pressureMemory, promql.SignalStalled),
			IOWaiting:         series(pressureIO, promql.SignalWaiting),
			IOStalled:         series(pressureIO, promql.SignalStalled),
			CPUThrottledRatio: pointsOrEmpty(throttled[k]),
		}
	}
}

// assembleNodePressure builds the node's series. Each signal holds at most one
// series: a single node matcher and aggregation by node.
func assembleNodePressure(reads *nodePressureReads, legs [pressureIO + 1]map[string]model.Matrix) NodePressure {
	matched := false
	series := func(leg int, signal string) []UsagePoint {
		m := legs[leg][signal]
		matched = matched || len(m) > 0
		return firstSeries(m)
	}
	out := NodePressure{
		CPUWaiting:    series(pressureCPU, promql.SignalNodeWaiting),
		MemoryWaiting: series(pressureMemory, promql.SignalNodeWaiting),
		MemoryStalled: series(pressureMemory, promql.SignalNodeStalled),
		IOWaiting:     series(pressureIO, promql.SignalNodeWaiting),
		IOStalled:     series(pressureIO, promql.SignalNodeStalled),
		Status:        PressureAbsent,
	}
	switch {
	case reads.failed(pressureCPU, pressureMemory, pressureIO):
		out.Status = PressureFailed
	case matched:
		out.Status = PressureAvailable
	}
	return out
}

// podPressureStatus folds the pods' status. Throttling is not pressure data,
// so its series do not make the status available, but its failed read marks it
// failed. counter is the highest raw CPU waiting counter among the pods.
func podPressureStatus(reads *nodePressureReads, found bool, counter model.Matrix) PressureStatus {
	switch {
	case reads.failed(pressureCPU, pressureMemory, pressureIO, pressureThrottling):
		return PressureFailed
	case allZero(firstSeries(counter)):
		return PressureAllZero
	case found:
		return PressureAvailable
	}
	return PressureAbsent
}

// allZero reports whether there is at least one point and every point is 0.
func allZero(points []UsagePoint) bool {
	return len(points) > 0 && !slices.ContainsFunc(points, func(p UsagePoint) bool { return p.Value != 0 })
}
