package kubegraph

import (
	"fmt"
	"math"
	"net/url"
	"time"

	"github.com/akira-core/kube-state-graph/pkg/build"
)

const (
	// minNodeDetailWindow is the shortest window a rate can be read from.
	minNodeDetailWindow = 2 * time.Minute
	// maxNodeDetailWindow (about 146 years) keeps the lookups' own window
	// arithmetic inside a time.Duration, so an absurd window is the client's
	// 400 and not a failure further down.
	maxNodeDetailWindow = time.Duration(math.MaxInt64 / 2)
)

// ParseNodeDetailValues parses the /v1/node-detail query parameters into the
// request build.ResolveNodeDetail takes. Errors are *ParseError, in this order:
// the window errors of the graph endpoints and the 2-minute minimum;
// missing_cluster, missing_az, missing_env, missing_node; then invalid_scope
// for a value that is malformed, for two different values of one parameter, and
// for cluster=unknown, the graph routes' bucket for series without a cluster
// label, which cannot be tied to one node. Every other parameter is ignored.
//
// Start and End are the caller's own instants, not yet aligned, and LabelKeys
// is left zero.
func ParseNodeDetailValues(v url.Values) (build.NodeDetailRequest, error) {
	var req build.NodeDetailRequest

	start, end, err := parseWindow(v)
	if err != nil {
		return req, err
	}
	switch window := end.Sub(start); {
	case window < minNodeDetailWindow:
		return req, &ParseError{"invalid_range", "the window must be at least 2 minutes"}
	case window > maxNodeDetailWindow:
		return req, &ParseError{"invalid_range", "the window is too long"}
	}

	params := []string{"cluster", "az", "env", "node"}
	values := make(map[string]string, len(params))
	for _, p := range params {
		got, err := atLeastOne(p, v[p])
		if err != nil {
			return req, err
		}
		values[p] = got[0]
	}
	for _, p := range params {
		if err := validateSelectorValues(p, v[p]); err != nil {
			return req, err
		}
		if len(nonEmptySorted(v[p])) > 1 {
			return req, &ParseError{"invalid_scope", fmt.Sprintf("%s takes one value", p)}
		}
	}
	if values["cluster"] == "unknown" {
		return req, &ParseError{"invalid_scope", "cluster=unknown has no node detail"}
	}

	return build.NodeDetailRequest{
		Cluster: values["cluster"], AZ: values["az"], Env: values["env"], Node: values["node"],
		Start: start, End: end,
	}, nil
}
