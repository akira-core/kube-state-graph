package kubegraph

import (
	"context"
	"errors"
	"net/url"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/nodedetail"
)

// ErrNodeDetailNeedsRouter reports a node detail asked of an Engine whose
// querier cannot route a query by family: a build.NodeDetailQuerier, which
// *promql.Router is, is required.
var ErrNodeDetailNeedsRouter = errors.New("kubegraph: node detail needs a routed querier (*promql.Router)")

// NodeDetailFromValues parses the /v1/node-detail query parameters, aligns the
// window to Options.EndAlign, summarises the node and serialises the body the
// route serves.
//
// The parameters are checked first, so an invalid one is a *ParseError on every
// Engine; then an Engine without a router is ErrNodeDetailNeedsRouter. Neither
// issues a query. Lookup failures are build.ResolveNodeDetail's, so
// errors.Is(err, build.ErrNodeNotObserved) and its siblings work. The caller
// supplies any deadline via ctx.
func (e *Engine) NodeDetailFromValues(ctx context.Context, v url.Values) (nodedetail.Body, error) {
	req, err := ParseNodeDetailValues(v)
	if err != nil {
		return nodedetail.Body{}, err
	}
	q, ok := e.q.(build.NodeDetailQuerier)
	if !ok {
		return nodedetail.Body{}, ErrNodeDetailNeedsRouter
	}
	req.Start, req.End = AlignWindow(req.Start, req.End, e.endAlign)
	req.LabelKeys = e.labelKeys
	req.ApplicationSource = e.applicationSource
	detail, err := build.ResolveNodeDetail(ctx, q, req)
	if err != nil {
		return nodedetail.Body{}, err
	}
	return nodedetail.Serialise(detail), nil
}
