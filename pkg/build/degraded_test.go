package build

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/graph"
	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/internal/testlog"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// failing returns a promqlfake.Querier.Fail that fails every query of the named
// families.
func failing(families ...promql.Query) func(name, query string) error {
	return func(name, _ string) error {
		for _, f := range families {
			if name == string(f) {
				return errors.New("upstream 5xx")
			}
		}
		return nil
	}
}

// buildOver runs an unfiltered /v1/graph build over q.
func buildOver(t *testing.T, q promql.Querier, opts Options) *graph.Graph {
	t.Helper()
	testlog.Capture(t) // the degrade warnings are expected
	g, err := New(q, opts, nil, nil).Build(t.Context(), time.Minute, vlrEnd, promql.Selector{})
	require.NoError(t, err)
	return g
}

// Spec: "Optional topology query fails". The cases come from the leg
// table, so a leg that becomes optional without being reported fails here.
func TestBuild_DegradedInputs_EveryOptionalLeg(t *testing.T) {
	var v topologyVectors
	var optional []promql.Query
	for _, l := range topologyLegs(&v) {
		if l.optional {
			optional = append(optional, l.query)
		}
	}
	require.NotEmpty(t, optional)
	for _, query := range optional {
		t.Run(string(query), func(t *testing.T) {
			opts := Options{}
			if annotationFamilies.reads(query) {
				opts.ApplicationSource = ApplicationSourceAnnotation
			}
			q := promqlfake.New(planEstate())
			q.Fail = failing(query)
			assert.Equal(t, []string{string(query)}, buildOver(t, q, opts).DegradedInputs)
		})
	}
}

// Spec: "Complete build". A store holding only one pod
// answers every optional family with no rows, which is an answer.
func TestBuild_DegradedInputs_NilWhenNothingFailed(t *testing.T) {
	for name, fx := range map[string]map[promql.Query]model.Vector{
		"full estate":            planEstate(),
		"every optional is bare": {promql.QPodInfo: {planKSM("namespace", "shop", "pod", "web-0", "uid", "u0")}},
	} {
		t.Run(name, func(t *testing.T) {
			g := buildOver(t, promqlfake.New(fx), Options{})
			require.NotEmpty(t, g.NodesByID)
			assert.Nil(t, g.DegradedInputs)
		})
	}
}

// Spec: "Several inputs fail". Two of the three
// qos_read_ops chunks fail, and so does the failure counter.
func TestBuild_DegradedInputs_ChunksCountOnceAndNamesAreSorted(t *testing.T) {
	fx := map[promql.Query]model.Vector{
		promql.QPodInfo: {planKSM("namespace", "db", "pod", "p-0", "uid", "u0")},
	}
	for _, id := range []string{"aaaaaaaa", "bbbbbbbb", "cccccccc"} {
		fx[promql.QPVCBindings] = append(fx[promql.QPVCBindings],
			planKSM("namespace", "db", "pod", "p-0", "persistentvolumeclaim", id, "volume", id))
		fx[promql.QPVCInfo] = append(fx[promql.QPVCInfo],
			planKSM("namespace", "db", "persistentvolumeclaim", id, "volumename", "pvc-"+id))
		fx[promql.QVolumeLabels] = append(fx[promql.QVolumeLabels],
			planHarvest("cluster", "ontap-prod", "node", "n1", "aggr", "aggr1", "svm", "svm0", "volume", "trident_pvc_"+id))
	}
	q := promqlfake.New(fx)
	q.Fail = func(name, query string) error {
		switch {
		case name == string(promql.QServiceGraphFailedTotal),
			name == string(promql.QQoSReadOps) && !strings.Contains(query, "aaaaaaaa"):
			return errors.New("upstream 5xx")
		}
		return nil
	}
	// A budget below one name's rendered length forces one chunk per name.
	g := buildOver(t, q, Options{QoSScopeBatchBytes: 21})
	require.Len(t, q.QueriesFor(promql.QQoSReadOps), 3, "the scope was chunked")
	assert.Equal(t, []string{"qos_read_ops", "traces_service_graph_request_failed_total"}, g.DegradedInputs)
}

func TestBuild_DegradedInputs_REDCompanions(t *testing.T) {
	q := promqlfake.New(planEstate())
	// The topology read reports first, and its name sorts last.
	q.Fail = failing(promql.QServiceGraphServerSecondsBucket, promql.QServiceGraphFailedTotal, promql.QVolumeLabels)
	assert.Equal(t, []string{
		"traces_service_graph_request_failed_total",
		"traces_service_graph_request_server_seconds_bucket",
		"volume_labels",
	}, buildOver(t, q, Options{}).DegradedInputs)
}

