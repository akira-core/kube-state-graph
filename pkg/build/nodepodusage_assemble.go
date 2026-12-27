package build

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/prometheus/common/model"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// usagePodKey identifies a pod name on the node; incarnations share it.
type usagePodKey struct{ namespace, pod string }

// podFacts is what discovery knows about one pod name.
type podFacts struct {
	uids        map[string]struct{}
	hostNetwork bool
}

// discoveredPods is listedPods without the rows that carry no uid.
func discoveredPods(rows []map[string]string) map[usagePodKey]*podFacts {
	return listedPods(slices.DeleteFunc(slices.Clone(rows), func(row map[string]string) bool {
		return row["uid"] == ""
	}))
}

// listedPods groups the kube_pod_info rows by (namespace, pod). A row with an
// empty namespace or pod is ignored; one without a uid, a label some charts
// drop, still says that the pod ran on the node and whether on the host network.
// A pod is host-network when any of its rows says so: one incarnation on the
// host network is enough for cAdvisor to report node traffic on that pod name.
func listedPods(rows []map[string]string) map[usagePodKey]*podFacts {
	out := map[usagePodKey]*podFacts{}
	for _, row := range rows {
		k := usagePodKey{row["namespace"], row["pod"]}
		if k.namespace == "" || k.pod == "" {
			continue
		}
		f := out[k]
		if f == nil {
			f = &podFacts{uids: map[string]struct{}{}}
			out[k] = f
		}
		if uid := row["uid"]; uid != "" {
			f.uids[uid] = struct{}{}
		}
		if row["host_network"] == "true" {
			f.hostNetwork = true
		}
	}
	return out
}

// assemblePods builds the pod list: the union of the discovered pods and every
// (namespace, pod) a pod usage series names. A pod only cAdvisor names has no
// UIDs and no network series, because its host-network status is unknown.
func assemblePods(discovered map[usagePodKey]*podFacts, reads nodeUsageReads) []PodUsage {
	series := [4]map[usagePodKey][]UsagePoint{
		seriesByPod(reads.mats[legPodCPU]),
		seriesByPod(reads.mats[legPodMemory]),
		seriesByPod(reads.mats[legPodReceive]),
		seriesByPod(reads.mats[legPodTransmit]),
	}
	keys := map[usagePodKey]struct{}{}
	for k := range discovered {
		keys[k] = struct{}{}
	}
	for _, s := range series {
		for k := range s {
			keys[k] = struct{}{}
		}
	}

	out := make([]PodUsage, 0, len(keys))
	for k := range keys {
		pu := PodUsage{
			Namespace:                     k.namespace,
			Pod:                           k.pod,
			UIDs:                          []string{},
			CPUCores:                      pointsOrEmpty(series[0][k]),
			MemoryWorkingSetBytes:         pointsOrEmpty(series[1][k]),
			NetworkReceiveBytesPerSecond:  []UsagePoint{},
			NetworkTransmitBytesPerSecond: []UsagePoint{},
			Application:                   reads.apps[promql.NamePair{Namespace: k.namespace, Name: k.pod}],
		}
		if f, ok := discovered[k]; ok {
			pu.UIDs = slices.Sorted(maps.Keys(f.uids))
			pu.HostNetwork = f.hostNetwork
			if !f.hostNetwork {
				pu.NetworkReceiveBytesPerSecond = pointsOrEmpty(series[2][k])
				pu.NetworkTransmitBytesPerSecond = pointsOrEmpty(series[3][k])
			}
		}
		out = append(out, pu)
	}
	slices.SortFunc(out, func(a, b PodUsage) int {
		return cmp.Or(strings.Compare(a.Namespace, b.Namespace), strings.Compare(a.Pod, b.Pod))
	})
	return out
}

