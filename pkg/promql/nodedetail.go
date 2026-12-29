package promql

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/prometheus/common/model"
)

// SignalLabel is the label a merged pressure or node detail query names its
// figures with. The values are the Signal constants, alone or prefixed with a
// Resource by ResourceSignal.
const SignalLabel = "signal"

// Resources pressure is measured for. ResourceCPU and ResourceMemory are also
// the signals of QNodeDetailNodeUsage and the `resource` values of
// QNodeDetailCapacity.
const (
	ResourceCPU    = "cpu"
	ResourceMemory = "memory"
	ResourceIO     = "io"
)

// Signal values.
const (
	// SignalWaiting and SignalStalled are pressure ratios of a pod or
	// container, and the middle of the node's ratio names.
	SignalWaiting = "waiting"
	SignalStalled = "stalled"
	// SignalWaitingPeak is the node's highest waiting ratio of any step.
	SignalWaitingPeak = "waiting_peak"
	// SignalNodeWaiting and SignalNodeStalled tell the node's series from the
	// pods' in a pressure range query.
	SignalNodeWaiting = "node_waiting"
	SignalNodeStalled = "node_stalled"
	// SignalCounterMax is the highest raw CPU waiting counter read.
	SignalCounterMax = "counter_max"
	// SignalSteps is the number of counted steps, the divisor of the plain sums
	// beside it.
	SignalSteps = "steps"
	// SignalWeight is the sum of the node's waiting ratio over the counted
	// steps, the divisor of every weighted sum of the same query.
	SignalWeight = "weight"
	// SignalUsage and SignalNodeUsage are a pod's and the node's weighted
	// usage sums.
	SignalUsage     = "usage"
	SignalNodeUsage = "node_usage"
	// SignalThrottled and SignalPeriods are the weighted CFS periods of one
	// cgroup with a CPU limit: those it was stopped in, and all of them.
	SignalThrottled = "throttled"
	SignalPeriods   = "periods"
)

// ResourceSignal is the signal value of a query that carries several
// resources, for example "memory_stalled".
func ResourceSignal(resource, signal string) string { return resource + "_" + signal }

// Metrics only the node detail and pressure reads use.
const (
	metricPeriods          = "container_cpu_cfs_periods_total"
	metricThrottledPeriods = "container_cpu_cfs_throttled_periods_total"
	metricNodeCapacity     = "kube_node_status_capacity"
	capacitySelector       = `resource=~"` + ResourceCPU + "|" + ResourceMemory + `"`
)

// observedProbe is the range the node-observed gate looks for a sample in, at
// each end of a lookback.
const observedProbe = "2m"

// NodeDetailQuery is one routed instant read of a node detail query.
type NodeDetailQuery struct {
	// Query is one of the twelve QNodeDetail queries.
	Query Query
	// At is the evaluation instant. Required.
	At time.Time
	// Window is the span evaluated: whole seconds, at least Step.
	Window time.Duration
	// Step is the spacing of the evaluation steps: whole seconds, at least 1 s.
	Step time.Duration
	// Lookback is the range each step is read over: whole seconds, at least 1 s.
	Lookback time.Duration
	// LabelKeys names the az / env labels; the zero value means the defaults.
	LabelKeys LabelKeys
	// Selector carries the az / env / cluster values. Its AZ values also
	// select the backends.
	Selector Selector
	// Node is the one node every selector is restricted to. Required.
	Node string
	// Steps is what CountedStepsFrom made of a QNodeDetailMissingSteps answer
	// for the same instant, window, step, lookback, node and Selector. It makes
	// the figures cheaper to read and never changes them; the zero value is
	// always correct.
	Steps CountedSteps
}

// QueryNodeDetail renders req and issues it to the backends serving its family
// (narrowed to the selector's zones) as an instant query, so the result cache,
// coalescing, the per-store slot and the fail-closed fan-out apply. The rows of
// a kubelet query are sums and what they are divided by, so when several
// backends answer, the first by name that counted a step supplies all of them; the
// capacity query is merged like any other, and the missing steps are returned
// only when every backend names the same ones. Validation fails before any
// upstream call. The returned vector may be shared with the cache and must not
// be modified.
func (r *Router) QueryNodeDetail(ctx context.Context, req NodeDetailQuery) (model.Vector, error) {
	name := string(req.Query)
	if err := req.validate(); err != nil {
		return nil, fmt.Errorf("%s %s: %w", opInstant, name, err)
	}
	fam, ok := FamilyOf(req.Query)
	if !ok {
		return nil, fmt.Errorf("%s %s: no upstream family declared for this query", opInstant, name)
	}
	q := r.querier(r.state.Load(), normaliseValues(req.Selector.AZ))
	switch req.Query {
	case QNodeDetailCapacity:
		return q.issue(ctx, fam, name, req.render(), req.At)
	case QNodeDetailMissingSteps:
		return q.issueAgreed(ctx, fam, name, req.render(), req.At)
	default:
		return q.issueWhole(ctx, fam, name, req.render(), req.At, countedAny)
	}
}

func (q NodeDetailQuery) validate() error {
	if _, ok := nodeDetailRenders[q.Query]; !ok {
		return errors.New("not a node detail query")
	}
	if q.Node == "" {
		return errors.New("node is required")
	}
	if q.At.IsZero() {
		return errors.New("evaluation instant is required")
	}
	for _, d := range []struct {
		name  string
		value time.Duration
	}{{"window", q.Window}, {"step", q.Step}, {"lookback", q.Lookback}} {
		if d.value < time.Second || d.value%time.Second != 0 {
			return fmt.Errorf("%s %s must be a whole number of seconds, at least 1s", d.name, d.value)
		}
	}
	if q.Window < q.Step {
		return fmt.Errorf("window %s is shorter than the step %s", q.Window, q.Step)
	}
	if q.Window > math.MaxInt64-q.Lookback {
		return fmt.Errorf("window %s plus lookback %s exceeds what a time.Duration holds", q.Window, q.Lookback)
	}
	return nil
}

// render builds the PromQL of a validated request.
func (q NodeDetailQuery) render() string {
	return nodeDetailRenders[q.Query](nodeDetailExpr{
		scoped:   nodeMatchers(q.Query, q.LabelKeys, q.Selector, q.Node),
		window:   FormatDuration(q.Window),
		reach:    FormatDuration(q.Window + q.Lookback),
		step:     FormatDuration(q.Step),
		lookback: FormatDuration(q.Lookback),
		seconds:  int64(q.Lookback / time.Second),
		steps:    q.Steps,
	})
}
