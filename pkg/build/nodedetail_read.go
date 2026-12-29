package build

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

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
}{
	detailPodCPU:            {promql.QNodeDetailPodCPU, true},
	detailPodMemory:         {promql.QNodeDetailPodMemory, true},
	detailNodeUsage:         {promql.QNodeDetailNodeUsage, true},
	detailNodePressure:      {promql.QNodeDetailNodePressure, false},
	detailPodPressure:       {promql.QNodeDetailPodPressure, false},
	detailContainerPressure: {promql.QNodeDetailContainerPressure, false},
	detailContainerUnder:    {promql.QNodeDetailContainerUnderPressure, false},
	detailCPUUnder:          {promql.QNodeDetailCPUUnderPressure, false},
	detailMemoryUnder:       {promql.QNodeDetailMemoryUnderPressure, false},
	detailIOUnder:           {promql.QNodeDetailIOUnderPressure, false},
	detailCapacity:          {promql.QNodeDetailCapacity, false},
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
	// apps is written by the controller wave.
	apps nodeDetailApps
}

// readNodeDetail runs the twelve figure reads in one errgroup, and the
// controller reads in it once discovery has returned. A required read's error
// cancels the rest; an optional one is recorded. The returned error is a
// *Error. A done context wins over any recorded failure, which it may well
// have caused.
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
	for i, leg := range nodeDetailLegs {
		g.Go(func() error {
			ctx := gctx
			if !leg.required {
				ctx = promql.OptionalRead(ctx)
			}
			vec, err := q.QueryNodeDetail(ctx, promql.NodeDetailQuery{
				Query:     leg.query,
				At:        req.End,
				Window:    p.window,
				Step:      p.step,
				Lookback:  p.lookback,
				LabelKeys: req.LabelKeys,
				Selector:  sel,
				Node:      req.Node,
			})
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
	err := g.Wait()
	if cerr := ctx.Err(); cerr != nil {
		err = errors.Join(cerr, err)
	}
	if err != nil {
		return nil, nodeDetailReadError(ctx, err)
	}
	return reads, nil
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

// failedInputs names the failed optional reads, sorted.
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
