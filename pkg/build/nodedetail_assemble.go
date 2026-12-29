package build

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// detailResource is where one resource's figures are read from. usage is -1
// for a resource whose usage is not measured.
type detailResource struct {
	name  string
	under int
	usage int
}

var (
	detailCPU    = detailResource{name: promql.ResourceCPU, under: detailCPUUnder, usage: detailPodCPU}
	detailMemory = detailResource{name: promql.ResourceMemory, under: detailMemoryUnder, usage: detailPodMemory}
	detailIO     = detailResource{name: promql.ResourceIO, under: detailIOUnder, usage: -1}
)

// value is the signal's value for k; ok is false when the read returned no row.
func (d *nodeDetailData) value(leg int, signal string, k detailKey) (float64, bool) {
	v, ok := d.signals[leg][signal][k]
	return v, ok
}

// quotient is v / by, nil when either is unknown or by is not positive.
func quotient(v float64, ok bool, by *float64) *float64 {
	if !ok || by == nil || *by <= 0 {
		return nil
	}
	if q := v / *by; finite(q) {
		return new(q)
	}
	return nil
}

// figure is a single-row value, nil when missing or non-finite.
func (d *nodeDetailData) figure(leg int, signal string) *float64 {
	if v, ok := d.value(leg, signal, detailKey{}); ok && finite(v) {
		return new(v)
	}
	return nil
}

// atMostOne caps a ratio that scrape timing pushed above 1.
func atMostOne(v *float64) *float64 {
	if v != nil {
		*v = min(*v, 1)
	}
	return v
}

// status classifies one level's pressure read. The node's read carries no
// counter, so it is never all_zero.
func (d *nodeDetailData) status(leg int) PressureStatus {
	if d.failed[leg] {
		return PressureFailed
	}
	if len(d.signals[leg]) == 0 {
		return PressureAbsent
	}
	if v, ok := d.value(leg, promql.SignalCounterMax, detailKey{}); ok && v == 0 {
		return PressureAllZero
	}
	return PressureAvailable
}

// splitStores reports that the node waited for CPU while the CPU under-pressure
// read, which needs the pressure and the usage in one store, weighed nothing.
// CPU is the probe because its usage read is required.
func (d *nodeDetailData) splitStores() bool {
	waiting := d.figure(detailNodePressure, promql.ResourceSignal(promql.ResourceCPU, promql.SignalWaiting))
	_, weighed := d.value(detailCPUUnder, promql.SignalWeight, detailKey{})
	return !d.failed[detailCPUUnder] && !weighed && waiting != nil && *waiting > 0
}

// detailAssembly carries the data and what every pod's figures divide by.
type detailAssembly struct {
	*nodeDetailData
	split bool
	out   NodeDetail
}

// steps is the divisor of a plain sum, read beside it: each read is answered by
// one store on its own, and two stores may cover different steps.
func (a *detailAssembly) steps(leg int) *float64 { return a.figure(leg, promql.SignalSteps) }

// weight is the divisor of a weighted sum, nil when no pressure was observed
// (0) or the figures are unknown. Every under-pressure figure needs it.
func (a *detailAssembly) weight(leg int, signal string) *float64 {
	w := a.figure(leg, signal)
	if a.split || w == nil || *w <= 0 {
		return nil
	}
	return w
}

func assembleNodeDetail(ctx context.Context, d *nodeDetailData) NodeDetail {
	a := &detailAssembly{nodeDetailData: d, split: d.splitStores()}
	if a.split {
		slog.WarnContext(ctx, "node detail: no store holds both the node's pressure and its cAdvisor series; under-pressure figures omitted",
			"query", string(promql.QNodeDetailCPUUnderPressure))
	}
	a.out.NodePSIStatus = d.status(detailNodePressure)
	a.out.PodPSIStatus = d.status(detailPodPressure)
	a.out.ContainerPSIStatus = d.status(detailContainerPressure)
	a.out.CPU = a.node(detailCPU)
	a.out.Memory = a.node(detailMemory)
	a.out.IO = a.node(detailIO)
	a.out.Pods = a.pods()
	a.attribute(&a.out.CPU, func(p *NodeDetailPod) *NodeDetailPodResource { return &p.CPU })
	a.attribute(&a.out.Memory, func(p *NodeDetailPod) *NodeDetailPodResource { return &p.Memory })
	if a.out.PodPSIStatus == PressureAvailable {
		countOtherWaiting(a.out.Pods, func(p *NodeDetailPod) *NodeDetailPodResource { return &p.CPU })
		countOtherWaiting(a.out.Pods, func(p *NodeDetailPod) *NodeDetailPodResource { return &p.Memory })
		countOtherWaiting(a.out.Pods, func(p *NodeDetailPod) *NodeDetailPodResource { return &p.IO })
	}
	return a.out
}