// Spec: "Retention probe fails".
func TestBuild_DegradedInputs_RetentionProbe(t *testing.T) {
	t.Run("failed", func(t *testing.T) {
		g := buildOver(t, newEmptyTopologyQuerier(t, nil, errors.New("probe exploded")), Options{})
		assert.Equal(t, []string{"up"}, g.DegradedInputs)
	})
	t.Run("answered nothing", func(t *testing.T) {
		g := buildOver(t, newEmptyTopologyQuerier(t, model.Vector{}, nil), Options{})
		assert.Nil(t, g.DegradedInputs)
	})
}

// routedPeers is planEstate plus n calls from shop/orders-0 to n distinct
// global hosts, each of which the route prescan collects as one key.
func routedPeers(n int) map[promql.Query]model.Vector {
	fx := planEstate()
	for i := range n {
		fx[promql.QServiceGraphTotal] = append(fx[promql.QServiceGraphTotal], planKSM(
			"client", "orders", "client_k8s_pod_uid", "uid-o0",
			"server", "unknown", "server_k8s_pod_uid", "",
			"client_net_peer_name", "api-"+strconv.Itoa(i)+".example.com",
			"client_dns_answers", testDNSAnswer))
	}
	return fx
}

// Spec: "Resolver error", "Endpoints over the per-build limit" and "A miss is an
// answer", over both ways the prescan drives a resolver.
func TestBuild_DegradedInputs_RouteResolution(t *testing.T) {
	type answer = func(RouteRequest) (RouteDestination, RouteOutcome, error)
	paths := map[string]func(answer) RouteResolver{
		"per key": func(fn answer) RouteResolver { return &fakeRouteResolver{fn: fn} },
		"batch": func(fn answer) RouteResolver {
			return &batchScopedResolver{scope: &fakeBatchScope{fakeRouteResolver: fakeRouteResolver{fn: fn}}}
		},
	}
	miss := func(RouteRequest) (RouteDestination, RouteOutcome, error) {
		return RouteDestination{}, RouteNoGateway, nil
	}
	cases := map[string]struct {
		peers int
		fn    answer
		want  []string
	}{
		"only misses":               {peers: 10, fn: miss},
		"no endpoint to resolve":    {peers: 0, fn: miss},
		"as many keys as the cap":   {peers: maxRouteKeys, fn: miss},
		"one key more than the cap": {peers: maxRouteKeys + 1, fn: miss, want: []string{DegradedRouteResolution}},
		"one error in ten": {peers: 10, fn: func(req RouteRequest) (RouteDestination, RouteOutcome, error) {
			if req.Host == "api-3.example.com" {
				return RouteDestination{}, "", errors.New("store unreachable")
			}
			return miss(req)
		}, want: []string{DegradedRouteResolution}},
		"a panic": {peers: 10, fn: func(req RouteRequest) (RouteDestination, RouteOutcome, error) {
			if req.Host == "api-3.example.com" {
				panic("istiod blew up")
			}
			return miss(req)
		}, want: []string{DegradedRouteResolution}},
	}
	for path, resolver := range paths {
		for name, tc := range cases {
			t.Run(path+"/"+name, func(t *testing.T) {
				g := buildOver(t, promqlfake.New(routedPeers(tc.peers)), Options{RouteResolver: resolver(tc.fn)})
				var external int
				for _, n := range g.NodesByID {
					if n.Type() == graph.NodeTypeExternal {
						external++
					}
				}
				assert.Equal(t, tc.peers, external, "each unresolved host is drawn, however it failed to resolve")
				assert.Equal(t, tc.want, g.DegradedInputs)
			})
		}
	}
}

// Without a resolver nothing was attempted, so nothing is missing.
func TestBuild_DegradedInputs_RouteResolutionOff(t *testing.T) {
	assert.Nil(t, buildOver(t, promqlfake.New(routedPeers(3)), Options{}).DegradedInputs)
}

