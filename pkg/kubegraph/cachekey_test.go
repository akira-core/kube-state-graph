package kubegraph_test

import (
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// query parses a raw query string, so a case reads like the request it stands
// for.
func query(t *testing.T, raw string) url.Values {
	t.Helper()
	v, err := url.ParseQuery(raw)
	require.NoError(t, err)
	return v
}

func cacheKey(t *testing.T, eng *kubegraph.Engine, ep kubegraph.Endpoint, raw string) string {
	t.Helper()
	key, err := eng.CacheKey(ep, query(t, raw))
	require.NoError(t, err, raw)
	return key
}

func keyEngine() *kubegraph.Engine { return kubegraph.New(promqlfake.New(nil), kubegraph.Options{}) }

const (
	graphBase   = "start=1700000010&end=1700003610"
	storageBare = graphBase + "&az=zone-a&env=prod"
	storageKey  = storageBare + "&aggr=aggr1"
	k8sBare     = graphBase + "&cluster=c1&az=zone-a&env=prod"
	k8sKey      = k8sBare + "&node=worker-1"
)

func TestCacheKey_Form(t *testing.T) {
	eng := keyEngine()
	for ep, raw := range map[kubegraph.Endpoint]string{
		kubegraph.EndpointGraph:        graphBase,
		kubegraph.EndpointStorageGraph: storageKey,
		kubegraph.EndpointK8sGraph:     k8sKey,
	} {
		assert.Regexp(t, fmt.Sprintf(`^v%d:%s:[0-9a-f]{64}$`, kubegraph.BodyVersion, ep), cacheKey(t, eng, ep, raw))
	}
}

// Spec: "Equivalent requests share a key" and "Requests in one alignment step
// share a key". Every spelling of a group names one request.
func TestCacheKey_EquivalentRequests(t *testing.T) {
	const (
		graph, storage, k8s = kubegraph.EndpointGraph, kubegraph.EndpointStorageGraph, kubegraph.EndpointK8sGraph
	)
	cases := map[string]struct {
		ep   kubegraph.Endpoint
		same []string
	}{
		"value order":              {graph, []string{graphBase + "&namespace=a&namespace=b", graphBase + "&namespace=b&namespace=a"}},
		"parameter order":          {graph, []string{graphBase + "&az=x&env=y", "env=y&az=x&" + graphBase}},
		"repeated value":           {graph, []string{graphBase + "&cluster=a", graphBase + "&cluster=a&cluster=a"}},
		"empty value":              {graph, []string{graphBase, graphBase + "&namespace=", graphBase + "&cluster=&az=&env="}},
		"empty beside a value":     {graph, []string{graphBase + "&namespace=a", graphBase + "&namespace=&namespace=a"}},
		"prune default":            {graph, []string{graphBase, graphBase + "&prune=true", graphBase + "&prune="}},
		"withdrawn parameters":     {graph, []string{graphBase, graphBase + "&root=x&depth=3&name=y&direction=out&edge_type=z"}},
		"another endpoint's":       {graph, []string{graphBase, graphBase + "&io_rollup=max&io_delta=true&aggr=aggr1"}},
		"timestamp notation":       {graph, []string{graphBase, "start=2023-11-14T22:13:30Z&end=2023-11-14T23:13:30Z", "start=2023-11-15T06:13:30%2B08:00&end=2023-11-15T07:13:30%2B08:00"}},
		"one alignment step":       {graph, []string{"start=1700000010&end=1700003610", "start=1700000039&end=1700003639", "start=2023-11-14T22:13:39.5Z&end=2023-11-14T23:13:39.5Z"}},
		"storage: alignment step":  {storage, []string{storageKey, "start=1700000039&end=1700003639&az=zone-a&env=prod&aggr=aggr1"}},
		"storage: empty filters":   {storage, []string{storageKey, storageKey + "&cluster=&namespace="}},
		"storage: filter order":    {storage, []string{storageKey + "&az=zone-b", graphBase + "&az=zone-b&az=zone-a&az=zone-b&env=prod&aggr=aggr1"}},
		"storage: root order":      {storage, []string{storageBare + "&aggr=x&aggr=y", storageBare + "&aggr=y&aggr=&aggr=x&aggr=y"}},
		"storage: pod root order":  {storage, []string{storageBare + "&pod=a/x&pod=b/y", storageBare + "&pod=b/y&pod=a/x&pod=b/y"}},
		"storage: subsumed root":   {storage, []string{storageBare + "&aggr=x", storageBare + "&aggr=x&aggr=ontap/x"}},
		"storage: option defaults": {storage, []string{storageKey, storageKey + "&io_rollup=last&io_delta=false", storageKey + "&io_rollup=&io_delta="}},
		"storage: repeated option": {storage, []string{storageKey + "&io_rollup=max", storageKey + "&io_rollup=max&io_rollup=max"}},
		"storage: prune ignored":   {storage, []string{storageKey, storageKey + "&prune=false"}},
		"storage: empty root kind": {storage, []string{storageKey, storageKey + "&svm="}},
		"k8s: alignment step":      {k8s, []string{k8sKey, "start=1700000039&end=1700003639&cluster=c1&az=zone-a&env=prod&node=worker-1"}},
		"k8s: empty filters":       {k8s, []string{k8sKey, k8sKey + "&namespace="}},
		"k8s: filter order":        {k8s, []string{k8sKey + "&cluster=c2", graphBase + "&cluster=c2&cluster=c1&az=zone-a&env=prod&node=worker-1"}},
		"k8s: root order":          {k8s, []string{k8sBare + "&pod=a/x&pod=b/y", k8sBare + "&pod=b/y&pod=a/x"}},
		"k8s: storage parameters":  {k8s, []string{k8sKey, k8sKey + "&aggr=aggr1&io_rollup=max&prune=false"}},
	}
	eng := keyEngine()
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			want := cacheKey(t, eng, tc.ep, tc.same[0])
			for _, raw := range tc.same[1:] {
				assert.Equal(t, want, cacheKey(t, eng, tc.ep, raw), raw)
			}
		})
	}
}

