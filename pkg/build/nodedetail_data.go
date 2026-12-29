package build

import (
	"fmt"

	"github.com/prometheus/common/model"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// detailKey identifies what one sample is about. All fields are empty for a
// single-row signal, and container is empty for a pod's.
type detailKey struct{ namespace, pod, container string }

// detailSignals is one read's vector as signal → key → value. Non-finite
// values are kept, so that a figure the store could not compute is told apart
// from a pod the store returned no row for; they are dropped where a figure is
// made.
type detailSignals map[string]map[detailKey]float64

// nodeDetailData is the reads, indexed.
type nodeDetailData struct {
	signals [nodeDetailLegCount]detailSignals
	failed  [nodeDetailLegCount]bool
	// facts holds what discovery knows, pods the union of the discovered pods
	// and the ones a required usage read names.
	facts map[usagePodKey]*podFacts
	pods  map[usagePodKey]struct{}
	// containers are the listed pods' containers a pressure series names.
	containers map[usagePodKey]map[string]struct{}
}

func indexNodeDetail(reads *nodeDetailReads) *nodeDetailData {
	d := &nodeDetailData{facts: listedPods(reads.rows), pods: map[usagePodKey]struct{}{}}
	for i := range nodeDetailLegs {
		d.failed[i] = reads.errs[i] != nil
		label := model.LabelName(promql.SignalLabel)
		if i == detailCapacity {
			label = "resource"
		}
		d.signals[i] = indexSignals(reads.vecs[i], label)
	}
	for k := range d.facts {
		d.pods[k] = struct{}{}
	}
	for _, leg := range []int{detailPodCPU, detailPodMemory} {
		for k := range d.signals[leg][""] {
			if k.namespace != "" && k.pod != "" {
				d.pods[usagePodKey{k.namespace, k.pod}] = struct{}{}
			}
		}
	}
	d.containers = d.listedContainers()
	return d
}

// indexSignals reads a vector without modifying it: it may be shared with the
// query cache. Two samples of one key cannot come out of one aggregated query;
// the larger is kept so the result never depends on their order.
func indexSignals(vec model.Vector, label model.LabelName) detailSignals {
	out := detailSignals{}
	for _, s := range vec {
		if s == nil {
			continue
		}
		signal := string(s.Metric[label])
		k := detailKey{string(s.Metric["namespace"]), string(s.Metric["pod"]), string(s.Metric["container"])}
		m := out[signal]
		if m == nil {
			m = map[detailKey]float64{}
			out[signal] = m
		}
		v := float64(s.Value)
		if old, dup := m[k]; dup {
			v = max(old, v)
		}
		m[k] = v
	}
	return out
}

func (d *nodeDetailData) listedContainers() map[usagePodKey]map[string]struct{} {
	out := map[usagePodKey]map[string]struct{}{}
	for _, m := range d.signals[detailContainerPressure] {
		for k := range m {
			pod := usagePodKey{k.namespace, k.pod}
			if _, listed := d.pods[pod]; !listed || k.container == "" {
				continue
			}
			if out[pod] == nil {
				out[pod] = map[string]struct{}{}
			}
			out[pod][k.container] = struct{}{}
		}
	}
	return out
}

// checkNodeDetailBound counts the pods and the containers of every signal of
// every read, then the two merged lists. A row that names a container is no pod,
// and a single-row signal is neither. The containers of the CPU read are those
// with a limit; the summary shows their pods alone, so they do not count.
func checkNodeDetailBound(overLimit bool, d *nodeDetailData) error {
	if overLimit {
		return tooManySeries(fmt.Sprintf("kube-state-metrics matched more than %d pod label sets", promql.DefaultLabelQueryLimit))
	}
	for i, signals := range d.signals {
		for _, m := range signals {
			pods, containers := 0, 0
			for k := range m {
				switch {
				case k.container != "":
					containers++
				case k.pod != "":
					pods++
				}
			}
			if pods > MaxNodeDetailPods {
				return tooManySeries(fmt.Sprintf("more than %d pods", MaxNodeDetailPods))
			}
			if i != detailCPUUnder && containers > MaxNodeDetailContainers {
				return tooManySeries(fmt.Sprintf("more than %d containers", MaxNodeDetailContainers))
			}
		}
	}
	if len(d.pods) > MaxNodeDetailPods {
		return tooManySeries(fmt.Sprintf("more than %d pods", MaxNodeDetailPods))
	}
	containers := 0
	for _, names := range d.containers {
		containers += len(names)
	}
	if containers > MaxNodeDetailContainers {
		return tooManySeries(fmt.Sprintf("more than %d containers", MaxNodeDetailContainers))
	}
	return nil
}

func tooManySeries(what string) error {
	msg := fmt.Sprintf("%s over the window, and a node detail lists at most %d pods and %d containers; shorten the window",
		what, MaxNodeDetailPods, MaxNodeDetailContainers)
	return NewError(ReasonTooManySeries, msg, fmt.Errorf("%w: %s", ErrTooManySeries, what))
}

// checkNodeDetailOutcome applies the two empty-data errors, in order.
func checkNodeDetailOutcome(req NodeDetailRequest, d *nodeDetailData) error {
	usage := len(d.signals[detailPodCPU][""]) > 0 || len(d.signals[detailPodMemory][""]) > 0
	node := d.signals[detailNodeUsage]
	nodeUsage := len(node[promql.ResourceCPU]) > 0 || len(node[promql.ResourceMemory]) > 0
	switch {
	case len(d.facts) == 0 && !usage && !nodeUsage:
		msg := fmt.Sprintf("no series names the node over the window (cluster %q, az %q, env %q, node %q)",
			req.Cluster, req.AZ, req.Env, req.Node)
		return NewError(ReasonNodeNotObserved, msg, fmt.Errorf("%w: %s", ErrNodeNotObserved, msg))
	case len(d.facts) > 0 && !usage:
		msg := fmt.Sprintf("%d pods are listed on node %q but no cAdvisor CPU or memory series matched them",
			len(d.facts), req.Node)
		return NewError(ReasonNoUsageSeries, msg, fmt.Errorf("%w: %s", ErrNoUsageSeries, msg))
	}
	return nil
}
