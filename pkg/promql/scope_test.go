package promql

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenderScoped(t *testing.T) {
	t.Parallel()

	t.Run("an empty selector leaves the scope as the only matcher", func(t *testing.T) {
		got, ok := RenderScoped(QPodInfo, 5*time.Minute, LabelKeys{}, Selector{}, []string{"b", "a"})
		require.True(t, ok)
		assert.Equal(t, `last_over_time(kube_pod_info{pod=~"a|b"}[5m])`, got,
			"values are sorted, so the rendered string is a pure function of the set")
	})

	t.Run("one value renders an exact matcher", func(t *testing.T) {
		got, ok := RenderScoped(QPodOwner, time.Minute, LabelKeys{}, Selector{}, []string{"a", "", "a"})
		require.True(t, ok)
		assert.Equal(t, `last_over_time(kube_pod_owner{pod="a"}[1m])`, got)
	})

	t.Run("request matchers precede the scope", func(t *testing.T) {
		sel := Selector{
			AZ: []string{"zone-a"}, Env: []string{"prod"},
			Cluster: []string{"c1"}, Namespace: []string{"shop"},
		}
		for _, q := range PodScopedQueries {
			got, ok := RenderScoped(q, time.Minute, LabelKeys{}, sel, []string{"web-0", "orders-0"})
			require.True(t, ok)
			base := rangeRead(Render(q, time.Minute, LabelKeys{}, sel))
			want := strings.TrimSuffix(base, "}[1m])") + `,pod=~"orders-0|web-0"}[1m])`
			assert.Equal(t, want, got, "%s: Render's range read with exactly one matcher appended", q)
		}
	})

	t.Run("configured label keys are honoured", func(t *testing.T) {
		got, ok := RenderScoped(QPodInfo, time.Minute, LabelKeys{AZ: "zone", Env: "stage"},
			Selector{AZ: []string{"zone-a"}, Env: []string{"prod"}}, []string{"a"})
		require.True(t, ok)
		assert.Equal(t, `last_over_time(kube_pod_info{zone="zone-a",stage="prod",pod="a"}[1m])`, got)
	})

	t.Run("a metacharacter in a name matches itself literally", func(t *testing.T) {
		got, ok := RenderScoped(QPodInfo, time.Minute, LabelKeys{}, Selector{}, []string{"web.0", "web-1"})
		require.True(t, ok)
		assert.Contains(t, got, `pod=~"web-1|web\\.0"`, "sorted: - sorts before .")
	})

	t.Run("an empty scope renders nothing at all", func(t *testing.T) {
		_, ok := RenderScoped(QPodInfo, time.Minute, LabelKeys{}, Selector{}, nil)
		assert.False(t, ok)
		_, ok = RenderScoped(QPodInfo, time.Minute, LabelKeys{}, Selector{}, []string{"", ""})
		assert.False(t, ok)
	})

	t.Run("only the reference- and claim-scoped families are scopeable", func(t *testing.T) {
		for _, q := range slices.Concat(ReferenceScopedQueries, ClaimScopedQueries) {
			_, ok := RenderScoped(q, time.Minute, LabelKeys{}, Selector{}, []string{"a"})
			assert.True(t, ok, string(q))
		}
		for _, q := range []Query{QPodContainerInfo, QServiceInfo, QQoSReadOps, QAlerts} {
			_, ok := RenderScoped(q, time.Minute, LabelKeys{}, Selector{}, []string{"a"})
			assert.False(t, ok, string(q))
		}
	})

	t.Run("a fixed selector is rendered ahead of the scope", func(t *testing.T) {
		got, ok := RenderScoped(QJobOwner, time.Minute, LabelKeys{}, Selector{}, []string{"b", "a"})
		require.True(t, ok)
		assert.Equal(t,
			`last_over_time(kube_job_owner{owner_kind="CronJob",owner_is_controller="true",job_name=~"a|b"}[1m])`,
			got, "the CronJob-controller selector must survive a scoped render")
	})

	t.Run("the node type alternation precedes the node scope", func(t *testing.T) {
		got, ok := RenderScoped(QNodeAddresses, time.Minute, LabelKeys{}, Selector{}, []string{"n2", "n1"})
		require.True(t, ok)
		assert.Equal(t,
			`last_over_time(kube_node_status_addresses{type=~"ExternalIP|InternalIP",node=~"n1|n2"}[1m])`,
			got)
	})

	t.Run("the tracking-id selector survives a scoped controller-annotation render", func(t *testing.T) {
		got, ok := RenderScoped(QDeploymentAnnotations, time.Minute, LabelKeys{}, Selector{}, []string{"web"})
		require.True(t, ok)
		assert.Equal(t,
			`last_over_time(kube_deployment_annotations{annotation_argocd_argoproj_io_tracking_id!="",deployment="web"}[1m])`,
			got)
	})

	t.Run("a non-scopeable query still returns ok=false", func(t *testing.T) {
		for _, q := range []Query{QPodContainerInfo, QServiceInfo, QQoSReadOps, QAlerts, QUpProbe} {
			_, ok := RenderScoped(q, time.Minute, LabelKeys{}, Selector{}, []string{"a"})
			assert.False(t, ok, string(q))
		}
	})
}