// Spec: "Every effective parameter separates keys", "Values cannot be confused
// with separators" and "First value counts for single-valued parameters". All
// keys of the table are pairwise different, across endpoints too.
func TestCacheKey_DifferentRequests(t *testing.T) {
	requests := map[kubegraph.Endpoint][]string{
		kubegraph.EndpointGraph: {
			graphBase,
			"start=1699999980&end=1700003610", // longer window
			"start=1700000040&end=1700003640", // next step
			"start=1700000010&end=1700003620", // same step of end, other length
			graphBase + "&prune=false",        // also the first of two values
			graphBase + "&cluster=a",
			graphBase + "&namespace=a",
			graphBase + "&az=a",
			graphBase + "&env=a",
			graphBase + "&namespace=a&namespace=b",
			graphBase + "&namespace=a,b",
			graphBase + "&namespace=a%22,%22b",
			graphBase + "&namespace=ab",
			graphBase + "&namespace=a&cluster=b",
			graphBase + "&namespace=b&cluster=a",
			graphBase + "&namespace=<",
			graphBase + `&namespace=\u003c`,
			graphBase + "&namespace=A",
			graphBase + "&namespace=%20a",
		},
		kubegraph.EndpointStorageGraph: {
			storageKey,
			storageKey + "&az=zone-b",
			storageKey + "&env=dev",
			storageKey + "&cluster=c1",
			storageKey + "&namespace=shop",
			storageKey + "&io_rollup=max",
			storageKey + "&io_rollup=avg",
			storageKey + "&io_delta=true",
			storageKey + "&aggr=aggr2",
			storageBare + "&aggr=ontap/aggr1",
			storageBare + "&aggr=ontap2/aggr1",
			storageBare + "&aggr=ontap/aggr1&aggr=ontap2/aggr1",
			storageBare + "&svm=aggr1",
			storageBare + "&ontap_cluster=aggr1",
			storageBare + "&ontap_node=aggr1",
			storageBare + "&node=aggr1",
			storageBare + "&pv=aggr1",
			storageBare + "&application=aggr1",
			storageBare + "&pod=a/b",
			storageBare + "&pvc=a/b",
			storageBare + "&pvc=a/c",
			storageBare + "&pvc=a/b&pvc=a/c",
			storageBare + "&pod=a/c",
			// The parameters the k8s requests below carry.
			k8sKey,
		},
		kubegraph.EndpointK8sGraph: {
			k8sKey,
			k8sKey + "&cluster=c2",
			k8sKey + "&az=zone-b",
			k8sKey + "&env=dev",
			k8sKey + "&namespace=shop",
			k8sKey + "&node=worker-2",
			k8sBare + "&pod=shop/web-0",
			k8sBare + "&pod=shop/web-0&pod=shop/web-1",
		},
	}
	eng := keyEngine()
	seen := map[string]string{}
	for ep, raws := range requests {
		for _, raw := range raws {
			key := cacheKey(t, eng, ep, raw)
			name := string(ep) + "?" + raw
			assert.NotContains(t, seen, key, "%s and %s share a key", name, seen[key])
			seen[key] = name
		}
	}

	first, second := graphBase+"&prune=true&prune=false", graphBase+"&prune=false&prune=true"
	assert.Equal(t, cacheKey(t, eng, kubegraph.EndpointGraph, graphBase), cacheKey(t, eng, kubegraph.EndpointGraph, first))
	assert.Equal(t, cacheKey(t, eng, kubegraph.EndpointGraph, graphBase+"&prune=false"), cacheKey(t, eng, kubegraph.EndpointGraph, second))
}

