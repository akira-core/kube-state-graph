package build

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/prometheus/common/model"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// NodeDetailQuerier is the upstream seam ResolveNodeDetail reads through: one
// routed label query for pod discovery, routed instant queries for the summary
// figures, and plain instant queries for the pods' controllers.
// *promql.Router satisfies it.
type NodeDetailQuerier interface {
	QueryLabels(ctx context.Context, req promql.LabelQuery) ([]map[string]string, error)
	QueryNodeDetail(ctx context.Context, req promql.NodeDetailQuery) (model.Vector, error)
	Instant(ctx context.Context, name, query string, ts time.Time) (model.Vector, error)
}

// Bounds of a node detail. An answer over a bound is an error, never a
// truncated list.
const (
	// MaxNodeDetailPods bounds the pod list and each per-pod signal.
	MaxNodeDetailPods = 1000
	// MaxNodeDetailContainers bounds the listed containers and each
	// per-container signal but the CFS periods, whose containers are not listed.
	MaxNodeDetailContainers = 5000
)

// NodeDetailWaitingThreshold is the waiting_under_pressure from which a pod
// counts in another pod's OtherWaitingPods. Almost every pod waits a little, so
// a count needs a floor; this one is a judgement, not a measured limit.
const NodeDetailWaitingThreshold = 0.1

var (
	// ErrInvalidNodeDetailRequest wraps every validation failure. A request
	// that fails validation issues no upstream query.
	ErrInvalidNodeDetailRequest = errors.New("node detail: invalid request")
	// ErrTooManySeries reports more pods or containers over the window than a
	// node detail lists.
	ErrTooManySeries = errors.New("node detail: too many series")
)

// NodeDetailRequest names one node and a time window.
type NodeDetailRequest struct {
	// Cluster is the RAW cluster label, the value `?cluster=` takes. The
	// `unknown` bucket (series without a cluster label) is not addressable.
	Cluster string
	AZ      string
	Env     string
	Node    string
	// Start and End bound the window, which is cut to whole seconds and must
	// be at least one minute. The figures are evaluated at End, which is
	// taken as given; aligning it is the caller's choice.
	Start time.Time
	End   time.Time
	// LabelKeys names the az / env labels; the zero value means the defaults.
	LabelKeys promql.LabelKeys
	// ApplicationSource is as on Options; the zero value means label.
	ApplicationSource ApplicationSource
}

// nodeDetailSteps are the step spacings, shortest first. A window too long for
// the last one takes whole days.
var nodeDetailSteps = [...]time.Duration{
	time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 30 * time.Minute,
	time.Hour, 2 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour,
}

const (
	maxNodeDetailSteps = 300
	// minNodeDetailLookback keeps two scrapes inside every step's range.
	minNodeDetailLookback = 2 * time.Minute
)

// nodeDetailStep is the shortest spacing that covers window in at most
// maxNodeDetailSteps steps.
func nodeDetailStep(window time.Duration) time.Duration {
	for _, step := range nodeDetailSteps {
		if window <= maxNodeDetailSteps*step {
			return step
		}
	}
	const day = 24 * time.Hour
	return ((window-1)/(maxNodeDetailSteps*day) + 1) * day
}

// nodeDetailPlan is what validation derives from a request.
type nodeDetailPlan struct {
	window, step, lookback time.Duration
}

// plan validates the whole request before any query.
func (r NodeDetailRequest) plan() (nodeDetailPlan, error) {
	identity := NodePodUsageRequest{Cluster: r.Cluster, AZ: r.AZ, Env: r.Env, Node: r.Node}
	err := r.ApplicationSource.validate()
	if err == nil {
		err = identity.validateIdentity()
	}
	if err == nil {
		// Every label a node detail query matches on or groups by.
		err = validateLabelKeyBinding(r.LabelKeys,
			"cluster", "node", "namespace", "pod", "container", "image", "id", "resource", promql.SignalLabel)
	}
	var p nodeDetailPlan
	if err == nil {
		p, err = r.span()
	}
	if err != nil {
		return nodeDetailPlan{}, fmt.Errorf("%w: %w", ErrInvalidNodeDetailRequest, err)
	}
	return p, nil
}

