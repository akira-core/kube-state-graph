package build

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/common/model"
	"golang.org/x/sync/errgroup"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// The instant legs, in the order nodeDetailLegs lists them.
const (
	detailPodCPU = iota
	detailPodMemory
	detailNodeUsage
	detailNodePressure
	detailPodPressure
	detailContainerPressure
	detailContainerUnder
	detailCPUUnder
	detailMemoryUnder
	detailIOUnder
	detailCapacity
	nodeDetailLegCount
)

var nodeDetailLegs = [nodeDetailLegCount]struct {
	query    promql.Query
	required bool
	// counted marks the reads of cAdvisor figures, which leave steps out.
	counted bool
}{
	detailPodCPU:            {promql.QNodeDetailPodCPU, true, true},
	detailPodMemory:         {promql.QNodeDetailPodMemory, true, true},
	detailNodeUsage:         {promql.QNodeDetailNodeUsage, true, true},
	detailNodePressure:      {promql.QNodeDetailNodePressure, false, false},
	detailPodPressure:       {promql.QNodeDetailPodPressure, false, true},
	detailContainerPressure: {promql.QNodeDetailContainerPressure, false, true},
	detailContainerUnder:    {promql.QNodeDetailContainerUnderPressure, false, true},
	detailCPUUnder:          {promql.QNodeDetailCPUUnderPressure, false, true},
	detailMemoryUnder:       {promql.QNodeDetailMemoryUnderPressure, false, true},
	detailIOUnder:           {promql.QNodeDetailIOUnderPressure, false, true},
	detailCapacity:          {promql.QNodeDetailCapacity, false, false},
}

// nodeDetailReads holds every read's result. Each element is written by one
// goroutine and read after Wait.
type nodeDetailReads struct {
	rows []map[string]string
	// overLimit is set when discovery matched more than the label query
	// returns, which is the series bound and not a failed read.
	overLimit bool
	vecs      [nodeDetailLegCount]model.Vector
	// errs holds the optional legs' failures.
	errs [nodeDetailLegCount]error
	// missingStepsErr is the failure of the read that only makes the counted
	// legs cheaper. No figure is lost with it.
	missingStepsErr error
	// apps is written by the controller wave.
	apps nodeDetailApps
}

// readNodeDetail runs every read in one errgroup: discovery and the controller
// reads once it has returned, the missing steps and the counted legs once they
// are known or their share of the time is over, and the other legs. A required read's error cancels the rest; an
// optional one is recorded. The returned error is a *Error. A done context wins
// over any recorded failure, which it may well have caused.
func readNodeDetail(ctx context.Context, q NodeDetailQuerier, req NodeDetailRequest, p nodeDetailPlan) (*nodeDetailReads, error) {
	reads := &nodeDetailReads{}
	g, gctx := errgroup.WithContext(ctx)
	sel := promql.Selector{AZ: []string{req.AZ}, Env: []string{req.Env}, Cluster: []string{req.Cluster}}
	// Bound once, so every controller read reaches the same routing snapshot
	// and only the request zone's stores.
	controllers := bindZone(q, sel)
	g.Go(func() error {
		rows, err := q.QueryLabels(gctx, nodeDetailDiscovery(req, p))
		switch {
		case errors.Is(err, promql.ErrLabelQueryLimit):
			reads.overLimit = true
		case err != nil:
			return wrapQueryError(promql.QPodInfo, err)
		}
		reads.rows = rows
		if !reads.overLimit {
			startControllerWave(g, gctx, controllers, req, p, rows, &reads.apps)
		}
		return nil
	})
	ask := func(query promql.Query) promql.NodeDetailQuery {
		return promql.NodeDetailQuery{
			Query:     query,
			At:        req.End,
			Window:    p.window,
			Step:      p.step,
			Lookback:  p.lookback,
			LabelKeys: req.LabelKeys,
			Selector:  sel,
			Node:      req.Node,
		}
	}
	start := func(counted bool, steps promql.CountedSteps) {
		for i, leg := range nodeDetailLegs {
			if leg.counted != counted {
				continue
			}
			query := ask(leg.query)
			query.Steps = steps
			g.Go(func() error {
				ctx := gctx
				if !leg.required {
					ctx = promql.OptionalRead(ctx)
				}
				vec, err := q.QueryNodeDetail(ctx, query)
				switch {
				case err == nil:
					reads.vecs[i] = vec
				case leg.required:
					return wrapQueryError(leg.query, err)
				default:
					reads.errs[i] = err
				}
				return nil
			})
		}
	}
	start(false, promql.CountedSteps{})
	g.Go(func() error {
		query := ask(promql.QNodeDetailMissingSteps)
		probeCtx, cancel := missingStepsContext(gctx)
		defer cancel()
		missing, err := q.QueryNodeDetail(probeCtx, query)
		if gctx.Err() != nil {
			return wrapQueryError(query.Query, gctx.Err())
		}
		reads.missingStepsErr = err
		// Nil after a failure, which leaves the steps to each leg.
		start(true, promql.CountedStepsFrom(missing, query))
		return nil
	})
	err := g.Wait()
	if cerr := ctx.Err(); cerr != nil {
		err = errors.Join(cerr, err)
	}
	if err != nil {
		return nil, nodeDetailReadError(ctx, err)
	}
	return reads, nil
}