// With alignment off every instant is its own request, down to the nanosecond,
// and the grid is part of what a key means.
func TestCacheKey_FollowsTheEnginesGrid(t *testing.T) {
	off := kubegraph.New(promqlfake.New(nil), kubegraph.Options{EndAlign: -1})
	coarse := kubegraph.New(promqlfake.New(nil), kubegraph.Options{EndAlign: time.Hour})
	const a, b = "start=2023-11-14T22:13:20Z&end=2023-11-14T23:13:20Z", "start=2023-11-14T22:13:20.000000001Z&end=2023-11-14T23:13:20.000000001Z"
	assert.NotEqual(t, cacheKey(t, off, kubegraph.EndpointGraph, a), cacheKey(t, off, kubegraph.EndpointGraph, b))
	assert.Equal(t, cacheKey(t, coarse, kubegraph.EndpointGraph, a), cacheKey(t, coarse, kubegraph.EndpointGraph, b))
}

// Spec: "Two engines, one request": the key does not identify the engine.
func TestCacheKey_LeavesTheEngineOut(t *testing.T) {
	other := kubegraph.New(promqlfake.New(namespaceEstate()), kubegraph.Options{
		LabelKeys:           promql.LabelKeys{AZ: "zone", Env: "stage"},
		QueryCacheMaxSeries: -1,
		APITimeout:          time.Second,
		ApplicationSource:   build.ApplicationSourceAnnotation,
	})
	assert.Equal(t, cacheKey(t, keyEngine(), kubegraph.EndpointGraph, graphBase+"&az=a"),
		cacheKey(t, other, kubegraph.EndpointGraph, graphBase+"&az=a"))
}

// Spec: "Request refused only by the build". The key's length does not grow with
// the root set, and a set over the per-request cap has a key like any other.
func TestCacheKey_LargeRootSets(t *testing.T) {
	pods := func(n int) url.Values {
		v := query(t, storageBare)
		for i := range n {
			v.Add("pod", "shop/p"+strconv.Itoa(i))
		}
		return v
	}
	q := promqlfake.New(namespaceEstate())
	eng := kubegraph.New(q, kubegraph.Options{})
	accepted, err := eng.CacheKey(kubegraph.EndpointStorageGraph, pods(1600))
	require.NoError(t, err)
	refused, err := eng.CacheKey(kubegraph.EndpointStorageGraph, pods(1601))
	require.NoError(t, err)
	assert.NotEqual(t, accepted, refused)
	small := cacheKey(t, eng, kubegraph.EndpointStorageGraph, storageKey)
	assert.Len(t, accepted, len(small))
	assert.Len(t, refused, len(small))
	assert.Empty(t, q.Issued(), "a key costs no query")

	_, err = eng.BuildResult(t.Context(), kubegraph.EndpointStorageGraph, pods(1601))
	require.Error(t, err)
	assert.Equal(t, build.ReasonInvalidScope, build.AsReason(err))
	assert.Empty(t, q.Issued())
	_, err = eng.BuildResult(t.Context(), kubegraph.EndpointStorageGraph, pods(1600))
	require.NoError(t, err)
}