// TestRenderScoped_IsRenderPlusOneMatcher pins, for EVERY scopeable query and
// with and without a request-scoped selector, that the scoped string is
// exactly Render's range read with one `<label>=~"…"` (or `<label>="…"`) matcher
// appended as the last element inside the braces — so a family's fixed
// selector can never drift between its unscoped and scoped renderings.
func TestRenderScoped_IsRenderPlusOneMatcher(t *testing.T) {
	t.Parallel()
	sel := Selector{AZ: []string{"zone-a"}, Env: []string{"prod"}, Cluster: []string{"c1"}, Namespace: []string{"shop"}}
	for _, q := range slices.Concat(ReferenceScopedQueries, ClaimScopedQueries) {
		label := scopedLabel[q]
		for _, s := range []Selector{{}, sel} {
			t.Run(string(q), func(t *testing.T) {
				got, ok := RenderScoped(q, time.Minute, LabelKeys{}, s, []string{"b", "a"})
				require.True(t, ok)
				base := rangeRead(Render(q, time.Minute, LabelKeys{}, s))
				want := strings.TrimSuffix(base, "}[1m])") + `,` + label + `=~"a|b"}[1m])`
				if !strings.Contains(base, "{") {
					// No fixed selector and no request matcher: Render emits no
					// braces at all, so the scoped form opens its own.
					want = strings.TrimSuffix(base, "[1m])") + `{` + label + `=~"a|b"}[1m])`
				}
				assert.Equal(t, want, got)
			})
		}
	}
}

// A data-derived scope is not a request dimension: the pod families keep the
// dimension set they had, so Selector.Reaches and every unscoped render of them
// are unchanged.
func TestQueryDims_ScopedPodLegsUnchanged(t *testing.T) {
	t.Parallel()
	for _, q := range PodScopedQueries {
		assert.Equal(t, dimsNamespaced, queryDims[q], string(q))
		assert.Equal(t, `last_over_time(`+string(q)+`[1m])`,
			rangeRead(Render(q, time.Minute, LabelKeys{}, Selector{})))
	}
}

// A by-reference plan changes WHICH BUILD issues a family, never what
// dimension that family accepts once it is issued: every ReferenceScopedQueries
// member keeps the queryDims entry it had before this capability existed, and
// TestQueryDims_EveryQueryListed still holds.
func TestQueryDims_ReferenceScopedLegsUnchanged(t *testing.T) {
	t.Parallel()
	want := map[Query]dims{
		QPodInfo:  dimsNamespaced,
		QPodOwner: dimsNamespaced,

		QNodeInfo:            dimsClusterScoped,
		QNodeAddresses:       dimsClusterScoped,
		QNodeLabels:          dimsClusterScoped,
		QNodeStatusCondition: dimsClusterScoped,

		QReplicaSetOwner:        dimsNamespaced,
		QReplicaSetAnnotations:  dimsNamespaced,
		QJobOwner:               dimsNamespaced,
		QJobAnnotations:         dimsNamespaced,
		QDeploymentAnnotations:  dimsNamespaced,
		QStatefulSetAnnotations: dimsNamespaced,
		QDaemonSetAnnotations:   dimsNamespaced,
		QCronJobAnnotations:     dimsNamespaced,
		QDeploymentLabels:       dimsNamespaced,
		QStatefulSetLabels:      dimsNamespaced,
		QDaemonSetLabels:        dimsNamespaced,
		QReplicaSetLabels:       dimsNamespaced,
		QJobLabels:              dimsNamespaced,
		QCronJobLabels:          dimsNamespaced,
	}
	assert.Len(t, want, len(ReferenceScopedQueries), "the pin must cover every scoped query")
	for _, q := range ReferenceScopedQueries {
		assert.Equal(t, want[q], queryDims[q], string(q))
	}
}

