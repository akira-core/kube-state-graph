package kubegraph_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// An embedder gets the /v1/node-detail body in-process. It needs a routed
// engine: promql.SingleBackendTable is enough for one upstream.
func ExampleEngine_NodeDetailFromValues() {
	table, err := promql.SingleBackendTable("http://victoria-metrics:8428", "", "")
	if err != nil {
		fmt.Println(err)
		return
	}
	// A real embedder passes a factory that returns a promql.Client.
	upstream := &nodeDetailBackend{}
	router, err := promql.NewRouter(table, nil,
		func(promql.Backend) (promql.Querier, error) { return upstream, nil })
	if err != nil {
		fmt.Println(err)
		return
	}
	eng := kubegraph.NewRouted(router, kubegraph.Options{})

	params := url.Values{
		"start":   {"1700000000"},
		"end":     {"1700003600"},
		"cluster": {"c1"},
		"az":      {"zone-a"},
		"env":     {"prod"},
		"node":    {"worker-1"},
	}
	body, err := eng.NodeDetailFromValues(context.Background(), params)
	fmt.Println(err, body.Node.Cluster, len(body.Pods), *body.Pods[0].CPU.Usage)

	params.Del("node")
	_, err = eng.NodeDetailFromValues(context.Background(), params)
	var pe *kubegraph.ParseError
	if errors.As(err, &pe) {
		fmt.Println(pe.Reason)
	}

	// Output:
	// <nil> zone-a-prod-c1 1 0.5
	// missing_node
}