// The parsers accept Unix seconds of any year; time.Time refuses to encode one
// above 9999.
func TestCacheKey_FarFuture(t *testing.T) {
	eng := keyEngine()
	a := cacheKey(t, eng, kubegraph.EndpointGraph, "start=300000000000&end=300000003600")
	b := cacheKey(t, eng, kubegraph.EndpointGraph, "start=300000003600&end=300000007200")
	assert.NotEqual(t, a, b)
}

// Spec: "Caller's parameters are left alone".
func TestCacheKey_LeavesTheParametersAlone(t *testing.T) {
	for ep, raw := range map[kubegraph.Endpoint]string{
		kubegraph.EndpointGraph:        graphBase + "&namespace=b&namespace=&namespace=a&cluster=z&cluster=y",
		kubegraph.EndpointStorageGraph: storageKey + "&az=a&aggr=a0&namespace=b&namespace=a",
		kubegraph.EndpointK8sGraph:     k8sKey + "&cluster=a&node=a&namespace=b&namespace=a",
	} {
		v := query(t, raw)
		_, err := keyEngine().CacheKey(ep, v)
		require.NoError(t, err)
		assert.Equal(t, query(t, raw), v)
	}
}

// CacheKey encodes the whole parsed request, so a field JSON cannot see would be
// a parameter two different requests could differ in under one key. This walks
// every type a request holds.
func TestCacheKey_EncodesEveryRequestField(t *testing.T) {
	var walk func(t *testing.T, typ reflect.Type, path string)
	walk = func(t *testing.T, typ reflect.Type, path string) {
		switch typ.Kind() {
		case reflect.Struct:
			if typ == reflect.TypeFor[time.Time]() {
				return
			}
			for f := range typ.Fields() {
				at := path + "." + f.Name
				assert.True(t, f.IsExported(), "%s is not encoded", at)
				assert.Empty(t, f.Tag.Get("json"), "%s changes how it is encoded", at)
				walk(t, f.Type, at)
			}
		case reflect.Slice, reflect.Map:
			walk(t, typ.Elem(), path+"[]")
		case reflect.String, reflect.Bool, reflect.Int, reflect.Int64:
		default:
			t.Errorf("%s is a %s: check that CacheKey encodes it canonically", path, typ.Kind())
		}
	}
	for _, typ := range []reflect.Type{
		reflect.TypeFor[kubegraph.Request](), reflect.TypeFor[kubegraph.StorageRequest](), reflect.TypeFor[kubegraph.K8sRequest](),
	} {
		walk(t, typ, typ.Name())
	}
}

// Requests with one key build one body: the equivalence the key claims is the
// builder's own.
func TestCacheKey_EqualKeysBuildEqualBodies(t *testing.T) {
	groups := map[kubegraph.Endpoint][]string{
		kubegraph.EndpointGraph: {
			graphBase + "&prune=false&namespace=shop&namespace=other",
			"start=1700000025&end=1700003625&prune=false&namespace=other&namespace=&namespace=shop&depth=2",
		},
		kubegraph.EndpointStorageGraph: {
			storageKey + "&aggr=aggr2",
			graphBase + "&env=prod&az=zone-a&az=zone-a&aggr=aggr2&aggr=aggr1&aggr=ontap-prod/aggr1&io_rollup=last",
		},
		kubegraph.EndpointK8sGraph: {
			k8sBare + "&pod=shop/orders-0&pod=other/batch-0",
			k8sBare + "&namespace=&pod=other/batch-0&pod=shop/orders-0&aggr=x",
		},
	}
	for _, ep := range slices.Sorted(maps.Keys(groups)) {
		t.Run(string(ep), func(t *testing.T) {
			eng := kubegraph.New(promqlfake.New(namespaceEstate()), kubegraph.Options{QueryCacheMaxSeries: -1})
			keys := map[string]bool{}
			bodies := make([]any, 0, len(groups[ep]))
			for _, raw := range groups[ep] {
				keys[cacheKey(t, eng, ep, raw)] = true
				res, err := eng.BuildResult(t.Context(), ep, query(t, raw))
				require.NoError(t, err)
				require.NotEmpty(t, res.Body.Elements.Nodes)
				bodies = append(bodies, res.Body)
			}
			assert.Len(t, keys, 1)
			assert.Equal(t, bodies[0], bodies[1])
		})
	}
}