// The six claim-keyed families a hub-mode storage build reads by reference:
// each renders its fixed selector (only the claim-label family has one), then the request
// matchers, then the scope — on `volumename` for the claim-info family and on
// `persistentvolumeclaim` for the others.
func TestRenderScoped_ClaimScopedQueries(t *testing.T) {
	t.Parallel()
	sel := Selector{Cluster: []string{"c1"}, Namespace: []string{"shop"}}
	want := map[Query]string{
		QPVCInfo:                    `last_over_time(kube_persistentvolumeclaim_info{cluster="c1",namespace="shop",volumename=~"pvc-a|pvc-b"}[1m])`,
		QPVCBindings:                `last_over_time(kube_pod_spec_volumes_persistentvolumeclaims_info{cluster="c1",namespace="shop",persistentvolumeclaim=~"pvc-a|pvc-b"}[1m])`,
		QPVCAnnotations:             `last_over_time(kube_persistentvolumeclaim_annotations{cluster="c1",namespace="shop",persistentvolumeclaim=~"pvc-a|pvc-b"}[1m])`,
		QPVCLabels:                  `last_over_time(kube_persistentvolumeclaim_labels{label_app_kubernetes_io_instance!="",cluster="c1",namespace="shop",persistentvolumeclaim=~"pvc-a|pvc-b"}[1m])`,
		QKubeletVolumeUsedBytes:     `last_over_time(kubelet_volume_stats_used_bytes{cluster="c1",namespace="shop",persistentvolumeclaim=~"pvc-a|pvc-b"}[1m])`,
		QKubeletVolumeCapacityBytes: `last_over_time(kubelet_volume_stats_capacity_bytes{cluster="c1",namespace="shop",persistentvolumeclaim=~"pvc-a|pvc-b"}[1m])`,
	}
	require.Len(t, want, len(ClaimScopedQueries), "the pin must cover every claim-scoped query")
	for _, q := range ClaimScopedQueries {
		got, ok := RenderScoped(q, time.Minute, LabelKeys{}, sel, []string{"pvc-b", "pvc-a", "pvc-b"})
		require.True(t, ok, string(q))
		assert.Equal(t, want[q], got, string(q))
	}
	for _, q := range ClaimScopedQueries {
		assert.NotContains(t, ReferenceScopedQueries, q,
			"%s is by-reference only in hub mode, so it must not join the unconditional set", q)
		assert.Equal(t, dimsNamespaced, queryDims[q], "%s keeps its request dimensions", q)
	}
}