func (r NodeDetailRequest) span() (nodeDetailPlan, error) {
	switch {
	case r.Start.IsZero():
		return nodeDetailPlan{}, errors.New("start is required")
	case r.End.IsZero():
		return nodeDetailPlan{}, errors.New("end is required")
	case !r.End.After(r.Start):
		return nodeDetailPlan{}, errors.New("end must be after start")
	}
	window := r.End.Sub(r.Start).Truncate(time.Second)
	step := nodeDetailStep(window)
	if window < step {
		return nodeDetailPlan{}, fmt.Errorf("window %s is shorter than %s", window, step)
	}
	lookback := max(step, minNodeDetailLookback)
	// The discovery window is the window plus the lookback; a saturated or
	// near-saturated Duration would wrap it.
	if window > time.Duration(maxSpanSeconds)*time.Second-lookback {
		return nodeDetailPlan{}, fmt.Errorf("window plus the %s lookback exceeds what a time.Duration holds", lookback)
	}
	return nodeDetailPlan{window: window, step: step, lookback: lookback}, nil
}

// ResolveNodeDetail summarises one node over [Start, End]: the pods that ran on
// it, the node's and each pod's usage, and the waiting (PSI) of the node, the
// pods and their containers. It issues one kube_pod_info label query and twelve
// instant queries. One of them carries no figure: it lists the steps at which
// the node has no cAdvisor data, and the nine reads that leave those steps out
// start when it returns, because telling them which spares each one a read of
// every cAdvisor CPU series of the node.
//
// Each pod's ArgoCD Application is resolved by the graph build's rules from the
// controller its kube_pod_info rows name, with up to two rounds of controller
// reads by name that start when discovery returns. A node with more than
// MaxNodeDetailPods pods reads no controller.
//
// The pod list, pod CPU, pod memory and node usage reads are required. A failed
// read of pressure or capacity data is named in NodeDetail.FailedInputs, logged
// at Warn, and leaves the figures that depend on it unknown. A failed
// controller-label read is named application_labels and leaves the pods that
// depend on that controller kind without an Application; any other failed controller read is named
// controllers and leaves every Application empty.
//
// Outcomes are checked in a fixed order: a validation failure
// (ErrInvalidNodeDetailRequest, before any query); a required read failure or a
// done context; ErrTooManySeries; ErrNodeNotObserved; ErrNoUsageSeries;
// success. All but the first are a *Error carrying a Reason.
func ResolveNodeDetail(ctx context.Context, q NodeDetailQuerier, req NodeDetailRequest) (NodeDetail, error) {
	// Wall clock only, so the window matches the instants that are queried.
	req.Start, req.End = req.Start.Round(0), req.End.Round(0)
	p, err := req.plan()
	if err != nil {
		return NodeDetail{}, err
	}
	reads, err := readNodeDetail(ctx, q, req, p)
	if err != nil {
		return NodeDetail{}, err
	}
	reads.warnFailed(ctx)
	data := indexNodeDetail(reads)
	if err := checkNodeDetailBound(reads.overLimit, data); err != nil {
		return NodeDetail{}, err
	}
	if err := checkNodeDetailOutcome(req, data); err != nil {
		return NodeDetail{}, err
	}
	out := assembleNodeDetail(ctx, data)
	for i := range out.Pods {
		pod := &out.Pods[i]
		pod.Application = reads.apps.byPod[promql.NamePair{Namespace: pod.Namespace, Name: pod.Name}]
	}
	out.Cluster = req.AZ + "-" + req.Env + "-" + req.Cluster
	out.Node = req.Node
	out.FailedInputs = reads.failedInputs()
	return out, nil
}
