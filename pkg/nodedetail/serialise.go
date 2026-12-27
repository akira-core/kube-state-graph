package nodedetail

import (
	"slices"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/cytoscape"
	"github.com/akira-core/kube-state-graph/pkg/internal/sigfig"
)

// Serialise renders d as a body. The body shares no memory with d, and keeps
// d's order of pods, UIDs, containers and failed inputs.
func Serialise(d build.NodeDetail) Body {
	pods := make([]Pod, 0, len(d.Pods))
	for i := range d.Pods {
		pods = append(pods, pod(&d.Pods[i]))
	}
	return Body{
		APIVersion: cytoscape.APIVersion,
		Node: Node{
			Cluster:   d.Cluster,
			Name:      d.Node,
			PSIStatus: string(d.NodePSIStatus),
			CPU:       nodeResource(d.CPU),
			Memory:    nodeResource(d.Memory),
			IO:        nodeResource(d.IO),
		},
		PodPSIStatus:       string(d.PodPSIStatus),
		ContainerPSIStatus: string(d.ContainerPSIStatus),
		WaitingThreshold:   build.NodeDetailWaitingThreshold,
		Pods:               pods,
		FailedInputs:       slices.Clone(d.FailedInputs),
	}
}

func nodeResource(r build.NodeDetailNodeResource) NodeResource {
	out := NodeResource{
		Usage:                    rounded(r.Usage),
		UsageUnderPressure:       rounded(r.UsageUnderPressure),
		Capacity:                 rounded(r.Capacity),
		UtilizationUnderPressure: rounded(r.UtilizationUnderPressure),
		UnattributedShare:        rounded(r.UnattributedShare),
	}
	psi := NodePSI{
		Waiting:     rounded(r.PSI.Waiting),
		WaitingPeak: rounded(r.PSI.WaitingPeak),
		Stalled:     rounded(r.PSI.Stalled),
	}
	if psi != (NodePSI{}) {
		out.PSI = &psi
	}
	return out
}

func pod(p *build.NodeDetailPod) Pod {
	containers := make([]Container, 0, len(p.Containers))
	for _, c := range p.Containers {
		containers = append(containers, Container{
			Name:   c.Name,
			CPU:    ContainerResource{PSI: psi(c.CPU)},
			Memory: ContainerResource{PSI: psi(c.Memory)},
			IO:     ContainerResource{PSI: psi(c.IO)},
		})
	}
	return Pod{
		Namespace:   p.Namespace,
		Name:        p.Name,
		UIDs:        append([]string{}, p.UIDs...), // [] rather than null
		HostNetwork: p.HostNetwork,
		Application: p.Application,
		CPU:         podResource(p.CPU),
		Memory:      podResource(p.Memory),
		IO:          podResource(p.IO),
		Containers:  containers,
	}
}

func podResource(r build.NodeDetailPodResource) PodResource {
	out := PodResource{
		PSI:                    psi(r.PSI),
		Usage:                  rounded(r.Usage),
		UsageUnderPressure:     rounded(r.UsageUnderPressure),
		Share:                  rounded(r.Share),
		ThrottledUnderPressure: rounded(r.ThrottledUnderPressure),
	}
	if r.OtherWaitingPods != nil {
		out.OtherWaitingPods = new(*r.OtherWaitingPods)
	}
	return out
}

// psi is nil when no ratio is known, so the object is absent rather than empty.
func psi(p build.NodeDetailPSI) *PSI {
	out := PSI{
		Waiting:              rounded(p.Waiting),
		WaitingUnderPressure: rounded(p.WaitingUnderPressure),
		Stalled:              rounded(p.Stalled),
		StalledUnderPressure: rounded(p.StalledUnderPressure),
	}
	if out == (PSI{}) {
		return nil
	}
	return &out
}

func rounded(v *float64) *float64 {
	if v == nil {
		return nil
	}
	return new(sigfig.Round6(*v))
}
