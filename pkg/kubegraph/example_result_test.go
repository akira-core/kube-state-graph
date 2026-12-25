package kubegraph_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"time"

	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
)

// bodyStore stands in for the embedder's own store: Redis, an in-process LRU,
// anything that keeps bytes for a while.
type bodyStore map[string][]byte

func (s bodyStore) get(key string) ([]byte, bool)             { b, ok := s[key]; return b, ok }
func (s bodyStore) set(key string, b []byte, _ time.Duration) { s[key] = b }

// A cache of finished bodies in front of the engine. CacheKey names the request
// without a query; the prefix names the engine and the tenant, which the key
// does not. A body that lacks an input is kept for seconds, and an error is
// never kept.
func ExampleEngine_BuildResult() {
	upstream := promqlfake.New(k8sFixtures())
	eng := kubegraph.New(upstream, kubegraph.Options{QueryCacheMaxSeries: -1})
	store := bodyStore{}

	serve := func(ctx context.Context, ep kubegraph.Endpoint, params url.Values) ([]byte, error) {
		key, err := eng.CacheKey(ep, params)
		if err != nil {
			return nil, err
		}
		key = "prod-estate/" + key
		if body, ok := store.get(key); ok {
			return body, nil
		}
		res, err := eng.BuildResult(ctx, ep, params)
		if err != nil {
			return nil, err
		}
		body, err := json.Marshal(res.Body)
		if err != nil {
			return nil, err
		}
		ttl := time.Minute
		if len(res.DegradedInputs) > 0 {
			ttl = 5 * time.Second
		}
		store.set(key, body, ttl)
		return body, nil
	}

	first, err := serve(context.Background(), kubegraph.EndpointK8sGraph, url.Values{
		"start": {"1700000000"}, "end": {"1700003600"},
		"cluster": {"c1"}, "az": {"zone-a"}, "env": {"prod"}, "pod": {"shop/web-0", "shop/api-0"},
	})
	fmt.Println(err, len(first) > 0)
	queries := len(upstream.Issued())

	// The same request, spelt differently and a few seconds later.
	second, err := serve(context.Background(), kubegraph.EndpointK8sGraph, url.Values{
		"start": {"1700000007"}, "end": {"1700003607"},
		"cluster": {"c1"}, "az": {"zone-a", "zone-a"}, "env": {"prod"}, "pod": {"shop/api-0", "shop/web-0"},
	})
	fmt.Println(err, string(second) == string(first), len(upstream.Issued()) == queries)

	// Output:
	// <nil> true
	// <nil> true true
}