// missingStepsShare is the part of the time left that the missing steps may
// take: the reads that wait for them, three of them required, can do without.
const missingStepsShare = 3

func missingStepsContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx = promql.OptionalRead(ctx)
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, time.Until(deadline)/missingStepsShare)
}

// nodeDetailDiscovery is the node pod usage discovery over this window.
func nodeDetailDiscovery(req NodeDetailRequest, p nodeDetailPlan) promql.LabelQuery {
	return discoveryQuery(NodePodUsageRequest{
		Cluster: req.Cluster, AZ: req.AZ, Env: req.Env, Node: req.Node,
		Start: req.End.Add(-p.window), End: req.End, LabelKeys: req.LabelKeys,
	}, nodeUsageParams{lookback: p.lookback})
}

// nodeDetailReadError classifies a failed read as the graph build does. The
// message and Query are safe for a response body; the cause is not.
func nodeDetailReadError(ctx context.Context, err error) error {
	cause := fmt.Errorf("node detail: %w", err)
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return NewError(ReasonCanceled, "request canceled", cause)
	case errors.Is(err, context.DeadlineExceeded):
		return NewError(ReasonTimeout, "build timeout", cause)
	}
	be := &Error{Reason: ReasonUpstream, Message: "node detail read failed", Err: cause}
	if qe, ok := errors.AsType[*QueryError](err); ok {
		be.Query = qe.Query
	}
	return be
}

// warnFailed logs each failed optional read by query name. The error chain is
// left out: it can embed a backend URL.
func (r *nodeDetailReads) warnFailed(ctx context.Context) {
	if r.missingStepsErr != nil {
		slog.WarnContext(ctx, "node detail: missing steps not read; each figure read finds them itself",
			"query", string(promql.QNodeDetailMissingSteps))
	}
	for i, leg := range nodeDetailLegs {
		if r.errs[i] != nil {
			slog.WarnContext(ctx, "node detail: optional read failed; continuing without it",
				"query", string(leg.query))
		}
	}
	for _, f := range r.apps.failed {
		slog.WarnContext(ctx, "node detail: optional read failed; continuing without it",
			"query", f.query)
	}
}

// failedInputs names the failed optional reads, sorted. The missing steps are
// not one: no figure depends on that read.
func (r *nodeDetailReads) failedInputs() []string {
	var out []string
	for i, leg := range nodeDetailLegs {
		if r.errs[i] != nil {
			out = append(out, strings.TrimPrefix(string(leg.query), "node_detail_"))
		}
	}
	for _, f := range r.apps.failed {
		out = append(out, f.input)
	}
	slices.Sort(out)
	// Several label families share one name.
	return slices.Compact(out)
}