// Spec: "Optional family served by no backend" and "Requested zone served by no
// backend": the routing table says nobody holds the rows.
func TestBuild_DegradedInputs_UnroutedQueryIsNotDegraded(t *testing.T) {
	noAlerts := []promql.Family{
		promql.FamilyKSM, promql.FamilyKubelet, promql.FamilyHarvest, promql.FamilyServiceGraph, promql.FamilyProbe,
	}
	noHarvest := []promql.Family{
		promql.FamilyKSM, promql.FamilyKubelet, promql.FamilyAlerts, promql.FamilyServiceGraph, promql.FamilyProbe,
	}
	cases := map[string]struct {
		backends []promql.Backend
		sel      promql.Selector
		unrouted promql.Family
		warns    bool
	}{
		"alerts served by no backend": {
			backends: []promql.Backend{promql.NewBackend("vm", "http://vm:8428", noAlerts, nil, "", "")},
			unrouted: promql.FamilyAlerts,
		},
		"harvest in another zone only": {
			backends: []promql.Backend{
				promql.NewBackend("vm", "http://vm:8428", noHarvest, nil, "", ""),
				promql.NewBackend("filers-b", "http://filers-b:8428", []promql.Family{promql.FamilyHarvest}, []string{"zone-b"}, "", ""),
			},
			sel:      promql.Selector{AZ: []string{"zone-a"}},
			unrouted: promql.FamilyHarvest,
			warns:    true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			logs := testlog.Capture(t)
			table, err := promql.NewTable(tc.backends)
			require.NoError(t, err)
			store := promqlfake.New(planEstate())
			router, err := promql.NewRouter(table, nil, func(promql.Backend) (promql.Querier, error) { return store, nil })
			require.NoError(t, err)

			g, err := New(router, Options{}, nil, nil).Build(t.Context(), time.Minute, vlrEnd, tc.sel)
			require.NoError(t, err)
			require.NotEmpty(t, g.NodesByID)
			for _, is := range store.Issued() {
				fam, _ := promql.FamilyOf(promql.Query(is.Name))
				require.NotEqual(t, tc.unrouted, fam, "%s reached a store", is.Name)
			}
			assert.Nil(t, g.DegradedInputs)
			assert.Equal(t, tc.warns, strings.Contains(logs.String(), "no upstream backend serves this query for the requested zones"))
		})
	}
}

// Spec: "Alert store without `tlast_over_time`" and "Alert retry fails too". The
// portable read is a second way to ask, so only its failure loses the input.
func TestBuild_DegradedInputs_PortableAlertsRead(t *testing.T) {
	bad := &v1.Error{Type: v1.ErrBadData, Msg: `unknown function with name "tlast_over_time"`}
	for name, tc := range map[string]struct {
		portable error
		want     []string
	}{
		"answered": {},
		"failed":   {portable: errors.New("upstream 5xx"), want: []string{"ALERTS"}},
	} {
		t.Run(name, func(t *testing.T) {
			q := promqlfake.New(planEstate())
			q.Fail = func(name, query string) error {
				switch {
				case name != string(promql.QAlerts):
					return nil
				case strings.HasPrefix(query, "tlast_over_time("):
					return bad
				}
				return tc.portable
			}
			g := buildOver(t, q, Options{})
			require.Len(t, q.QueriesFor(promql.QAlerts), 2)
			assert.Equal(t, tc.want, g.DegradedInputs)
		})
	}
}

// Spec: "Fail-closed endpoints". ALERTS is the only read
// the two rooted endpoints go on without; every other failure fails the build.
func TestBuildRooted_DegradedInputs(t *testing.T) {
	builds := map[string]func(t *testing.T, q promql.Querier) (*graph.Graph, error){
		"storage": func(t *testing.T, q promql.Querier) (*graph.Graph, error) {
			return New(q, Options{}, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel,
				vlrScope(t, graph.StorageRootPod, []string{"shop/orders-0"}).Roots)
		},
		"k8s": func(t *testing.T, q promql.Querier) (*graph.Graph, error) {
			return New(q, Options{}, nil, nil).BuildK8s(t.Context(), time.Minute, vlrEnd, vlrSel,
				k8sRootsOf(t, graph.StorageRootPod, "shop/orders-0"))
		},
	}
	for endpoint, build := range builds {
		t.Run(endpoint, func(t *testing.T) {
			testlog.Capture(t)
			probe := promqlfake.New(planEstate())
			g, err := build(t, probe)
			require.NoError(t, err)
			assert.Nil(t, g.DegradedInputs, "a complete build")

			families := map[promql.Query]bool{}
			for _, is := range probe.Issued() {
				families[promql.Query(is.Name)] = true
			}
			require.Contains(t, families, promql.QAlerts)
			for family := range families {
				q := promqlfake.New(planEstate())
				q.Fail = failing(family)
				g, err := build(t, q)
				if family == promql.QAlerts {
					require.NoError(t, err)
					assert.Equal(t, []string{"ALERTS"}, g.DegradedInputs)
					continue
				}
				require.Error(t, err, "%s fails the build, so there is no graph to report on", family)
			}
		})
	}
}