func TestRenderPodInfoByNode(t *testing.T) {
	t.Parallel()

	got, ok := RenderPodInfoByNode(5*time.Minute, LabelKeys{}, Selector{}, []string{"worker-2", "worker-1", "worker-1"})
	require.True(t, ok)
	assert.Equal(t, `last_over_time(kube_pod_info{node=~"worker-1|worker-2"}[5m])`, got)

	one, ok := RenderPodInfoByNode(time.Minute, LabelKeys{}, Selector{
		AZ: []string{"zone-a"}, Env: []string{"prod"}, Cluster: []string{"c1"}, Namespace: []string{"shop"},
	}, []string{"worker-1"})
	require.True(t, ok)
	assert.Equal(t,
		`last_over_time(kube_pod_info{az="zone-a",env="prod",cluster="c1",namespace="shop",node="worker-1"}[1m])`,
		one)
	assert.NotContains(t, one, `pod=`, "the node scope must not also restrict the pod name")

	keys, ok := RenderPodInfoByNode(time.Minute, LabelKeys{AZ: "zone", Env: "stage"},
		Selector{AZ: []string{"zone-a"}, Env: []string{"prod"}}, []string{"worker-1"})
	require.True(t, ok)
	assert.Equal(t, `last_over_time(kube_pod_info{zone="zone-a",stage="prod",node="worker-1"}[1m])`, keys)

	meta, ok := RenderPodInfoByNode(time.Minute, LabelKeys{}, Selector{}, []string{`worker.1`, `a"b`})
	require.True(t, ok)
	assert.Contains(t, meta, `node=~"a\"b|worker\\.1"`)

	byPod, ok := RenderScoped(QPodInfo, time.Minute, LabelKeys{}, Selector{}, []string{"worker-1"})
	require.True(t, ok)
	assert.Equal(t, `last_over_time(kube_pod_info{pod="worker-1"}[1m])`, byPod,
		"the pod-name scope stays the incarnation and mounter key")

	_, ok = RenderPodInfoByNode(time.Minute, LabelKeys{}, Selector{}, nil)
	assert.False(t, ok)
	_, ok = RenderPodInfoByNode(time.Minute, LabelKeys{}, Selector{}, []string{"", ""})
	assert.False(t, ok)
}

func TestRenderNamesInNamespace_Pods(t *testing.T) {
	t.Parallel()

	for _, q := range PodNamespaceScopedQueries {
		got, ok := RenderNamesInNamespace(q, time.Minute, LabelKeys{}, Selector{}, "shop", PodLabel, []string{"web-0", "orders-0", "web-0"})
		require.True(t, ok, q)
		assert.Equal(t,
			`last_over_time(`+string(q)+`{namespace="shop",pod=~"orders-0|web-0"}[1m])`,
			got, "one namespace as an equality, its pods as the alternation")
	}

	one, ok := RenderNamesInNamespace(QPodInfo, time.Minute, LabelKeys{}, Selector{}, "shop", PodLabel, []string{"orders-0"})
	require.True(t, ok)
	assert.Equal(t, `last_over_time(kube_pod_info{namespace="shop",pod="orders-0"}[1m])`, one)

	sel, ok := RenderNamesInNamespace(QPodOwner, time.Minute, LabelKeys{}, Selector{
		AZ: []string{"zone-a"}, Env: []string{"prod"}, Cluster: []string{"c1"}, Namespace: []string{"shop", "platform"},
	}, "shop", PodLabel, []string{"orders-0"})
	require.True(t, ok)
	assert.Equal(t,
		`last_over_time(kube_pod_owner{az="zone-a",env="prod",cluster="c1",namespace=~"platform|shop",namespace="shop",pod="orders-0"}[1m])`,
		sel, "the request matchers come first and are composed with the pair, never replaced")

	meta, ok := RenderNamesInNamespace(QPVCBindings, time.Minute, LabelKeys{}, Selector{}, `shop"a`, PodLabel, []string{`web.0`, "z"})
	require.True(t, ok)
	assert.Equal(t,
		`last_over_time(kube_pod_spec_volumes_persistentvolumeclaims_info{namespace="shop\"a",pod=~"web\\.0|z"}[1m])`,
		meta)

	empty, ok := RenderNamesInNamespace(QPodInfo, time.Minute, LabelKeys{}, Selector{}, "", PodLabel, []string{"orders-0"})
	require.True(t, ok)
	assert.Equal(t, `last_over_time(kube_pod_info{namespace="",pod="orders-0"}[1m])`, empty,
		"the namespace equality is always rendered, so a query never spans namespaces")

	_, ok = RenderNamesInNamespace(QPodInfo, time.Minute, LabelKeys{}, Selector{}, "shop", PodLabel, nil)
	assert.False(t, ok)
	_, ok = RenderNamesInNamespace(QPodInfo, time.Minute, LabelKeys{}, Selector{}, "shop", PodLabel, []string{""})
	assert.False(t, ok)
	_, ok = RenderNamesInNamespace(QNodeInfo, time.Minute, LabelKeys{}, Selector{}, "shop", PodLabel, []string{"orders-0"})
	assert.False(t, ok, "a family not keyed by (namespace, name) is refused")
}