// node builds the node's figures of one resource, all but the unattributed
// share.
func (a *detailAssembly) node(r detailResource) NodeDetailNodeResource {
	var n NodeDetailNodeResource
	if a.out.NodePSIStatus == PressureAvailable {
		ratio := func(signal string) *float64 {
			return atMostOne(a.figure(detailNodePressure, promql.ResourceSignal(r.name, signal)))
		}
		n.PSI.Waiting, n.PSI.WaitingPeak = ratio(promql.SignalWaiting), ratio(promql.SignalWaitingPeak)
		if r.name != promql.ResourceCPU {
			n.PSI.Stalled = ratio(promql.SignalStalled)
		}
	}
	if r.usage < 0 {
		return n
	}
	usage, ok := a.value(detailNodeUsage, r.name, detailKey{})
	n.Usage = quotient(usage, ok, a.steps(detailNodeUsage))
	under, ok := a.value(r.under, promql.SignalNodeUsage, detailKey{})
	n.UsageUnderPressure = quotient(under, ok, a.weight(r.under, promql.SignalWeight))
	n.Capacity = a.figure(detailCapacity, r.name)
	if n.UsageUnderPressure != nil {
		n.UtilizationUnderPressure = quotient(*n.UsageUnderPressure, true, n.Capacity)
	}
	return n
}

// attribute gives each pod its share of the node's usage under pressure, and
// the node what no pod has a share of. That remainder is unknown when a pod's
// use is known but not its use under pressure.
func (a *detailAssembly) attribute(n *NodeDetailNodeResource, of func(*NodeDetailPod) *NodeDetailPodResource) {
	total := n.UsageUnderPressure
	if total == nil || *total <= 0 {
		return
	}
	shares := make([]float64, 0, len(a.out.Pods))
	known := true
	for i := range a.out.Pods {
		pod := of(&a.out.Pods[i])
		if pod.UsageUnderPressure == nil {
			known = known && pod.Usage == nil
			continue
		}
		if pod.Share = quotient(*pod.UsageUnderPressure, true, total); pod.Share != nil {
			shares = append(shares, *pod.Share)
		}
	}
	if !known {
		return
	}
	slices.Sort(shares)
	sum := 0.0
	for _, s := range shares {
		sum += s
	}
	n.UnattributedShare = new(max(0, 1-sum))
}

func (a *detailAssembly) pods() []NodeDetailPod {
	throttled := a.throttled()
	keys := slices.SortedFunc(maps.Keys(a.nodeDetailData.pods), func(x, y usagePodKey) int {
		return cmp.Or(strings.Compare(x.namespace, y.namespace), strings.Compare(x.pod, y.pod))
	})
	out := make([]NodeDetailPod, 0, len(keys))
	for _, k := range keys {
		key := detailKey{namespace: k.namespace, pod: k.pod}
		pod := NodeDetailPod{
			Namespace:  k.namespace,
			Name:       k.pod,
			UIDs:       []string{},
			CPU:        a.pod(detailCPU, key),
			Memory:     a.pod(detailMemory, key),
			IO:         a.pod(detailIO, key),
			Containers: a.podContainers(k),
		}
		if f, ok := a.facts[k]; ok {
			pod.UIDs = slices.AppendSeq(pod.UIDs, maps.Keys(f.uids))
			slices.Sort(pod.UIDs)
			pod.HostNetwork = f.hostNetwork
		}
		if v, ok := throttled[k]; ok && finite(v) {
			pod.CPU.ThrottledUnderPressure = atMostOne(new(v))
		}
		out = append(out, pod)
	}
	return out
}

