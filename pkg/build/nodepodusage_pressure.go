package build

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/prometheus/common/model"
	"golang.org/x/sync/errgroup"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// PressureStatus says what is known about a set of pressure series, in a
// NodePodUsage and in a NodeDetail.
type PressureStatus string

// The pressure statuses.
const (
	// PressureNotRequested is the status of a NodePodUsageRequest without
	// ResolvePressure. A NodeDetail never carries it.
	PressureNotRequested PressureStatus = ""
	// PressureAvailable means the reads succeeded and series matched.
	PressureAvailable PressureStatus = "available"
	// PressureAbsent means the reads succeeded and no pressure series matched.
	PressureAbsent PressureStatus = "absent"
	// PressureFailed means a read failed. A NodePodUsage still carries the
	// series its other reads returned.
	PressureFailed PressureStatus = "failed"
	// PressureAllZero is a status of pods and of containers only: each of their
	// cumulative CPU waiting counters read zero throughout, which a kubelet
	// before Kubernetes 1.36 reports when the kernel does not collect pressure.
	PressureAllZero PressureStatus = "all_zero"
)

// NodePressure is the node's whole-machine pressure, read from node_exporter.
// Each ratio is the share of time tasks spent waiting for the resource, or,
// for a stalled ratio, in which all non-idle tasks waited. The kernel defines
// no whole-machine stalled ratio for CPU. The series follow the same point
// rules as every other series of the result, so a ratio may read slightly
// above 1 and is returned as it is.
type NodePressure struct {
	Status        PressureStatus
	CPUWaiting    []UsagePoint
	MemoryWaiting []UsagePoint
	MemoryStalled []UsagePoint
	IOWaiting     []UsagePoint
	IOStalled     []UsagePoint
}

// PodPressure is one pod's pressure, read from the pod's own cgroup, and its CPU
// throttling. Its status is the result's PodPressureStatus.
type PodPressure struct {
	CPUWaiting    []UsagePoint
	CPUStalled    []UsagePoint
	MemoryWaiting []UsagePoint
	MemoryStalled []UsagePoint
	IOWaiting     []UsagePoint
	IOStalled     []UsagePoint
	// CPUThrottledRatio is the share of CPU periods in which the pod's most
	// throttled container was throttled, or the pod itself when the limit is
	// set on the pod. Empty for a pod without a CPU limit.
	CPUThrottledRatio []UsagePoint
}

// nodePressureLegs are the pressure range legs, in the order their series
// bound is checked and nodePressureReads is indexed by.
var nodePressureLegs = [...]promql.Query{
	promql.QNodeUsageCPUPressure,
	promql.QNodeUsageMemoryPressure,
	promql.QNodeUsageIOPressure,
	promql.QNodeUsageCPUThrottling,
}

const (
	pressureCPU = iota
	pressureMemory
	pressureIO
	pressureThrottling
)

// nodePressureReads holds every pressure leg's outcome, each slot written once
// by its goroutine and read after Wait.
type nodePressureReads struct {
	requested bool
	mats      [len(nodePressureLegs)]model.Matrix
	errs      [len(nodePressureLegs)]error
}

// startPressureLegs adds the pressure legs to the usage errgroup, under its
// context, so a failed usage leg cancels them. A member always returns nil:
// pressure degrades and must never cancel a usage leg.
func startPressureLegs(g *errgroup.Group, gctx context.Context, q NodeUsageQuerier, req NodePodUsageRequest, p nodeUsageParams, reads *nodePressureReads) {
	reads.requested = true
	for i, query := range nodePressureLegs {
		g.Go(func() error {
			reads.mats[i], reads.errs[i] = q.QueryRange(promql.OptionalRead(gctx), usageRangeQuery(req, p, query))
			if reads.errs[i] != nil {
				reads.mats[i] = nil
			}
			return nil
		})
	}
}

// ended returns the request context's error when it cut a pressure leg short:
// a caller that gave up must not get a degraded success.
func (r *nodePressureReads) ended(ctx context.Context) error {
	cerr := ctx.Err()
	if cerr == nil {
		return nil
	}
	for i, query := range nodePressureLegs {
		if r.errs[i] != nil {
			return fmt.Errorf("node pod usage: %s: %w: %w", query, cerr, r.errs[i])
		}
	}
	return nil
}

// checkBound applies the series bound to each signal of each pressure leg on
// its own, because one query carries several.
func (r *nodePressureReads) checkBound(maxSeries int) error {
	for i, query := range nodePressureLegs {
		counts := map[model.LabelValue]int{}
		worst := 0
		for _, s := range r.mats[i] {
			if s == nil {
				continue
			}
			signal := s.Metric[promql.SignalLabel]
			counts[signal]++
			worst = max(worst, counts[signal])
		}
		if worst > maxSeries {
			return seriesBoundError(query, worst, maxSeries)
		}
	}
	return nil
}

// failed reports whether any of the given legs failed.
func (r *nodePressureReads) failed(legs ...int) bool {
	return slices.ContainsFunc(legs, func(i int) bool { return r.errs[i] != nil })
}

// warn logs one line per failed leg. It carries no error chain, which can
// embed a backend URL.
func (r *nodePressureReads) warn(ctx context.Context) {
	for i, query := range nodePressureLegs {
		if r.errs[i] != nil {
			slog.WarnContext(ctx, "node pod usage: pressure query failed; continuing without its series",
				"query", string(query))
		}
	}
}