// The claim-info family is keyed by (namespace, claim): the pvc-root seed reads
// it one namespace at a time, so a same-named claim in another namespace is
// never read.
func TestRenderNamesInNamespace_Claims(t *testing.T) {
	t.Parallel()

	got, ok := RenderNamesInNamespace(QPVCInfo, time.Minute, LabelKeys{}, Selector{},
		"shop", ClaimLabel, []string{"orders-data", "cache", "orders-data"})
	require.True(t, ok)
	assert.Equal(t,
		`last_over_time(kube_persistentvolumeclaim_info{namespace="shop",persistentvolumeclaim=~"cache|orders-data"}[1m])`,
		got)

	one, ok := RenderNamesInNamespace(QPVCInfo, time.Minute, LabelKeys{}, Selector{},
		"platform", ClaimLabel, []string{"queue"})
	require.True(t, ok)
	assert.Equal(t,
		`last_over_time(kube_persistentvolumeclaim_info{namespace="platform",persistentvolumeclaim="queue"}[1m])`, one)

	sel, ok := RenderNamesInNamespace(QPVCInfo, time.Minute, LabelKeys{}, Selector{
		AZ: []string{"zone-a"}, Env: []string{"prod"}, Namespace: []string{"shop", "platform"},
	}, "shop", ClaimLabel, []string{"cache"})
	require.True(t, ok)
	assert.Equal(t,
		`last_over_time(kube_persistentvolumeclaim_info{az="zone-a",env="prod",namespace=~"platform|shop",namespace="shop",persistentvolumeclaim="cache"}[1m])`,
		sel, "the request matchers come first and are composed with the pair, never replaced")

	_, ok = RenderNamesInNamespace(QPVCInfo, time.Minute, LabelKeys{}, Selector{}, "shop", ClaimLabel, nil)
	assert.False(t, ok)
	_, ok = RenderNamesInNamespace(QPVCInfo, time.Minute, LabelKeys{}, Selector{}, "shop", ClaimLabel, []string{""})
	assert.False(t, ok)
}

// Every claim-keyed family a hub-mode build reads is namespace-scoped: the
// claim-name restriction alone would read a common claim name in every
// namespace of the estate.
func TestRenderNamesInNamespace_EveryClaimFamily(t *testing.T) {
	t.Parallel()

	for _, q := range ClaimScopedQueries {
		got, ok := RenderNamesInNamespace(q, time.Minute, LabelKeys{}, Selector{}, "shop", ClaimLabel, []string{"data"})
		require.True(t, ok, q)
		assert.Contains(t, got, `namespace="shop",persistentvolumeclaim="data"`, q)
		assert.True(t, strings.HasPrefix(got, "last_over_time("+string(q)+"{"), q)
	}
}

// A family is refused under a label it is not keyed by, so a caller cannot
// restrict a pod-keyed family on a claim name (or the reverse) and read the
// wrong population.
func TestRenderNamesInNamespace_RefusesAMismatchedLabel(t *testing.T) {
	t.Parallel()

	_, ok := RenderNamesInNamespace(QPVCInfo, time.Minute, LabelKeys{}, Selector{}, "shop", PodLabel, []string{"x"})
	assert.False(t, ok, "claim info is keyed by persistentvolumeclaim, not pod")
	_, ok = RenderNamesInNamespace(QPodInfo, time.Minute, LabelKeys{}, Selector{}, "shop", ClaimLabel, []string{"x"})
	assert.False(t, ok, "pod info is keyed by pod, not persistentvolumeclaim")
	_, ok = RenderNamesInNamespace(QPodInfo, time.Minute, LabelKeys{}, Selector{}, "shop", "", []string{"x"})
	assert.False(t, ok)
}

func TestNamespaceEqualityCost(t *testing.T) {
	t.Parallel()
	got, ok := RenderNamesInNamespace(QPodInfo, time.Minute, LabelKeys{}, Selector{}, `sh"op`, PodLabel, []string{"p"})
	require.True(t, ok)
	pair := `namespace="sh\"op",`
	require.Contains(t, got, pair)
	assert.Equal(t, len(pair), NamespaceEqualityCost(`sh"op`),
		"the cost is the rendered equality plus its separator, escaping included")
}

