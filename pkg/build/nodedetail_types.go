package build

// NodeDetail is the summary of one node over one window. A nil figure is not
// known, which is different from 0. Nothing in it is shared with another
// result, so the caller may modify it.
type NodeDetail struct {
	// Cluster is the composed identity `<az>-<env>-<cluster>`.
	Cluster string
	Node    string
	// NodePSIStatus covers the node's PSI; PodPSIStatus every pod's PSI and
	// OtherWaitingPods; ContainerPSIStatus every pod's Containers. Under any
	// status but PressureAvailable the figures it covers are nil or empty.
	NodePSIStatus      PressureStatus
	PodPSIStatus       PressureStatus
	ContainerPSIStatus PressureStatus
	CPU                NodeDetailNodeResource
	Memory             NodeDetailNodeResource
	// IO carries PSI only.
	IO NodeDetailNodeResource
	// Pods are ordered by namespace, then name. The order is not a ranking.
	Pods []NodeDetailPod
	// FailedInputs names the optional reads that failed, sorted.
	FailedInputs []string
}

// NodeDetailNodePSI is the node's waiting, each a fraction of time up to 1.
type NodeDetailNodePSI struct {
	Waiting     *float64
	WaitingPeak *float64
	// Stalled is never set for CPU, which the kernel does not define for a
	// whole machine.
	Stalled *float64
}

// NodeDetailNodeResource is one resource of the node. Usage is in cores for CPU
// and in working-set bytes for memory.
type NodeDetailNodeResource struct {
	PSI NodeDetailNodePSI
	// Usage is the mean over the counted steps, UsageUnderPressure the mean
	// weighted by the node's waiting at each step.
	Usage              *float64
	UsageUnderPressure *float64
	Capacity           *float64
	// UtilizationUnderPressure is UsageUnderPressure over Capacity.
	UtilizationUnderPressure *float64
	// UnattributedShare is the part of UsageUnderPressure no listed pod has a
	// share of, never below 0.
	UnattributedShare *float64
}

// NodeDetailPSI is the waiting of one pod or container, each a fraction of time
// up to 1: `Waiting` when any task waited, `Stalled` when all non-idle tasks
// did.
type NodeDetailPSI struct {
	Waiting              *float64
	WaitingUnderPressure *float64
	Stalled              *float64
	StalledUnderPressure *float64
}

// NodeDetailPodResource is one resource of one pod. I/O carries PSI and
// OtherWaitingPods only.
type NodeDetailPodResource struct {
	PSI                NodeDetailPSI
	Usage              *float64
	UsageUnderPressure *float64
	// Share is UsageUnderPressure over the node's.
	Share *float64
	// ThrottledUnderPressure is the share of periods the CPU limit stopped the
	// pod's most throttled container, or the pod itself when the limit is set
	// on the pod. CPU only.
	ThrottledUnderPressure *float64
	// OtherWaitingPods counts the other listed pods with a
	// WaitingUnderPressure of at least NodeDetailWaitingThreshold.
	OtherWaitingPods *int
}

// NodeDetailContainer is one container's waiting.
type NodeDetailContainer struct {
	Name   string
	CPU    NodeDetailPSI
	Memory NodeDetailPSI
	IO     NodeDetailPSI
}

// NodeDetailPod is one pod name on the node; successive incarnations share it.
type NodeDetailPod struct {
	Namespace string
	Name      string
	// UIDs are the UIDs kube-state-metrics reported, ascending. Empty for a pod
	// known only from usage series.
	UIDs        []string
	HostNetwork bool
	// Application is the pod's ArgoCD Application, empty when it has none or
	// when it is not known, which FailedInputs then tells.
	Application string
	CPU         NodeDetailPodResource
	Memory      NodeDetailPodResource
	IO          NodeDetailPodResource
	// Containers are ordered by name.
	Containers []NodeDetailContainer
}