// seriesByPod keys a pod usage matrix by (namespace, pod). A stream with an
// empty namespace or pod is attributed to no pod; the fixed selector already
// excludes it, so this only guards the reader. Each expression aggregates by
// (namespace, pod) and the merge de-duplicates label sets, so two streams
// cannot share a key; the first is kept if they ever did.
func seriesByPod(m model.Matrix) map[usagePodKey][]UsagePoint {
	out := make(map[usagePodKey][]UsagePoint, len(m))
	for _, s := range m {
		if s == nil {
			continue
		}
		k := usagePodKey{string(s.Metric["namespace"]), string(s.Metric["pod"])}
		if k.namespace == "" || k.pod == "" {
			continue
		}
		if _, dup := out[k]; dup {
			continue
		}
		out[k] = usagePoints(s)
	}
	return out
}

// assembleNode builds the node's series. Each CPU and memory matrix holds at
// most one series by construction (a single node matcher, aggregation by
// node, the label-set merge). Interfaces are the union of the receive and
// transmit matrices; an interface seen in one direction only carries an
// empty series for the other.
func assembleNode(reads nodeUsageReads) NodeUsage {
	rx := seriesByInterface(reads.mats[legNodeReceive])
	tx := seriesByInterface(reads.mats[legNodeTransmit])
	names := map[string]struct{}{}
	for n := range rx {
		names[n] = struct{}{}
	}
	for n := range tx {
		names[n] = struct{}{}
	}
	ifaces := make([]InterfaceUsage, 0, len(names))
	for _, n := range slices.Sorted(maps.Keys(names)) {
		ifaces = append(ifaces, InterfaceUsage{
			Interface:              n,
			ReceiveBytesPerSecond:  pointsOrEmpty(rx[n]),
			TransmitBytesPerSecond: pointsOrEmpty(tx[n]),
		})
	}
	return NodeUsage{
		CPUCores:              firstSeries(reads.mats[legNodeCPU]),
		MemoryWorkingSetBytes: firstSeries(reads.mats[legNodeMemory]),
		Interfaces:            ifaces,
	}
}

// ciliumEndpointPrefix names Cilium's host-side pod endpoints and its health
// endpoint. Their traffic is each pod's own network series, so they are never
// reported; the node network queries' `interface!~"lxc.*"` matcher pushes this
// same discard upstream.
const ciliumEndpointPrefix = "lxc"

// seriesByInterface keys a node network matrix by interface name. A stream
// without an interface label names no interface and is skipped, and so is a
// Cilium pod endpoint (ciliumEndpointPrefix).
func seriesByInterface(m model.Matrix) map[string][]UsagePoint {
	out := make(map[string][]UsagePoint, len(m))
	for _, s := range m {
		if s == nil {
			continue
		}
		n := string(s.Metric["interface"])
		if n == "" || strings.HasPrefix(n, ciliumEndpointPrefix) {
			continue
		}
		if _, dup := out[n]; dup {
			continue
		}
		out[n] = usagePoints(s)
	}
	return out
}

func firstSeries(m model.Matrix) []UsagePoint {
	for _, s := range m {
		if s != nil {
			return usagePoints(s)
		}
	}
	return []UsagePoint{}
}

// usagePoints copies a stream's float points into a fresh slice, ascending by
// time, dropping non-finite values as gaps: they cannot be marshalled as JSON
// and no reader in this package treats them as data. The query layer's
// stream is never written to.
func usagePoints(s *model.SampleStream) []UsagePoint {
	out := make([]UsagePoint, 0, len(s.Values))
	for _, v := range s.Values {
		if !finite(float64(v.Value)) {
			continue
		}
		out = append(out, UsagePoint{At: v.Timestamp.Time().UTC(), Value: float64(v.Value)})
	}
	slices.SortFunc(out, func(a, b UsagePoint) int { return a.At.Compare(b.At) })
	return out
}

func pointsOrEmpty(p []UsagePoint) []UsagePoint {
	if p == nil {
		return []UsagePoint{}
	}
	return p
}