func TestRenderClaimBindingsByPod(t *testing.T) {
	t.Parallel()

	got, ok := RenderClaimBindingsByPod(time.Minute, LabelKeys{}, Selector{},
		[]string{"shop", "platform", "shop"}, []string{"redis-0", "orders-0"})
	require.True(t, ok)
	assert.Equal(t,
		`last_over_time(kube_pod_spec_volumes_persistentvolumeclaims_info{namespace=~"platform|shop",pod=~"orders-0|redis-0"}[1m])`,
		got)

	one, ok := RenderClaimBindingsByPod(time.Minute, LabelKeys{}, Selector{}, []string{"shop"}, []string{"orders-0"})
	require.True(t, ok)
	assert.Equal(t,
		`last_over_time(kube_pod_spec_volumes_persistentvolumeclaims_info{namespace="shop",pod="orders-0"}[1m])`,
		one)

	sel, ok := RenderClaimBindingsByPod(time.Minute, LabelKeys{}, Selector{
		AZ: []string{"zone-a"}, Env: []string{"prod"}, Cluster: []string{"c1"}, Namespace: []string{"shop"},
	}, []string{"platform", "shop"}, []string{"orders-0"})
	require.True(t, ok)
	assert.Equal(t,
		`last_over_time(kube_pod_spec_volumes_persistentvolumeclaims_info{az="zone-a",env="prod",cluster="c1",namespace="shop",namespace=~"platform|shop",pod="orders-0"}[1m])`,
		sel, "the request namespace matcher is composed ahead of the scope, not replaced")

	meta, ok := RenderClaimBindingsByPod(time.Minute, LabelKeys{}, Selector{}, []string{`shop.a`, "b"}, []string{`web"0`, "z"})
	require.True(t, ok)
	assert.Equal(t,
		`last_over_time(kube_pod_spec_volumes_persistentvolumeclaims_info{namespace=~"b|shop\\.a",pod=~"web\"0|z"}[1m])`,
		meta)
	quoted, ok := RenderClaimBindingsByPod(time.Minute, LabelKeys{}, Selector{}, []string{`shop.a`}, []string{`web"0`})
	require.True(t, ok)
	assert.Equal(t,
		`last_over_time(kube_pod_spec_volumes_persistentvolumeclaims_info{namespace="shop.a",pod="web\"0"}[1m])`,
		quoted, "a single value is an equality, so only string escapes apply")

	_, ok = RenderClaimBindingsByPod(time.Minute, LabelKeys{}, Selector{}, nil, []string{"orders-0"})
	assert.False(t, ok)
	_, ok = RenderClaimBindingsByPod(time.Minute, LabelKeys{}, Selector{}, []string{"shop"}, nil)
	assert.False(t, ok)
	_, ok = RenderClaimBindingsByPod(time.Minute, LabelKeys{}, Selector{}, []string{""}, []string{"orders-0"})
	assert.False(t, ok)
	_, ok = RenderClaimBindingsByPod(time.Minute, LabelKeys{}, Selector{}, []string{"shop"}, []string{""})
	assert.False(t, ok)
}

func TestChunkScope_IsTheQoSChunker(t *testing.T) {
	t.Parallel()
	for _, in := range [][]string{nil, {"a"}, {"aaaa", "bbbb", "cccc", "dddd"}, {"short", "an_extremely_long_name"}} {
		for _, budget := range []int{0, 3, 9, 100} {
			assert.Equal(t, ChunkQoSVolumeScope(in, budget), ChunkScope(in, budget))
		}
	}
}

// Harvest is zone-routed and carries no request matcher, so a full selector
// neither changes a Harvest query string nor costs a chunker any bytes.
func TestHarvestQueries_EmitNoRequestMatcher(t *testing.T) {
	t.Parallel()
	sel := Selector{
		AZ: []string{"zone-a"}, Env: []string{"prod"},
		Cluster: []string{"c1"}, Namespace: []string{"shop"},
	}
	keys := LabelKeys{AZ: "zone", Env: "tier"}
	for q, fam := range queryFamily {
		if fam != FamilyHarvest {
			continue
		}
		assert.Zero(t, RequestMatcherCost(q, keys, sel), "%s", q)
		assert.Equal(t, Render(q, time.Minute, keys, Selector{}), Render(q, time.Minute, keys, sel), "%s", q)
		assert.NotContains(t, Render(q, time.Minute, keys, sel), "zone=", "%s", q)
		assert.NotContains(t, Render(q, time.Minute, keys, sel), "tier=", "%s", q)
	}
}

