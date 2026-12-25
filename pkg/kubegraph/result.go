package kubegraph

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/cytoscape"
	"github.com/akira-core/kube-state-graph/pkg/graph"
)

// Endpoint names one of the graph endpoints, for the calls that treat them
// alike (BuildResult, CacheKey). The value is the last segment of the HTTP
// route.
type Endpoint string

const (
	// EndpointGraph is /v1/graph, parsed by ParseValues.
	EndpointGraph Endpoint = "graph"
	// EndpointStorageGraph is /v1/storage-graph, parsed by ParseStorageValues.
	EndpointStorageGraph Endpoint = "storage-graph"
	// EndpointK8sGraph is /v1/k8s-graph, parsed by ParseK8sValues.
	EndpointK8sGraph Endpoint = "k8s-graph"
)

// Result is a response body together with what a caller has to know before
// storing it.
type Result struct {
	// Body is the endpoint's response body.
	Body cytoscape.Body
	// Start and End are the window Body describes: the requested one, moved
	// back to the Options.EndAlign grid.
	Start, End time.Time
	// DegradedInputs is graph.Graph.DegradedInputs: the inputs whose read
	// failed and which Body may therefore lack, nil for a complete build. The
	// same request can give a fuller body as soon as the upstream recovers, so
	// a cache should keep a degraded one for a short time only.
	DegradedInputs []string
}

// BuildResult is the whole pipeline — parse, align, build, project, serialise —
// for one endpoint. Body equals the body the matching HTTP route serves for the
// same query parameters. Invalid parameters are a *ParseError, and an endpoint
// this package does not know is an error; neither issues a query. Build failures
// propagate the build layer's typed errors, and a build whose ctx has ended is
// one of them, never a partial Result. The caller supplies any build deadline
// via ctx.
func (e *Engine) BuildResult(ctx context.Context, ep Endpoint, v url.Values) (Result, error) {
	r, err := e.resolve(ep, v)
	if err != nil {
		return Result{}, err
	}
	g, err := r.build(ctx, r.end.Sub(r.start), r.end)
	if err != nil {
		return Result{}, err
	}
	return Result{
		Body:           cytoscape.Serialise(g, r.project(g)),
		Start:          r.start,
		End:            r.end,
		DegradedInputs: g.DegradedInputs,
	}, nil
}

// resolvedRequest is one endpoint's parsed request on the engine's alignment
// grid. BuildResult runs it and CacheKey names it, so the two cannot disagree on
// what a request means.
type resolvedRequest struct {
	start, end time.Time
	// canonical is the parsed request in the form CacheKey encodes: equal for
	// requests that build the same body. Its own Start and End are cleared —
	// they are the caller's raw instants, which start and end replace.
	canonical any
	build     func(ctx context.Context, window time.Duration, end time.Time) (*graph.Graph, error)
	project   func(g *graph.Graph) graph.View
}

func (e *Engine) resolve(ep Endpoint, v url.Values) (resolvedRequest, error) {
	switch ep {
	case EndpointGraph:
		req, err := ParseValues(v)
		if err != nil {
			return resolvedRequest{}, err
		}
		start, end := AlignWindow(req.Start, req.End, e.endAlign)
		key := req
		key.Start, key.End = time.Time{}, time.Time{}
		key.Selector = canonicalSelector(req.Selector)
		key.Scope.Clusters, key.Scope.Namespaces = canonicalSet(req.Scope.Clusters), canonicalSet(req.Scope.Namespaces)
		return resolvedRequest{
			start: start, end: end, canonical: key,
			build: func(ctx context.Context, window time.Duration, end time.Time) (*graph.Graph, error) {
				return e.Build(ctx, window, end, req.Selector)
			},
			project: func(g *graph.Graph) graph.View { return graph.Project(g, req.Scope) },
		}, nil
	case EndpointStorageGraph:
		req, err := ParseStorageValues(v)
		if err != nil {
			return resolvedRequest{}, err
		}
		start, end := AlignWindow(req.Start, req.End, e.endAlign)
		key := req
		key.Start, key.End = time.Time{}, time.Time{}
		key.Selector = canonicalSelector(req.Selector)
		key.Scope = canonicalStorageScope(req.Scope)
		return resolvedRequest{
			start: start, end: end, canonical: key,
			build: func(ctx context.Context, window time.Duration, end time.Time) (*graph.Graph, error) {
				return e.BuildStorageWith(ctx, window, end, req.Selector, req.Scope.Roots,
					build.StorageOptions{IORollup: req.IORollup, IODelta: req.IODelta})
			},
			project: func(g *graph.Graph) graph.View { return graph.ProjectStorage(g, req.Scope) },
		}, nil
	case EndpointK8sGraph:
		req, err := ParseK8sValues(v)
		if err != nil {
			return resolvedRequest{}, err
		}
		start, end := AlignWindow(req.Start, req.End, e.endAlign)
		key := req
		key.Start, key.End = time.Time{}, time.Time{}
		key.Selector = canonicalSelector(req.Selector)
		key.Scope = canonicalStorageScope(req.Scope)
		return resolvedRequest{
			start: start, end: end, canonical: key,
			build: func(ctx context.Context, window time.Duration, end time.Time) (*graph.Graph, error) {
				return e.BuildK8s(ctx, window, end, req.Selector, req.Scope.Roots)
			},
			project: func(g *graph.Graph) graph.View { return graph.ProjectK8s(g, req.Scope) },
		}, nil
	default:
		return resolvedRequest{}, fmt.Errorf("kubegraph: unknown endpoint %q", ep)
	}
}