// throttled is each pod's highest share of stopped periods among its cgroups
// with a limit, empty when the node's waiting weighs nothing. A cgroup without
// periods while the node waited has no share.
func (a *detailAssembly) throttled() map[usagePodKey]float64 {
	out := map[usagePodKey]float64{}
	if a.weight(detailCPUUnder, promql.SignalWeight) == nil {
		return out
	}
	periods := a.signals[detailCPUUnder][promql.SignalPeriods]
	for k, stopped := range a.signals[detailCPUUnder][promql.SignalThrottled] {
		all, ok := periods[k]
		share := stopped / all
		if !ok || math.IsNaN(share) {
			continue
		}
		pod := usagePodKey{k.namespace, k.pod}
		if highest, seen := out[pod]; !seen || share > highest {
			out[pod] = share
		}
	}
	return out
}

// weighted is k's figure under pressure. A pod a series names but the weighted
// read has no row for used, or waited, nothing while the node waited. Without
// any row of the signal the store that weighed the figures may simply not hold
// it, so the figure is unknown.
func (a *detailAssembly) weighted(leg int, signal string, k detailKey, weight *float64) *float64 {
	rows := a.signals[leg][signal]
	return quotient(rows[k], len(rows) > 0, weight)
}

// pod builds one pod's figures of one resource.
func (a *detailAssembly) pod(r detailResource, k detailKey) NodeDetailPodResource {
	var out NodeDetailPodResource
	weight := a.weight(r.under, promql.SignalWeight)
	if r.usage >= 0 {
		if usage, ok := a.value(r.usage, "", k); ok {
			out.Usage = quotient(usage, true, a.steps(r.usage))
			out.UsageUnderPressure = a.weighted(r.under, promql.SignalUsage, k, weight)
		}
	}
	if a.out.PodPSIStatus == PressureAvailable {
		out.PSI = a.psi(k, psiSource{
			sums: detailPodPressure, under: r.under, weight: weight,
			sumPrefix: promql.ResourceSignal(r.name, ""),
		})
	}
	return out
}

// psiSource says where the four ratios of a pod or container are read from.
type psiSource struct {
	sums, under int
	weight      *float64
	// sumPrefix and underPrefix come before the signal name in each read.
	sumPrefix, underPrefix string
}

func (a *detailAssembly) psi(k detailKey, src psiSource) NodeDetailPSI {
	ratios := func(signal string) (plain, under *float64) {
		sum, ok := a.value(src.sums, src.sumPrefix+signal, k)
		if !ok {
			return nil, nil
		}
		return atMostOne(quotient(sum, true, a.steps(src.sums))), atMostOne(a.weighted(src.under, src.underPrefix+signal, k, src.weight))
	}
	var out NodeDetailPSI
	out.Waiting, out.WaitingUnderPressure = ratios(promql.SignalWaiting)
	out.Stalled, out.StalledUnderPressure = ratios(promql.SignalStalled)
	return out
}

func (a *detailAssembly) podContainers(pod usagePodKey) []NodeDetailContainer {
	if a.out.ContainerPSIStatus != PressureAvailable {
		return []NodeDetailContainer{}
	}
	names := slices.Sorted(maps.Keys(a.containers[pod]))
	out := make([]NodeDetailContainer, 0, len(names))
	for _, name := range names {
		k := detailKey{pod.namespace, pod.pod, name}
		psi := func(resource string) NodeDetailPSI {
			prefix := promql.ResourceSignal(resource, "")
			return a.psi(k, psiSource{
				sums: detailContainerPressure, under: detailContainerUnder,
				weight:    a.weight(detailContainerUnder, prefix+promql.SignalWeight),
				sumPrefix: prefix, underPrefix: prefix,
			})
		}
		out = append(out, NodeDetailContainer{
			Name:   name,
			CPU:    psi(promql.ResourceCPU),
			Memory: psi(promql.ResourceMemory),
			IO:     psi(promql.ResourceIO),
		})
	}
	return out
}

// countOtherWaiting sets how many OTHER pods waited for one resource while the
// node did. No count when no pod's waiting under pressure is known.
func countOtherWaiting(pods []NodeDetailPod, of func(*NodeDetailPod) *NodeDetailPodResource) {
	waited := func(r *NodeDetailPodResource) bool {
		w := r.PSI.WaitingUnderPressure
		return w != nil && *w >= NodeDetailWaitingThreshold
	}
	known, total := false, 0
	for i := range pods {
		r := of(&pods[i])
		known = known || r.PSI.WaitingUnderPressure != nil
		if waited(r) {
			total++
		}
	}
	if !known {
		return
	}
	for i := range pods {
		r := of(&pods[i])
		others := total
		if waited(r) {
			others--
		}
		r.OtherWaitingPods = new(others)
	}
}