// numberedValues is n distinct, sorted, short values — few enough bytes that
// any test budget admits them all in one chunk, so only the value bound can
// split them.
func numberedValues(prefix string, n int) []string {
	out := make([]string, n)
	for i := range n {
		out[i] = fmt.Sprintf("%s%04d", prefix, i)
	}
	return out
}

// The upstream resolves an anchored literal alternation by exact value lookup
// only while it holds at most MaxAlternationValues values; past that it
// evaluates the regex against every value of the label. Every literal chunker
// therefore closes a chunk at the bound, whatever the byte budget admits.
func TestChunkScope_BoundsTheValueCount(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		n    int
		want []int
	}{
		{n: 100, want: []int{100}},
		{n: 101, want: []int{100, 1}},
		{n: 250, want: []int{100, 100, 50}},
		{n: 1000, want: []int{100, 100, 100, 100, 100, 100, 100, 100, 100, 100}},
	} {
		in := numberedValues("v", tc.n)
		for _, budget := range []int{0, -1, 1 << 20} {
			for name, chunk := range map[string]func([]string, int) [][]string{
				"ChunkScope":             ChunkScope,
				"ChunkScopeWithOverhead": func(v []string, b int) [][]string { return ChunkScopeWithOverhead(v, b, 3) },
				"ChunkQoSVolumeScope":    ChunkQoSVolumeScope,
			} {
				got := chunk(in, budget)
				sizes := make([]int, len(got))
				var flat []string
				for i, c := range got {
					sizes[i] = len(c)
					flat = append(flat, c...)
				}
				assert.Equal(t, tc.want, sizes, "%s n=%d budget=%d", name, tc.n, budget)
				assert.Equal(t, in, flat, "%s n=%d budget=%d: input order, nothing dropped", name, tc.n, budget)
				assert.Equal(t, got, chunk(in, budget), "%s: a pure function of the input", name)
			}
		}
	}
}

// The bound composes with the byte budget: whichever closes a chunk first wins.
func TestChunkScope_ByteBudgetStillBindsFirst(t *testing.T) {
	t.Parallel()
	in := numberedValues("v", 150) // 5 bytes each, 6 with the separator
	got := ChunkScope(in, 60)      // 10 values per chunk by bytes
	require.Len(t, got, 15)
	for _, c := range got {
		assert.Len(t, c, 10)
	}
}

// MaxAlternationValues mirrors VictoriaMetrics' maxOrValues. Moving it is a
// deliberate edit: above 100 a chunk silently falls back to a label-wide regex
// scan, the regression the bound exists to prevent.
func TestMaxAlternationValues_IsTheUpstreamLookupLimit(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 100, MaxAlternationValues)
}

// A `.*`-prefixed branch never takes the upstream's exact-lookup path, so the
// suffix-token chunker splits on bytes alone and charges the `.*` per token.
func TestChunkSuffixTokenScope(t *testing.T) {
	t.Parallel()

	t.Run("no value bound", func(t *testing.T) {
		in := numberedValues("t", 250)
		got := ChunkSuffixTokenScope(in, 1<<20)
		assert.Equal(t, [][]string{in}, got, "a further split would only multiply the regex evaluation")
	})

	t.Run("charges the branch overhead", func(t *testing.T) {
		// 4 bytes + 2 for `.*` = 6, +1 separator once the chunk is non-empty:
		// two tokens are 13 bytes, a third does not fit.
		in := []string{"aaaa", "bbbb", "cccc"}
		assert.Equal(t, [][]string{{"aaaa", "bbbb"}, {"cccc"}}, ChunkSuffixTokenScope(in, 13))
		assert.Equal(t, [][]string{{"aaaa"}, {"bbbb"}, {"cccc"}}, ChunkSuffixTokenScope(in, 12))
	})

	t.Run("empty", func(t *testing.T) {
		assert.Nil(t, ChunkSuffixTokenScope(nil, 100))
	})
}
