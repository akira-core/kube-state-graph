// Package nodedetail is the wire shape of one node detail: the JSON types of
// the GET /v1/node-detail body and their serialiser, as pkg/cytoscape is for
// graphs.
//
// A figure that is not known is absent, never null or 0. Every figure is
// rounded to 6 significant digits, and the body names no window and no
// evaluation time.
package nodedetail

// Body is the response body of one node detail.
type Body struct {
	APIVersion         string `json:"apiVersion"`
	Node               Node   `json:"node"`
	PodPSIStatus       string `json:"pod_psi_status"`
	ContainerPSIStatus string `json:"container_psi_status"`
	// WaitingThreshold is the cutoff behind every other_waiting_pods.
	WaitingThreshold float64 `json:"waiting_threshold"`
	// Pods is ordered by namespace, then name, and is never null.
	Pods []Pod `json:"pods"`
	// FailedInputs names the optional reads that failed.
	FailedInputs []string `json:"failed_inputs,omitempty"`
}

// Node is the node's own figures. Cluster is the composed identity the graph
// routes use.
type Node struct {
	Cluster   string       `json:"cluster"`
	Name      string       `json:"name"`
	PSIStatus string       `json:"psi_status"`
	CPU       NodeResource `json:"cpu"`
	Memory    NodeResource `json:"memory"`
	IO        NodeResource `json:"io"`
}

// NodeResource is one resource of the node.
type NodeResource struct {
	PSI                      *NodePSI `json:"psi,omitempty"`
	Usage                    *float64 `json:"usage,omitempty"`
	UsageUnderPressure       *float64 `json:"usage_under_pressure,omitempty"`
	Capacity                 *float64 `json:"capacity,omitempty"`
	UtilizationUnderPressure *float64 `json:"utilization_under_pressure,omitempty"`
	UnattributedShare        *float64 `json:"unattributed_share,omitempty"`
}

// NodePSI is the node's waiting on one resource.
type NodePSI struct {
	Waiting     *float64 `json:"waiting,omitempty"`
	WaitingPeak *float64 `json:"waiting_peak,omitempty"`
	Stalled     *float64 `json:"stalled,omitempty"`
}

// Pod is one pod name that ran on the node.
type Pod struct {
	Namespace   string      `json:"namespace"`
	Name        string      `json:"name"`
	UIDs        []string    `json:"uids"`
	HostNetwork bool        `json:"host_network"`
	Application string      `json:"application,omitempty"`
	CPU         PodResource `json:"cpu"`
	Memory      PodResource `json:"memory"`
	IO          PodResource `json:"io"`
	Containers  []Container `json:"containers,omitempty"`
}

// PodResource is one resource of one pod.
type PodResource struct {
	PSI                    *PSI     `json:"psi,omitempty"`
	Usage                  *float64 `json:"usage,omitempty"`
	UsageUnderPressure     *float64 `json:"usage_under_pressure,omitempty"`
	Share                  *float64 `json:"share,omitempty"`
	ThrottledUnderPressure *float64 `json:"throttled_under_pressure,omitempty"`
	OtherWaitingPods       *int     `json:"other_waiting_pods,omitempty"`
}

// Container is one container's waiting, and nothing else.
type Container struct {
	Name   string            `json:"name"`
	CPU    ContainerResource `json:"cpu"`
	Memory ContainerResource `json:"memory"`
	IO     ContainerResource `json:"io"`
}

// ContainerResource is one resource of one container.
type ContainerResource struct {
	PSI *PSI `json:"psi,omitempty"`
}

// PSI is the waiting of one pod or container on one resource.
type PSI struct {
	Waiting              *float64 `json:"waiting,omitempty"`
	WaitingUnderPressure *float64 `json:"waiting_under_pressure,omitempty"`
	Stalled              *float64 `json:"stalled,omitempty"`
	StalledUnderPressure *float64 `json:"stalled_under_pressure,omitempty"`
}
