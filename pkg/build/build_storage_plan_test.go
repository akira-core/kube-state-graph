package build

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/cytoscape"
	"github.com/akira-core/kube-state-graph/pkg/graph"
	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// planKSM is one kube-state-metrics / kubelet / ALERTS series of planEstate:
// cluster c1 in zone-a / prod, plus the given label pairs.
func planKSM(pairs ...string) *model.Sample {
	m := model.Metric{"cluster": "c1", "az": "zone-a", "env": "prod"}
	for i := 0; i+1 < len(pairs); i += 2 {
		m[model.LabelName(pairs[i])] = model.LabelValue(pairs[i+1])
	}
	return &model.Sample{Metric: m, Value: 1}
}

// planHarvest is one Harvest series: no Kubernetes cluster, stamped with the
// fixture zone (az / env) an estate that labels Harvest gives it — read for
// zone preference, never matched on; a pair overrides it.
func planHarvest(pairs ...string) *model.Sample {
	m := model.Metric{"az": "zone-a", "env": "prod"}
	for i := 0; i+1 < len(pairs); i += 2 {
		m[model.LabelName(pairs[i])] = model.LabelValue(pairs[i+1])
	}
	return &model.Sample{Metric: m, Value: 1}
}

func withValue(s *model.Sample, v float64) *model.Sample {
	s.Value = model.SampleValue(v)
	return s
}

// planEstate carries every family either read plan issues, including the
// shapes the storage plan must not be fooled by: a pod root that mounts no
// claim (shop/web-0), a claimless pod sharing a mounting pod's name in another
// namespace (platform/orders-0), a pod that mounts nothing (shop/api-0), a
// claim no FlexVol backs (platform/cache-data), a Service with an endpoint
// slice, and container info on every pod.
//
// It also carries every controller kind the by-reference controller wave must
// resolve identically to an unrestricted read: a DaemonSet-owned pod
// (shop/daemon-0), a bare ReplicaSet-owned pod with NO kube_replicaset_owner
// row at all (shop/rs-bare-0), a Job-owned pod whose Job carries its own
// tracking-id (shop/job-annotated-0), a Job-owned pod resolved through its
// CronJob because the Job itself carries none (shop/job-cronjob-0, via
// kube_job_owner to CronJob "nightly"), a pod with no controller owner at all
// (shop/ownerless-0), an unscheduled pod with no `node` label
// (shop/unscheduled-0), a third Kubernetes node no pod is scheduled on
// (worker-3, for a `node=` root with no mounting pod), and a StatefulSet named
// "orders" in `platform` — the same name as the `shop` StatefulSet, carrying a
// DIFFERENT tracking-id and owning no pod at all — to prove a same-named
// controller in another namespace is inert noise.
//
// The instance labels disagree with the annotations on purpose, so a read that
// looks at only one source draws a different body: StatefulSet platform/redis
// is "redis-label" (annotated "platform-redis"), Deployment shop/api is
// "api-label" (not annotated), Deployment shop/foreign is "beta" (annotated
// "ledger", so only the label finds it) and StatefulSet shop/beta-db is "gamma"
// (annotated "beta", so it is recovered and then dropped).
func planEstate() map[promql.Query]model.Vector {
	type pod struct{ ns, name, uid, node, ownerKind, owner string }
	pods := []pod{
		{"shop", "orders-0", "uid-o0", "worker-1", "StatefulSet", "orders"},
		{"shop", "orders-1", "uid-o1", "worker-2", "StatefulSet", "orders"},
		{"shop", "web-0", "uid-w0", "worker-1", "ReplicaSet", "web-7d9"},
		{"shop", "api-0", "uid-a0", "worker-2", "ReplicaSet", "api-5f6"},
		{"platform", "orders-0", "uid-p0", "worker-2", "ReplicaSet", "orders-6c4"},
		{"platform", "redis-0", "uid-r0", "worker-1", "StatefulSet", "redis"},
		{"platform", "cache-0", "uid-c0", "worker-2", "StatefulSet", "cache"},
		{"shop", "daemon-0", "uid-d0", "worker-1", "DaemonSet", "logger"},
		{"shop", "rs-bare-0", "uid-rb0", "worker-2", "ReplicaSet", "rs-bare-x1"},
		{"shop", "job-annotated-0", "uid-ja0", "worker-1", "Job", "batch-1"},
		{"shop", "job-cronjob-0", "uid-jc0", "worker-2", "Job", "nightly-28901"},
		{"shop", "ownerless-0", "uid-oe0", "worker-1", "", ""},
		{"shop", "unscheduled-0", "uid-us0", "", "StatefulSet", "orders"},
		// Application root `beta`. Claimless pods are invisible to a storage
		// read that does not recover them; mounting pods exercise the narrowed
		// binding scope (own annotation, RWX split, inheritance).
		{"shop", "beta-web-abc", "uid-bw", "worker-1", "ReplicaSet", "beta-web-7d9f"},
		{"shop", "beta-nightly-x", "uid-bn", "worker-2", "Job", "beta-nightly-28901"},
		{"shop", "beta-db-0", "uid-bd", "worker-1", "StatefulSet", "beta-db"},
		{"shop", "two-id-0", "uid-ti", "worker-1", "StatefulSet", "two-id"},
		{"shop", "foreign-0", "uid-fo", "worker-1", "ReplicaSet", "foreign-rs"},
		{"shop", "beta-rwx-0", "uid-br", "worker-1", "StatefulSet", "beta-rwx"},
		{"shop", "alpha-share-0", "uid-as", "worker-2", "StatefulSet", "alpha-share"},
		{"shop", "beta-inh-0", "uid-bi", "worker-1", "StatefulSet", "beta-inh"},
		{"shop", "zeta-0", "uid-ze", "worker-2", "StatefulSet", "zeta"},
	}
	podInfo := make(model.Vector, 0, len(pods))
	podOwner := make(model.Vector, 0, len(pods))
	containers := make(model.Vector, 0, len(pods))
	for _, p := range pods {
		podInfo = append(podInfo, planKSM("namespace", p.ns, "pod", p.name, "uid", p.uid, "node", p.node))
		if p.ownerKind != "" {
			podOwner = append(podOwner, planKSM("namespace", p.ns, "pod", p.name,
				"owner_kind", p.ownerKind, "owner_name", p.owner, "owner_is_controller", "true"))
		}
		containers = append(containers, withValue(planKSM("namespace", p.ns, "pod", p.name, "uid", p.uid,
			"container", "app", "image", "reg/"+p.name+":1"), 100))
	}
	const tracking = "annotation_argocd_argoproj_io_tracking_id"
	return bothApps(map[promql.Query]model.Vector{
		promql.QPodInfo:          podInfo,
		promql.QPodOwner:         podOwner,
		promql.QPodContainerInfo: containers,
		promql.QReplicaSetOwner: {
			planKSM("namespace", "shop", "replicaset", "web-7d9", "owner_kind", "Deployment", "owner_name", "web"),
			planKSM("namespace", "shop", "replicaset", "api-5f6", "owner_kind", "Deployment", "owner_name", "api"),
			planKSM("namespace", "platform", "replicaset", "orders-6c4", "owner_kind", "Deployment", "owner_name", "orders"),
			planKSM("namespace", "shop", "replicaset", "beta-web-7d9f", "owner_kind", "Deployment", "owner_name", "beta-web"),
			planKSM("namespace", "shop", "replicaset", "foreign-rs", "owner_kind", "Deployment", "owner_name", "foreign"),
			// rs-bare-x1 deliberately has NO row here: a bare ReplicaSet with no
			// Deployment owner of its own.
		},
		promql.QStatefulSetAnnotations: {
			planKSM("namespace", "shop", "statefulset", "orders", tracking, "shop-orders:apps/StatefulSet:shop/orders"),
			planKSM("namespace", "platform", "statefulset", "redis", tracking, "platform-redis:apps/StatefulSet:platform/redis"),
			// Noise: same name as the shop StatefulSet, different namespace,
			// different tracking-id, owns no pod at all.
			planKSM("namespace", "platform", "statefulset", "orders", tracking, "cross-ns-orders:apps/StatefulSet:platform/orders"),
			planKSM("namespace", "shop", "statefulset", "beta-db", tracking, "beta:apps/StatefulSet:shop/beta-db"),
			planKSM("namespace", "shop", "statefulset", "two-id", tracking, "alpha:apps/StatefulSet:shop/two-id"),
			planKSM("namespace", "shop", "statefulset", "two-id", tracking, "beta:apps/StatefulSet:shop/two-id"),
			planKSM("namespace", "shop", "statefulset", "beta-rwx", tracking, "beta:apps/StatefulSet:shop/beta-rwx"),
			planKSM("namespace", "shop", "statefulset", "alpha-share", tracking, "alpha:apps/StatefulSet:shop/alpha-share"),
			planKSM("namespace", "shop", "statefulset", "beta-inh", tracking, "beta:apps/StatefulSet:shop/beta-inh"),
			planKSM("namespace", "shop", "statefulset", "zeta", tracking, "zeta:apps/StatefulSet:shop/zeta"),
		},
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", tracking, "storefront:apps/Deployment:shop/web"),
			planKSM("namespace", "shop", "deployment", "beta-web", tracking, "beta:apps/Deployment:shop/beta-web"),
			planKSM("namespace", "shop", "deployment", "foreign", tracking, "ledger:apps/Deployment:shop/foreign"),
		},
		promql.QDeploymentLabels: {
			planKSM("namespace", "shop", "deployment", "api", promql.InstanceLabel, "api-label"),
			planKSM("namespace", "shop", "deployment", "foreign", promql.InstanceLabel, "beta"),
		},
		promql.QStatefulSetLabels: {
			planKSM("namespace", "platform", "statefulset", "redis", promql.InstanceLabel, "redis-label"),
			planKSM("namespace", "shop", "statefulset", "beta-db", promql.InstanceLabel, "gamma"),
		},
		promql.QCronJobLabels: {
			planKSM("namespace", "shop", "cronjob", "nightly", promql.InstanceLabel, "reports"),
			planKSM("namespace", "shop", "cronjob", "beta-nightly", promql.InstanceLabel, "beta"),
		},
		promql.QDaemonSetAnnotations: {
			planKSM("namespace", "shop", "daemonset", "logger", tracking, "observability:apps/DaemonSet:shop/logger"),
		},
		promql.QJobAnnotations: {
			planKSM("namespace", "shop", "job_name", "batch-1", tracking, "batch-app:batch/Job:shop/batch-1"),
		},
		promql.QJobOwner: {
			planKSM("namespace", "shop", "job_name", "nightly-28901",
				"owner_kind", "CronJob", "owner_name", "nightly", "owner_is_controller", "true"),
			planKSM("namespace", "shop", "job_name", "beta-nightly-28901",
				"owner_kind", "CronJob", "owner_name", "beta-nightly", "owner_is_controller", "true"),
		},
		promql.QCronJobAnnotations: {
			planKSM("namespace", "shop", "cronjob", "nightly", tracking, "reports:batch/CronJob:shop/nightly"),
			planKSM("namespace", "shop", "cronjob", "beta-nightly", tracking, "beta:batch/CronJob:shop/beta-nightly"),
		},
		promql.QNodeInfo: {planKSM("node", "worker-1"), planKSM("node", "worker-2"), planKSM("node", "worker-3")},
		promql.QNodeAddresses: {
			planKSM("node", "worker-1", "type", "InternalIP", "address", "192.168.0.1"),
			planKSM("node", "worker-2", "type", "InternalIP", "address", "192.168.0.2"),
			planKSM("node", "worker-3", "type", "InternalIP", "address", "192.168.0.3"),
		},
		promql.QNodeStatusCondition: {
			planKSM("node", "worker-1", "condition", "Ready", "status", "true"),
			planKSM("node", "worker-2", "condition", "Ready", "status", "true"),
			planKSM("node", "worker-3", "condition", "Ready", "status", "true"),
		},
		promql.QPVCBindings: {
			planKSM("namespace", "shop", "pod", "orders-0", "persistentvolumeclaim", "orders-data", "volume", "data"),
			planKSM("namespace", "shop", "pod", "orders-1", "persistentvolumeclaim", "orders-data", "volume", "data"),
			planKSM("namespace", "platform", "pod", "redis-0", "persistentvolumeclaim", "redis-data", "volume", "data"),
			planKSM("namespace", "platform", "pod", "cache-0", "persistentvolumeclaim", "cache-data", "volume", "data"),
			planKSM("namespace", "shop", "pod", "beta-db-0", "persistentvolumeclaim", "beta-db-data", "volume", "data"),
			planKSM("namespace", "shop", "pod", "foreign-0", "persistentvolumeclaim", "foreign-data", "volume", "data"),
			planKSM("namespace", "shop", "pod", "beta-rwx-0", "persistentvolumeclaim", "shared-beta", "volume", "data"),
			planKSM("namespace", "shop", "pod", "alpha-share-0", "persistentvolumeclaim", "shared-beta", "volume", "data"),
			planKSM("namespace", "shop", "pod", "beta-inh-0", "persistentvolumeclaim", "inherit-beta", "volume", "data"),
			planKSM("namespace", "shop", "pod", "zeta-0", "persistentvolumeclaim", "inherit-beta", "volume", "data"),
		},
		promql.QPVCAnnotations: {
			planKSM("namespace", "shop", "persistentvolumeclaim", "foreign-data", tracking, "beta:apps/PersistentVolumeClaim:shop/foreign-data"),
		},
		promql.QPVCInfo: {
			planKSM("namespace", "shop", "persistentvolumeclaim", "orders-data", "volumename", "pvc-orders", "storageclass", "netapp-nas"),
			planKSM("namespace", "platform", "persistentvolumeclaim", "redis-data", "volumename", "pvc-redis", "storageclass", "netapp-nas"),
			planKSM("namespace", "platform", "persistentvolumeclaim", "cache-data", "volumename", "pvc-cache", "storageclass", "standard"),
			planKSM("namespace", "shop", "persistentvolumeclaim", "beta-db-data", "volumename", "pvc-betadb", "storageclass", "netapp-nas"),
			planKSM("namespace", "shop", "persistentvolumeclaim", "foreign-data", "volumename", "pvc-foreign", "storageclass", "netapp-nas"),
			planKSM("namespace", "shop", "persistentvolumeclaim", "shared-beta", "volumename", "pvc-sharedbeta", "storageclass", "netapp-nas"),
			planKSM("namespace", "shop", "persistentvolumeclaim", "inherit-beta", "volumename", "pvc-inheritbeta", "storageclass", "netapp-nas"),
		},
		promql.QServiceInfo: {planKSM("namespace", "shop", "service", "orders", "cluster_ip", "10.96.0.10")},
		promql.QEndpointSliceEndpoints: {planKSM("namespace", "shop", "endpointslice", "orders-x1",
			"address", "10.1.0.1", "targetref_kind", "Pod", "targetref_name", "orders-0", "targetref_namespace", "shop")},
		promql.QEndpointSliceLabels: {planKSM("namespace", "shop", "endpointslice", "orders-x1",
			"label_kubernetes_io_service_name", "orders")},
		promql.QServiceAnnotations: {planKSM("namespace", "shop", "service", "orders", tracking, "shop-orders:/Service:shop/orders")},
		promql.QKubeletVolumeUsedBytes: {
			withValue(planKSM("namespace", "shop", "persistentvolumeclaim", "orders-data"), 4096),
		},
		promql.QKubeletVolumeCapacityBytes: {
			withValue(planKSM("namespace", "shop", "persistentvolumeclaim", "orders-data"), 8192),
		},
		promql.QVolumeLabels: {
			planHarvest("cluster", "ontap-prod", "node", "ontap-prod-01", "aggr", "aggr1", "svm", "svm_shop", "volume", "trident_pvc_orders"),
			planHarvest("cluster", "ontap-prod", "node", "ontap-prod-02", "aggr", "aggr2", "svm", "svm_platform", "volume", "trident_pvc_redis"),
			planHarvest("cluster", "ontap-prod", "node", "ontap-prod-01", "aggr", "aggr1", "svm", "svm_shop", "volume", "trident_pvc_betadb"),
			planHarvest("cluster", "ontap-prod", "node", "ontap-prod-01", "aggr", "aggr1", "svm", "svm_shop", "volume", "trident_pvc_foreign"),
			planHarvest("cluster", "ontap-prod", "node", "ontap-prod-01", "aggr", "aggr1", "svm", "svm_shop", "volume", "trident_pvc_sharedbeta"),
			planHarvest("cluster", "ontap-prod", "node", "ontap-prod-02", "aggr", "aggr2", "svm", "svm_shop", "volume", "trident_pvc_inheritbeta"),
		},
		promql.QQoSReadOps: {
			withValue(planHarvest("cluster", "ontap-prod", "svm", "svm_shop", "volume", "trident_pvc_orders"), 300),
			withValue(planHarvest("cluster", "ontap-prod", "svm", "svm_shop", "volume", "trident_pvc_sharedbeta"), 200),
			withValue(planHarvest("cluster", "ontap-prod", "svm", "svm_shop", "volume", "trident_pvc_inheritbeta"), 80),
		},
		promql.QAggrStatus: {
			planHarvest("cluster", "ontap-prod", "node", "ontap-prod-01", "aggr", "aggr1"),
			planHarvest("cluster", "ontap-prod", "node", "ontap-prod-02", "aggr", "aggr2"),
		},
		promql.QNetAppNodeStatus: {
			planHarvest("cluster", "ontap-prod", "node", "ontap-prod-01"),
			planHarvest("cluster", "ontap-prod", "node", "ontap-prod-02"),
		},
		promql.QAlerts: {
			planKSM("alertname", "PodWarning", "alertstate", "firing", "severity", "warning",
				"namespace", "shop", "pod", "orders-0"),
			planHarvest("alertname", "AggrFilling", "alertstate", "firing", "severity", "warning",
				"cluster", "ontap-prod", "aggr", "aggr1", "az", "zone-a", "env", "prod"),
		},
	})
}

func planBodyJSON(t *testing.T, body cytoscape.Body) string {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	return string(raw)
}

// stripContainers removes the ONE attribute the storage plan is allowed to
// change: data.containers, which the storage body no longer carries.
func stripContainers(body *cytoscape.Body) (stripped int) {
	for i := range body.Elements.Nodes {
		if len(body.Elements.Nodes[i].Data.Containers) > 0 {
			stripped++
		}
		body.Elements.Nodes[i].Data.Containers = nil
	}
	return stripped
}

// TestBuildStorage_PlanIsOutputPreserving pins the storage read plan's whole
// claim: skipping the five families the body cannot carry and reading pods by
// reference changes what is fetched, never what is drawn — except that no pod
// carries data.containers. Each root shape is built once through the full
// /v1/graph read and once through the storage plan, over a fake that applies
// every rendered matcher the way the upstream would.
func TestBuildStorage_PlanIsOutputPreserving(t *testing.T) {
	cases := map[string]struct {
		namespaces []string
		labelOnly  bool // the root names an Application only the label source knows
		scope      func() (graph.StorageScope, error)
	}{
		"claimless pod root": {scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootPod, []string{"shop/web-0"})
		}},
		"mounting pod root": {scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootPod, []string{"shop/orders-0"})
		}},
		"pod roots in two namespaces": {scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootPod, []string{"shop/orders-0", "platform/redis-0"})
		}},
		"aggregate root": {scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootAggr, []string{"aggr1"})
		}},
		"roots on both sides": {scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootAggr, []string{"aggr1"})
		}},
		"kubernetes node root": {scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootNode, []string{"worker-2"})
		}},
		"kubernetes node root with no mounting pod": {scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootNode, []string{"worker-3"})
		}},
		"daemonset-owned pod root": {scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootPod, []string{"shop/daemon-0"})
		}},
		"bare replicaset-owned pod root": {scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootPod, []string{"shop/rs-bare-0"})
		}},
		"job with its own annotation, pod root": {scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootPod, []string{"shop/job-annotated-0"})
		}},
		"job resolved through its cronjob, pod root": {scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootPod, []string{"shop/job-cronjob-0"})
		}},
		"ownerless pod root": {scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootPod, []string{"shop/ownerless-0"})
		}},
		"unscheduled pod root": {scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootPod, []string{"shop/unscheduled-0"})
		}},
		"namespace filter": {namespaces: []string{"shop"}, scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, []string{"shop"}, graph.StorageRootPod, []string{"shop/orders-0"})
		}},
		"application root": {scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootApplication, []string{"beta"})
		}},
		"application root named by a label over an annotation": {labelOnly: true, scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootApplication, []string{"redis-label"})
		}},
		"application root named by a label alone": {labelOnly: true, scope: func() (graph.StorageScope, error) {
			return graph.NewStorageScope(nil, nil, graph.StorageRootApplication, []string{"api-label"})
		}},
	}
	forEachSource(t, func(t *testing.T, source ApplicationSource) {
		for name, tc := range cases {
			if tc.labelOnly && source != ApplicationSourceLabel {
				continue
			}
			t.Run(name, func(t *testing.T) {
				scope, err := tc.scope()
				require.NoError(t, err)
				sel := promql.Selector{AZ: []string{"zone-a"}, Env: []string{"prod"}, Namespace: tc.namespaces}
				end := time.Unix(1, 0).UTC()

				fullQ := promqlfake.New(planEstate())
				full, err := New(fullQ, Options{ApplicationSource: source}, nil, nil).buildStorage(t.Context(), time.Minute, end, sel, fullPlan)
				require.NoError(t, err)
				scopedQ := promqlfake.New(planEstate())
				scoped, err := New(scopedQ, Options{ApplicationSource: source}, nil, nil).BuildStorage(t.Context(), time.Minute, end, sel, scope.Roots)
				require.NoError(t, err)

				fullBody := cytoscape.Serialise(full, graph.ProjectStorage(full, scope))
				scopedBody := cytoscape.Serialise(scoped, graph.ProjectStorage(scoped, scope))
				require.NotEmpty(t, scopedBody.Elements.Nodes, "a vacuous body would prove nothing")

				// Positive control: the full read DOES carry containers, so the strip
				// below is load-bearing and equality after it proves containers are
				// the only difference.
				if stripContainers(&fullBody) == 0 {
					assert.NotEqual(t, "no root", name, "the full read must resolve containers for drawn pods")
				}
				assert.JSONEq(t, planBodyJSON(t, fullBody), planBodyJSON(t, scopedBody))

				// And the storage read really is narrower.
				assert.Empty(t, scopedQ.QueriesFor(promql.QPodContainerInfo))
				assert.Empty(t, scopedQ.QueriesFor(promql.QServiceInfo))
				assert.NotEmpty(t, fullQ.QueriesFor(promql.QPodContainerInfo))
			})
		}
	})
}

// A pod name is unique per namespace only. The pod read is keyed by
// (namespace, pod), so a claimless pod sharing a mounting pod's name in another
// namespace is never read, and the body is the one an unrestricted read draws.
func TestBuildStorage_CrossNamespaceNameCollisionIsHarmless(t *testing.T) {
	const (
		ident    = "zone-a-prod-c1"
		collider = ident + "/uid-p0" // platform/orders-0, claimless
		mounter  = ident + "/uid-o0" // shop/orders-0, mounts shop/orders-data
		bystand  = ident + "/uid-a0" // shop/api-0, claimless, named by nothing
	)
	sel := promql.Selector{AZ: []string{"zone-a"}, Env: []string{"prod"}}
	roots := graph.StorageRoots{Kind: graph.StorageRootAggr, Names: []string{"aggr1"}}
	g, err := New(promqlfake.New(planEstate()), Options{}, nil, nil).
		BuildStorage(t.Context(), time.Minute, time.Unix(1, 0).UTC(), sel, roots)
	require.NoError(t, err)

	assert.NotContains(t, g.NodesByID, collider, "a same-named pod in another namespace is not read")
	assert.NotContains(t, g.NodesByID, bystand, "a pod no binding and no root names is never read")

	body := cytoscape.Serialise(g, graph.ProjectStorage(g, graph.StorageScope{Roots: roots}))
	drawn := map[string]bool{}
	for _, n := range body.Elements.Nodes {
		drawn[n.Data.ID] = true
	}
	assert.True(t, drawn[mounter], "the mounting pod is drawn")
	assert.False(t, drawn[collider], "the collider lies on no path and is not a root")
}

// An over-admitted pod — stage 1 matched a value the forward resolver
// does not pick — is loaded and then dropped. The body matches an estate
// whose controller carries only the winning value.
func TestBuildStorage_OverAdmittedPodIsDropped(t *testing.T) {
	forEachSource(t, testBuildStorage_OverAdmittedPodIsDropped)
}

func testBuildStorage_OverAdmittedPodIsDropped(t *testing.T, source ApplicationSource) {
	scope, err := graph.NewStorageScope(nil, nil, graph.StorageRootApplication, []string{"beta"})
	require.NoError(t, err)
	sel := promql.Selector{AZ: []string{"zone-a"}, Env: []string{"prod"}}
	end := time.Unix(1, 0).UTC()

	over := promqlfake.New(planEstate())
	overG, err := New(over, Options{ApplicationSource: source}, nil, nil).BuildStorage(t.Context(), time.Minute, end, sel, scope.Roots)
	require.NoError(t, err)

	loaded := false
	for _, chunk := range over.ScopeValues(promql.QPodInfo, "pod") {
		if slices.Contains(chunk, "two-id-0") {
			loaded = true
		}
	}
	assert.True(t, loaded, "kube_pod_info is restricted to the over-admitted pod's name")

	onlyAlpha := planEstate()
	fams := source.families()
	statefulSets := appQuery(source, "StatefulSet")
	kept := slices.DeleteFunc(slices.Clone(onlyAlpha[statefulSets]), func(s *model.Sample) bool {
		return s.Metric["statefulset"] == "two-id" && fams.application(s.Metric) == "beta"
	})
	require.Len(t, kept, len(onlyAlpha[statefulSets])-1)
	onlyAlpha[statefulSets] = kept
	alphaG, err := New(promqlfake.New(bothApps(onlyAlpha)), Options{ApplicationSource: source}, nil, nil).BuildStorage(t.Context(), time.Minute, end, sel, scope.Roots)
	require.NoError(t, err)

	overBody := cytoscape.Serialise(overG, graph.ProjectStorage(overG, scope))
	alphaBody := cytoscape.Serialise(alphaG, graph.ProjectStorage(alphaG, scope))
	assert.JSONEq(t, planBodyJSON(t, alphaBody), planBodyJSON(t, overBody))
	for _, n := range overBody.Elements.Nodes {
		assert.NotEqual(t, "zone-a-prod-c1/uid-ti", n.Data.ID)
	}
}

// An over-admitted claim — recovered by a value that is not the one it resolves
// to — is read again by name, resolves its smallest value, and is not drawn.
func TestBuildStorage_OverAdmittedClaimIsDropped(t *testing.T) {
	forEachSource(t, testBuildStorage_OverAdmittedClaimIsDropped)
}

func testBuildStorage_OverAdmittedClaimIsDropped(t *testing.T, source ApplicationSource) {
	claimQuery := appQuery(source, "PersistentVolumeClaim")
	fx := map[promql.Query]model.Vector{
		promql.QPVCBindings: {planKSM("namespace", "shop", "pod", "led-0", "persistentvolumeclaim", "data", "volume", "data")},
		promql.QPVCInfo:     {planKSM("namespace", "shop", "persistentvolumeclaim", "data", "volumename", "pvc-data")},
		promql.QPodInfo:     {planKSM("namespace", "shop", "pod", "led-0", "uid", "uid-led", "node", "worker-1")},
		promql.QPodOwner: {planKSM("namespace", "shop", "pod", "led-0",
			"owner_kind", "StatefulSet", "owner_name", "led", "owner_is_controller", "true")},
		appQuery(source, "StatefulSet"): {ctrlAppKSM(source, "statefulset", "led", "ledger")},
		claimQuery: {
			ctrlAppKSM(source, "persistentvolumeclaim", "data", "alpha"),
			ctrlAppKSM(source, "persistentvolumeclaim", "data", "beta"),
		},
		promql.QVolumeLabels: {
			planHarvest("cluster", "ontap-prod", "node", "ontap-prod-01", "aggr", "aggr1", "svm", "svm_shop", "volume", "trident_pvc_data"),
		},
	}
	body := func(app string) (*graph.Graph, cytoscape.Body, *promqlfake.Querier) {
		scope := vlrScope(t, graph.StorageRootApplication, []string{app})
		q := promqlfake.New(fx)
		g, err := New(q, Options{ApplicationSource: source}, nil, nil).
			BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
		require.NoError(t, err)
		return g, cytoscape.Serialise(g, graph.ProjectStorage(g, scope)), q
	}

	g, dropped, q := body("beta")
	claim, ok := g.NodesByID["zone-a-prod-c1/shop/data"]
	require.True(t, ok, "the claim is tracked")
	assert.Equal(t, "alpha", claim.Application())
	assert.Contains(t, q.ScopeValues(claimQuery, promql.ClaimLabel), []string{"data"}, "read by name")
	assert.Empty(t, dropped.Elements.Nodes)

	_, drawn, _ := body("alpha")
	assert.NotEmpty(t, drawn.Elements.Nodes, "positive control")
}

// Stage 1's series and the by-reference read of the same family add under one
// tally key. A family only the recovery issued is present even at zero.
func TestBuildStorage_RecoveryTalliedUnderFamilyName(t *testing.T) {
	forEachSource(t, testBuildStorage_RecoveryTalliedUnderFamilyName)
}

func testBuildStorage_RecoveryTalliedUnderFamilyName(t *testing.T, source ApplicationSource) {
	const tracking = trackingLabel
	f := promqlfake.New(bothApps(map[promql.Query]model.Vector{
		promql.QDeploymentAnnotations: {
			planKSM("namespace", "shop", "deployment", "web", tracking, "checkout:b"),
			planKSM("namespace", "shop", "deployment", "web", tracking, "checkout:a"),
			planKSM("namespace", "shop", "deployment", "web", tracking, "aaa:apps/Deployment:shop/web"),
		},
		promql.QReplicaSetOwner: {
			planKSM("namespace", "shop", "replicaset", "web-7d9f", "owner_kind", "Deployment", "owner_name", "web"),
		},
		promql.QPodOwner: {
			planKSM("namespace", "shop", "pod", "web-7d9f-abc", "owner_kind", "ReplicaSet", "owner_name", "web-7d9f", "owner_is_controller", "true"),
		},
		promql.QPodInfo: {
			planKSM("namespace", "shop", "pod", "web-7d9f-abc", "uid", "uid-web", "node", "n1"),
		},
	}))
	roots := graph.StorageRoots{Kind: graph.StorageRootApplication, Names: []string{"checkout"}}
	tp, err := readTopology(t.Context(), f, time.Minute, time.Unix(1, 0).UTC(), Options{ApplicationSource: source}, promql.Selector{}, storagePlan(roots))
	require.NoError(t, err)
	assert.Equal(t, 5, tp.RawSeriesCount[string(appQuery(source, "Deployment"))], "stage-1 2 + by-reference 3")
	n, ok := tp.RawSeriesCount[string(appQuery(source, "DaemonSet"))]
	assert.True(t, ok, "a family only the recovery issued is present")
	assert.Zero(t, n)
}

// storageUnrestrictedLegs are the families the storage plan's first wave issues
// under EVERY shape, eighteen under one Application source: the claim families (the
// scope root plus the three that co-move with it), the Harvest inventory, and
// ALERTS. Every other first-wave family the fullPlan issues (kube_pod_info,
// kube_pod_owner, the four kube_node_* families, the controller-owner and
// controller Application families) moved to a by-reference wave and is present
// here iff this build's pods, nodes or controllers named it.
var storageUnrestrictedLegs = []promql.Query{
	promql.QPVCBindings, promql.QPVCInfo, promql.QVolumeLabels, promql.QPVCAnnotations, promql.QPVCLabels,
	promql.QQoSPolicyFixedMaxIOPS, promql.QQoSPolicyFixedMaxMBps,
	promql.QAggrStatus, promql.QAggrSpaceUsed, promql.QAggrSpaceTotal,
	promql.QNetAppNodeStatus, promql.QNetAppNodeLabels, promql.QNetAppNodeCPUBusy,
	promql.QNetAppNodeTotalOps, promql.QNetAppNodeTotalLatency, promql.QNetAppNodeTotalData,
	promql.QAlerts, promql.QKubeletVolumeUsedBytes, promql.QKubeletVolumeCapacityBytes,
}

// The storage plan's fan-out is 18 first-wave legs plus a per-build addition
// for each by-reference family a loaded pod, node or owner actually named.
// Every case pins the EXACT set of families issued, not just
// a count, so a family added to the wrong wave — or omitted from one it
// belongs in — fails here even when the total happens to match.
func TestBuildStorage_FanOutLegCount(t *testing.T) { forEachSource(t, testBuildStorage_FanOutLegCount) }

func testBuildStorage_FanOutLegCount(t *testing.T, source ApplicationSource) {
	require.Len(t, readUnder(source, storageUnrestrictedLegs), 18, "the fixed first wave")

	binding := func(ns, pod string) model.Vector {
		return sampleVec(model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": model.LabelValue(ns), "pod": model.LabelValue(pod), "persistentvolumeclaim": "data-" + model.LabelValue(pod),
		}})
	}
	podInfo := func(ns, pod, node string) model.Vector {
		return sampleVec(model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": model.LabelValue(ns), "pod": model.LabelValue(pod), "uid": "u-" + model.LabelValue(pod), "node": model.LabelValue(node),
		}})
	}
	owner := func(ns, pod, kind, name string) model.Vector {
		return sampleVec(model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": model.LabelValue(ns), "pod": model.LabelValue(pod),
			"owner_kind": model.LabelValue(kind), "owner_name": model.LabelValue(name), "owner_is_controller": "true",
		}})
	}
	merge := func(vs ...model.Vector) model.Vector {
		var out model.Vector
		for _, v := range vs {
			out = append(out, v...)
		}
		return out
	}
	claimInfo := sampleVec(model.Sample{Metric: model.Metric{
		"cluster": "c", "namespace": "db", "persistentvolumeclaim": "data-db-0", "volumename": "pvc-9f3a",
	}})
	volume := sampleVec(model.Sample{Metric: model.Metric{
		"volume": "trident_pvc_9f3a", "cluster": "ontap-prod", "node": "ontap-prod-01", "aggr": "aggr1", "svm": "svm0",
	}})

	cases := []struct {
		name        string
		fixtures    map[promql.Query]model.Vector
		roots       graph.StorageRoots
		byReference []promql.Query // by-reference families this build must issue
		skip        []promql.Query // unrestricted legs this root no longer issues zone-wide
		matchVolume bool           // also load a claim that matches a FlexVol: +6 QoS legs
		want        int
		// tracked roots issue ALERTS plus byReference only. An empty root keeps
		// the zone-wide inventory: that case is not a storage request the
		// parser accepts, and it pins the plan's skip set.
		tracked bool
	}{
		{"empty scope, no roots", nil, graph.StorageRoots{}, nil, nil, false, 18, false},
		{"node root alone, no mounting pod", nil,
			graph.StorageRoots{Kind: graph.StorageRootNode, Names: []string{"n9"}},
			slices.Concat(promql.NodeScopedQueries, []promql.Query{promql.QPodInfo}),
			nil, false, 6, true},
		{"one statefulset-owned scheduled pod", map[promql.Query]model.Vector{
			promql.QPVCBindings: binding("db", "db-0"),
			promql.QPodInfo:     podInfo("db", "db-0", "n1"),
			promql.QPodOwner:    owner("db", "db-0", "StatefulSet", "orders"),
		}, graph.StorageRoots{},
			slices.Concat(promql.PodScopedQueries, promql.NodeScopedQueries, []promql.Query{appQuery(source, "StatefulSet")}),
			nil, false, 25, false},
		{"one deployment-owned pod via replicaset", map[promql.Query]model.Vector{
			promql.QPVCBindings: binding("db", "db-0"),
			promql.QPodInfo:     podInfo("db", "db-0", "n1"),
			promql.QPodOwner:    owner("db", "db-0", "ReplicaSet", "web-7d9"),
			promql.QReplicaSetOwner: sampleVec(model.Sample{Metric: model.Metric{
				"cluster": "c", "namespace": "db", "replicaset": "web-7d9", "owner_kind": "Deployment", "owner_name": "web",
			}}),
		}, graph.StorageRoots{},
			slices.Concat(promql.PodScopedQueries, promql.NodeScopedQueries,
				[]promql.Query{promql.QReplicaSetOwner, appQuery(source, "ReplicaSet"), appQuery(source, "Deployment")}),
			nil, false, 27, false},
		{"one cronjob-owned pod via job", map[promql.Query]model.Vector{
			promql.QPVCBindings: binding("db", "db-0"),
			promql.QPodInfo:     podInfo("db", "db-0", "n1"),
			promql.QPodOwner:    owner("db", "db-0", "Job", "nightly-28901"),
			promql.QJobOwner: sampleVec(model.Sample{Metric: model.Metric{
				"cluster": "c", "namespace": "db", "job_name": "nightly-28901",
				"owner_kind": "CronJob", "owner_name": "nightly", "owner_is_controller": "true",
			}}),
		}, graph.StorageRoots{},
			slices.Concat(promql.PodScopedQueries, promql.NodeScopedQueries,
				[]promql.Query{promql.QJobOwner, appQuery(source, "Job"), appQuery(source, "CronJob")}),
			nil, false, 27, false},
		{"every controller kind present", map[promql.Query]model.Vector{
			promql.QPVCBindings: merge(binding("db", "sts-0"), binding("db", "ds-0"), binding("db", "dep-0"),
				binding("db", "rs-0"), binding("db", "job-0"), binding("db", "cj-0")),
			promql.QPodInfo: merge(podInfo("db", "sts-0", "n1"), podInfo("db", "ds-0", "n1"), podInfo("db", "dep-0", "n1"),
				podInfo("db", "rs-0", "n1"), podInfo("db", "job-0", "n1"), podInfo("db", "cj-0", "n1")),
			promql.QPodOwner: merge(
				owner("db", "sts-0", "StatefulSet", "orders"),
				owner("db", "ds-0", "DaemonSet", "logger"),
				owner("db", "dep-0", "ReplicaSet", "web-7d9"),
				owner("db", "rs-0", "ReplicaSet", "rs-bare"),
				owner("db", "job-0", "Job", "batch-1"),
				owner("db", "cj-0", "Job", "nightly-28901"),
			),
			promql.QReplicaSetOwner: sampleVec(model.Sample{Metric: model.Metric{
				"cluster": "c", "namespace": "db", "replicaset": "web-7d9", "owner_kind": "Deployment", "owner_name": "web",
			}}),
			promql.QJobOwner: sampleVec(model.Sample{Metric: model.Metric{
				"cluster": "c", "namespace": "db", "job_name": "nightly-28901",
				"owner_kind": "CronJob", "owner_name": "nightly", "owner_is_controller": "true",
			}}),
		}, graph.StorageRoots{},
			slices.Concat(promql.PodScopedQueries, promql.NodeScopedQueries, promql.ControllerScopedQueries),
			nil, false, 32, false},
		{"every controller kind present, and a matched volume", nil /* filled below */, graph.StorageRoots{},
			slices.Concat(promql.PodScopedQueries, promql.NodeScopedQueries, promql.ControllerScopedQueries),
			nil, true, 38, false},
	}
	// The last case reuses the richest fixture with the volume join added.
	cases[len(cases)-1].fixtures = merge2(cases[5].fixtures, map[promql.Query]model.Vector{
		promql.QPVCInfo: claimInfo, promql.QVolumeLabels: volume,
	})

	// Every row also runs with io_delta on. The delta reads reuse the family
	// names, so the distinct-family pin is unchanged; what moves is the QUERY
	// count: +6 for a scope that fits one delta chunk (one per QoS family), and
	// +0 when no volume matched (an empty scope issues no QoS query at all).
	for _, delta := range []bool{false, true} {
		for _, tc := range cases {
			name := tc.name
			if delta {
				name += " (io_delta)"
			}
			t.Run(name, func(t *testing.T) {
				fanOutLegCount(t, source, tc.fixtures, tc.roots, tc.byReference, tc.skip, tc.matchVolume, tc.want, tc.tracked, delta)
			})
		}
	}
}

// fanOutLegCount runs one TestBuildStorage_FanOutLegCount row, with the scoped
// QoS delta read on or off.
func fanOutLegCount(t *testing.T, source ApplicationSource, fixtures map[promql.Query]model.Vector, roots graph.StorageRoots,
	byReference, skip []promql.Query, matchVolume bool, wantFamilies int, tracked, delta bool) {
	t.Helper()
	f := promqlfake.New(fixtures)
	plan := storagePlan(roots)
	plan.ioDelta = delta
	tp, err := readTopology(t.Context(), f, time.Minute, time.Unix(1, 0).UTC(),
		Options{ApplicationSource: source}, promql.Selector{}, plan)
	require.NoError(t, err)

	seen := map[string]int{}
	deltaQueries := 0
	for _, is := range f.Issued() {
		if strings.Contains(is.Query, "] offset ") {
			deltaQueries++
			continue
		}
		seen[is.Name]++
	}
	if delta && matchVolume {
		assert.Equal(t, len(promql.QoSWorkloadQueries), deltaQueries, "+6: one delta query per QoS family for a one-chunk scope")
	} else {
		assert.Zero(t, deltaQueries, "no delta query without io_delta, or with an empty scope")
	}
	want := make(map[string]bool, wantFamilies)
	base := storageUnrestrictedLegs
	if tracked {
		base = []promql.Query{promql.QAlerts}
	}
	for _, q := range readUnder(source, base) {
		if slices.Contains(skip, q) {
			continue
		}
		want[string(q)] = true
	}
	for _, q := range readUnder(source, byReference) {
		want[string(q)] = true
	}
	if matchVolume {
		for _, q := range promql.QoSWorkloadQueries {
			want[string(q)] = true
		}
	}
	assert.Len(t, want, wantFamilies, "expected-set size must match the fan-out pin")
	assert.Len(t, seen, wantFamilies, "distinct families issued")
	for name := range want {
		assert.Equal(t, 1, seen[name], "%s issued exactly once", name)
		assert.Contains(t, tp.RawSeriesCount, name, "%s tallied", name)
	}
	for name := range seen {
		assert.True(t, want[name], "unexpected family issued: %s", name)
	}

	for q := range storageSkippedLegs {
		assert.Zero(t, seen[string(q)], "%s is never read by the storage build", q)
		assert.NotContains(t, tp.RawSeriesCount, string(q), "a skipped family is absent, never 0")
	}
	for _, q := range promql.ReferenceScopedQueries {
		if want[string(q)] {
			continue
		}
		assert.NotContains(t, tp.RawSeriesCount, string(q), "%s: a family this case did not name is absent, never 0", q)
	}

}

// merge2 returns a new map combining a and b, with b's entries winning on a
// key collision. Used only to derive the richest fan-out case's
// matched-volume variant from its base fixture without mutating it.
func merge2(a, b map[promql.Query]model.Vector) map[promql.Query]model.Vector {
	out := make(map[promql.Query]model.Vector, len(a)+len(b))
	maps.Copy(out, a)
	maps.Copy(out, b)
	return out
}

// Application rows of the fan-out pin. Rows without application=
// stay in TestBuildStorage_FanOutLegCount. A recovered family is read again
// by the forward wave, so the pin is a per-family query count.
func TestBuildStorage_FanOutLegCount_Application(t *testing.T) {
	forEachSource(t, testBuildStorage_FanOutLegCount_Application)
}

func testBuildStorage_FanOutLegCount_Application(t *testing.T, source ApplicationSource) {
	const tracking = trackingLabel
	ann := []promql.Query{
		appQuery(source, "Deployment"), appQuery(source, "StatefulSet"), appQuery(source, "DaemonSet"),
		appQuery(source, "CronJob"), appQuery(source, "ReplicaSet"), appQuery(source, "Job"),
	}
	// An application root issues ALERTS plus the recovery, never the zone-wide
	// Harvest inventory. base is that floor: ALERTS and one query per
	// controller family of the source plus the claim recovery.
	base := func(extra ...promql.Query) map[string]int {
		m := map[string]int{string(promql.QAlerts): 1, string(appQuery(source, "PersistentVolumeClaim")): 1}
		for _, q := range ann {
			m[string(q)] = 1
		}
		for _, q := range extra {
			m[string(q)]++
		}
		return m
	}
	app := func(name string) graph.StorageRoots {
		return graph.StorageRoots{Kind: graph.StorageRootApplication, Names: []string{name}}
	}
	track := func(label, name, id string) model.Vector {
		return sampleVec(model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "db", model.LabelName(label): model.LabelValue(name),
			tracking: model.LabelValue("checkout:apps/" + id + ":db/" + name),
		}})
	}

	deployPod := base(
		promql.QPodInfo,
		promql.QPodOwner, promql.QPodOwner, promql.QPodOwner,
		promql.QNodeInfo, promql.QNodeAddresses, promql.QNodeLabels, promql.QNodeStatusCondition,
		promql.QReplicaSetOwner, promql.QReplicaSetOwner,
		appQuery(source, "ReplicaSet"),
		appQuery(source, "Deployment"),
		promql.QPVCBindings,
	)
	cronPod := base(
		promql.QPodInfo,
		promql.QPodOwner, promql.QPodOwner, promql.QPodOwner,
		promql.QNodeInfo, promql.QNodeAddresses, promql.QNodeLabels, promql.QNodeStatusCondition,
		promql.QJobOwner, promql.QJobOwner,
		appQuery(source, "Job"),
		appQuery(source, "CronJob"),
		promql.QPVCBindings,
	)

	everyForward := readUnder(source, slices.Concat(storageUnrestrictedLegs, promql.PodScopedQueries, promql.NodeScopedQueries, promql.ControllerScopedQueries, promql.QoSWorkloadQueries))
	every := map[string]int{}
	for _, q := range everyForward {
		every[string(q)]++
	}
	for _, q := range ann {
		every[string(q)]++
	}
	every[string(promql.QReplicaSetOwner)]++
	every[string(promql.QJobOwner)]++
	every[string(promql.QPodOwner)] += 6

	// The fourth row is appended after its fixture is built.
	cases := []struct { //nolint:prealloc
		name     string
		fixtures map[promql.Query]model.Vector
		roots    graph.StorageRoots
		want     map[string]int
		podKinds int // stage-3 kube_pod_owner queries, which carry owner_kind
	}{
		{
			name: "application with nothing matching issues no pod query",
			fixtures: map[promql.Query]model.Vector{
				promql.QPVCBindings: sampleVec(model.Sample{Metric: model.Metric{
					"cluster": "c", "namespace": "db", "pod": "catalog-0", "persistentvolumeclaim": "catalog-data",
				}}),
			},
			roots: app("checkout"),
			want:  base(),
		},
		{
			name: "one deployment-managed claimless pod",
			fixtures: map[promql.Query]model.Vector{
				promql.QDeploymentAnnotations: track("deployment", "web", "Deployment"),
				promql.QReplicaSetOwner: sampleVec(model.Sample{Metric: model.Metric{
					"cluster": "c", "namespace": "db", "replicaset": "web-7d9f", "owner_kind": "Deployment", "owner_name": "web",
				}}),
				promql.QPodOwner: sampleVec(model.Sample{Metric: model.Metric{
					"cluster": "c", "namespace": "db", "pod": "web-7d9f-abc",
					"owner_kind": "ReplicaSet", "owner_name": "web-7d9f", "owner_is_controller": "true",
				}}),
				promql.QPodInfo: sampleVec(model.Sample{Metric: model.Metric{
					"cluster": "c", "namespace": "db", "pod": "web-7d9f-abc", "uid": "u-web", "node": "n1",
				}}),
			},
			roots:    app("checkout"),
			want:     deployPod,
			podKinds: 2,
		},
		{
			name: "one cronjob-managed claimless pod",
			fixtures: map[promql.Query]model.Vector{
				promql.QCronJobAnnotations: track("cronjob", "nightly", "CronJob"),
				promql.QJobOwner: sampleVec(model.Sample{Metric: model.Metric{
					"cluster": "c", "namespace": "db", "job_name": "nightly-28901",
					"owner_kind": "CronJob", "owner_name": "nightly", "owner_is_controller": "true",
				}}),
				promql.QPodOwner: sampleVec(model.Sample{Metric: model.Metric{
					"cluster": "c", "namespace": "db", "pod": "nightly-28901-x",
					"owner_kind": "Job", "owner_name": "nightly-28901", "owner_is_controller": "true",
				}}),
				promql.QPodInfo: sampleVec(model.Sample{Metric: model.Metric{
					"cluster": "c", "namespace": "db", "pod": "nightly-28901-x", "uid": "u-nightly", "node": "n1",
				}}),
			},
			roots:    app("checkout"),
			want:     cronPod,
			podKinds: 2,
		},
	}

	// Every controller kind, plus a matched volume: the 38-leg forward maximum
	// plus stage 1 (6), stage 2 (2) and stage 3 (6, including the direct
	// Deployment and CronJob arms).
	everyFix := map[promql.Query]model.Vector{
		promql.QPVCBindings: sampleVec(
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "sts-0", "persistentvolumeclaim": "data-sts-0"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "ds-0", "persistentvolumeclaim": "data-ds-0"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "dep-0", "persistentvolumeclaim": "data-dep-0"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "rs-0", "persistentvolumeclaim": "data-rs-0"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "job-0", "persistentvolumeclaim": "data-job-0"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "cj-0", "persistentvolumeclaim": "data-cj-0"}},
		),
		promql.QPodInfo: sampleVec(
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "sts-0", "uid": "u-sts", "node": "n1"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "ds-0", "uid": "u-ds", "node": "n1"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "dep-0", "uid": "u-dep", "node": "n1"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "rs-0", "uid": "u-rs", "node": "n1"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "job-0", "uid": "u-job", "node": "n1"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "cj-0", "uid": "u-cj", "node": "n1"}},
		),
		promql.QPodOwner: sampleVec(
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "sts-0", "owner_kind": "StatefulSet", "owner_name": "orders", "owner_is_controller": "true"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "ds-0", "owner_kind": "DaemonSet", "owner_name": "logger", "owner_is_controller": "true"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "dep-0", "owner_kind": "ReplicaSet", "owner_name": "web-7d9", "owner_is_controller": "true"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "rs-0", "owner_kind": "ReplicaSet", "owner_name": "rs-bare", "owner_is_controller": "true"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "job-0", "owner_kind": "Job", "owner_name": "batch-1", "owner_is_controller": "true"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "pod": "cj-0", "owner_kind": "Job", "owner_name": "nightly-28901", "owner_is_controller": "true"}},
		),
		promql.QReplicaSetOwner: sampleVec(model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "db", "replicaset": "web-7d9", "owner_kind": "Deployment", "owner_name": "web",
		}}),
		promql.QJobOwner: sampleVec(model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "db", "job_name": "nightly-28901",
			"owner_kind": "CronJob", "owner_name": "nightly", "owner_is_controller": "true",
		}}),
		promql.QDeploymentAnnotations:  track("deployment", "web", "Deployment"),
		promql.QStatefulSetAnnotations: track("statefulset", "orders", "StatefulSet"),
		promql.QDaemonSetAnnotations:   track("daemonset", "logger", "DaemonSet"),
		promql.QReplicaSetAnnotations:  track("replicaset", "rs-bare", "ReplicaSet"),
		promql.QJobAnnotations:         track("job_name", "batch-1", "Job"),
		promql.QCronJobAnnotations:     track("cronjob", "nightly", "CronJob"),
		promql.QPVCInfo: sampleVec(
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "persistentvolumeclaim": "data-sts-0", "volumename": "pvc-9f3a"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "persistentvolumeclaim": "data-ds-0", "volumename": "pvc-9f3a"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "persistentvolumeclaim": "data-dep-0", "volumename": "pvc-9f3a"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "persistentvolumeclaim": "data-rs-0", "volumename": "pvc-9f3a"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "persistentvolumeclaim": "data-job-0", "volumename": "pvc-9f3a"}},
			model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "db", "persistentvolumeclaim": "data-cj-0", "volumename": "pvc-9f3a"}},
		),
		promql.QVolumeLabels: sampleVec(model.Sample{Metric: model.Metric{
			"volume": "trident_pvc_9f3a", "cluster": "ontap-prod", "node": "ontap-prod-01", "aggr": "aggr1", "svm": "svm0",
		}}),
	}
	cases = append(cases, struct {
		name     string
		fixtures map[promql.Query]model.Vector
		roots    graph.StorageRoots
		want     map[string]int
		podKinds int
	}{name: "every controller kind present, and a matched volume", fixtures: everyFix, roots: app("checkout"), want: every, podKinds: 6})

	// Nothing matches checkout, so the seed issues no binding query. The rich
	// case recovers pods that mount claims, so bindings are read twice: by pod,
	// then by claim for the other mounters.
	delete(cases[0].want, string(promql.QPVCBindings))
	every[string(promql.QPVCBindings)] = 2
	// Recovery by root plus the claim-name read; token scope plus owner completion.
	every[string(appQuery(source, "PersistentVolumeClaim"))] = 2
	every[string(promql.QVolumeLabels)] = 2

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := promqlfake.New(bothApps(tc.fixtures))
			_, err := readTopology(t.Context(), f, time.Minute, time.Unix(1, 0).UTC(), Options{ApplicationSource: source}, promql.Selector{}, storagePlan(tc.roots))
			require.NoError(t, err)
			seen := map[string]int{}
			for _, is := range f.Issued() {
				seen[is.Name]++
			}
			assert.Equal(t, tc.want, seen)
			var kinds []string
			for _, q := range f.QueriesFor(promql.QPodOwner) {
				if strings.Contains(q, `owner_kind="`) {
					kinds = append(kinds, q)
				}
			}
			assert.Len(t, kinds, tc.podKinds)
			if tc.podKinds == 6 {
				joined := strings.Join(kinds, "\n")
				assert.Contains(t, joined, `owner_kind="Deployment"`, "dropping the direct Deployment arm fails this row")
				assert.Contains(t, joined, `owner_kind="CronJob"`, "dropping the direct CronJob arm fails this row")
			}
		})
	}
}

// hubFirstWave are the thirteen families a hub-mode storage build's first wave
// issues: storageUnrestrictedLegs minus the five claim-keyed families, which
// leave for the hub's by-reference reads. volume_labels here is phase 1.
var hubFirstWave = slices.DeleteFunc(slices.Clone(storageUnrestrictedLegs), func(q promql.Query) bool {
	return slices.Contains(promql.ClaimScopedQueries, q)
})

// The hub-mode fan-out pin: a per-family QUERY count, since volume_labels is
// read up to three times (phase 1, owner completion, phase 2). The counts are
// the ones docs/upstream-metrics.md documents.
func TestBuildStorage_FanOutLegCount_Hub(t *testing.T) {
	forEachSource(t, testBuildStorage_FanOutLegCount_Hub)
}

func testBuildStorage_FanOutLegCount_Hub(t *testing.T, source ApplicationSource) {
	require.Len(t, hubFirstWave, 13, "the hub's first wave")

	vol := func(name, svm string) *model.Sample {
		return &model.Sample{Metric: model.Metric{
			"volume": model.LabelValue(name), "cluster": "ontap-prod", "node": "ontap-prod-01", "aggr": "aggr1", "svm": model.LabelValue(svm),
		}, Value: 1}
	}
	ksm := func(pairs ...string) *model.Sample {
		m := model.Metric{"cluster": "c", "namespace": "db"}
		for i := 0; i+1 < len(pairs); i += 2 {
			m[model.LabelName(pairs[i])] = model.LabelValue(pairs[i+1])
		}
		return &model.Sample{Metric: m, Value: 1}
	}
	path := map[promql.Query]model.Vector{
		promql.QVolumeLabels: {vol("trident_pvc_9f3a", "svm0")},
		promql.QPVCInfo:      {ksm("persistentvolumeclaim", "data-db-0", "volumename", "pvc-9f3a")},
		promql.QPVCBindings:  {ksm("pod", "db-0", "persistentvolumeclaim", "data-db-0")},
		promql.QPodInfo:      {ksm("pod", "db-0", "uid", "u-db-0", "node", "n1")},
		promql.QPodOwner:     {ksm("pod", "db-0", "owner_kind", "StatefulSet", "owner_name", "db", "owner_is_controller", "true")},
	}
	withoutPolicy := func(m map[string]int) map[string]int {
		delete(m, string(promql.QQoSPolicyFixedMaxIOPS))
		delete(m, string(promql.QQoSPolicyFixedMaxMBps))
		return m
	}
	count := func(qs ...promql.Query) map[string]int {
		m := map[string]int{}
		for _, q := range hubFirstWave {
			m[string(q)] = 1
		}
		for _, q := range qs {
			m[string(q)]++
		}
		return m
	}
	fullPath := slices.Concat(
		readUnder(source, promql.ClaimScopedQueries), promql.PodScopedQueries, promql.NodeScopedQueries,
		[]promql.Query{appQuery(source, "StatefulSet")}, promql.QoSWorkloadQueries,
	)

	// A claim root's first wave is ALERTS alone: the seed is the claim-info
	// read, so nothing but ALERTS runs beside it.
	claimCount := func(qs ...promql.Query) map[string]int {
		m := map[string]int{string(promql.QAlerts): 1}
		for _, q := range qs {
			m[string(q)]++
		}
		return m
	}
	claimRoot := graph.StorageRoots{Kind: graph.StorageRootPVC, Claims: []graph.ClaimRef{{Namespace: "db", Name: "data-db-0"}}}
	volumeRoot := graph.StorageRoots{Kind: graph.StorageRootPV, Names: []string{"pvc-9f3a"}}
	noClaim := graph.StorageRoots{Kind: graph.StorageRootPVC, Claims: []graph.ClaimRef{{Namespace: "db", Name: "absent"}}}
	noVolume := graph.StorageRoots{Kind: graph.StorageRootPV, Names: []string{"pvc-absent"}}
	// One claim, mounted by nothing and joining no FlexVol: the seed, the four
	// claim families read by claim, and the token read that finds nothing.
	unmounted := map[promql.Query]model.Vector{
		promql.QPVCInfo: path[promql.QPVCInfo],
	}
	unmountedCount := claimCount(slices.Concat(readUnder(source, promql.ClaimScopedQueries), []promql.Query{promql.QVolumeLabels})...)
	// The same claim on a matched volume: owner completion adds a second
	// volume_labels query, and the six QoS legs and the Harvest components the
	// volume reaches follow — with no pod, node or controller wave, because
	// nothing mounts the claim.
	unmountedOnVolume := map[promql.Query]model.Vector{
		promql.QPVCInfo:      path[promql.QPVCInfo],
		promql.QVolumeLabels: path[promql.QVolumeLabels],
	}
	unmountedOnVolumeCount := claimCount(slices.Concat(
		readUnder(source, promql.ClaimScopedQueries), []promql.Query{promql.QVolumeLabels, promql.QVolumeLabels},
		promql.QoSWorkloadQueries, promql.PolicyPairQueries, promql.AggrPairQueries, promql.NetAppNodePairQueries,
	)...)
	// The mounted claim on a matched volume: everything above, plus the pod,
	// node and controller waves, owner completion (a second volume_labels
	// query), the six QoS legs, and the Harvest components the volume reaches.
	mountedCount := claimCount(slices.Concat(
		readUnder(source, promql.ClaimScopedQueries), promql.PodScopedQueries, promql.NodeScopedQueries,
		[]promql.Query{appQuery(source, "StatefulSet"), promql.QVolumeLabels, promql.QVolumeLabels},
		promql.QoSWorkloadQueries, promql.PolicyPairQueries, promql.AggrPairQueries, promql.NetAppNodePairQueries,
	)...)

	cases := []struct {
		name     string
		fixtures map[promql.Query]model.Vector
		roots    graph.StorageRoots
		want     map[string]int
	}{
		{"claim root naming no claim", path, noClaim, claimCount(promql.QPVCInfo)},
		{"volume root naming no claim", path, noVolume, claimCount(promql.QPVCInfo)},
		{"claim root, one unmounted claim", unmounted, claimRoot, unmountedCount},
		{"volume root, one unmounted claim", unmounted, volumeRoot, unmountedCount},
		{"claim root, one unmounted claim on a matched volume", unmountedOnVolume, claimRoot, unmountedOnVolumeCount},
		{"volume root, one unmounted claim on a matched volume", unmountedOnVolume, volumeRoot, unmountedOnVolumeCount},
		{"claim root, one statefulset-owned pod on a matched volume", path, claimRoot, mountedCount},
		{"volume root, one statefulset-owned pod on a matched volume", path, volumeRoot, mountedCount},
		{"aggregate root, no candidate", map[promql.Query]model.Vector{
			promql.QVolumeLabels: {vol("vol0", "svm0")},
		}, graph.StorageRoots{Kind: graph.StorageRootAggr, Names: []string{"aggr1"}}, withoutPolicy(count())},
		{"aggregate root, a candidate naming no claim", map[promql.Query]model.Vector{
			promql.QVolumeLabels: {vol("trident_pvc_gone", "svm0")},
		}, graph.StorageRoots{Kind: graph.StorageRootAggr, Names: []string{"aggr1"}}, withoutPolicy(count(promql.QPVCInfo))},
		{"aggregate root, one statefulset-owned pod on a matched volume", path,
			graph.StorageRoots{Kind: graph.StorageRootAggr, Names: []string{"aggr1"}},
			count(append(fullPath, promql.QVolumeLabels)...)}, // + phase 2
		{"svm root, the same path", path,
			graph.StorageRoots{Kind: graph.StorageRootSVM, Names: []string{"svm0"}},
			count(append(fullPath, promql.QVolumeLabels, promql.QVolumeLabels)...)}, // + completion + phase 2
		{"svm root on the matched volume", path,
			graph.StorageRoots{Kind: graph.StorageRootSVM, Names: []string{"svm0"}},
			count(append(fullPath, promql.QVolumeLabels, promql.QVolumeLabels)...)}, // + completion + phase 2
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := promqlfake.New(bothApps(tc.fixtures))
			tp, err := readTopology(t.Context(), f, time.Minute, time.Unix(1, 0).UTC(), Options{ApplicationSource: source}, promql.Selector{}, storagePlan(tc.roots))
			require.NoError(t, err)
			seen := map[string]int{}
			for _, is := range f.Issued() {
				seen[is.Name]++
			}
			assert.Equal(t, tc.want, seen)
			for name := range tc.want {
				// The token read of a workload or claim root is tallied only when
				// it returned rows (readWorkloadVolumeLabels marks the family
				// issued after its empty-result return), so a build whose claims
				// join no FlexVol issues it without a count.
				if name == string(promql.QVolumeLabels) && len(tc.fixtures[promql.QVolumeLabels]) == 0 &&
					tc.roots.Kind != graph.StorageRootAggr && tc.roots.Kind != graph.StorageRootSVM {
					continue
				}
				assert.Contains(t, tp.RawSeriesCount, name, "%s tallied", name)
			}
			for _, q := range readUnder(source, promql.ClaimScopedQueries) {
				if _, issued := tc.want[string(q)]; !issued {
					assert.NotContains(t, tp.RawSeriesCount, string(q), "%s: not issued, so absent, never 0", q)
				}
			}
		})
	}
}

// Every storage build reads ALERTS across the zone and restricts every other
// family it issues. The bare render — fixed selector plus the request's az /
// env only — is the unrestricted form, and a tracking build must not issue it
// for any family but ALERTS.
func TestStorageBuild_OnlyAlertsUnrestricted(t *testing.T) {
	fx := vlrMultiFiler()
	roots := []graph.StorageScope{
		vlrScope(t, graph.StorageRootONTAPCluster, []string{"ontap-prod"}),
		vlrScope(t, graph.StorageRootONTAPNode, []string{"ontap-prod-01"}),
		vlrScope(t, graph.StorageRootAggr, []string{"aggr1"}),
		vlrScope(t, graph.StorageRootSVM, []string{"svm_shop"}),
		vlrScope(t, graph.StorageRootNode, []string{"worker-1"}),
		vlrScope(t, graph.StorageRootPod, []string{"shop/orders-0"}),
		vlrScope(t, graph.StorageRootApplication, []string{"checkout"}),
	}
	for _, scope := range roots {
		t.Run(string(scope.Roots.Kind), func(t *testing.T) {
			q := promqlfake.New(fx)
			_, err := New(q, Options{}, nil, nil).BuildStorage(t.Context(), time.Minute, vlrEnd, vlrSel, scope.Roots)
			require.NoError(t, err)
			var restricted int
			for _, is := range q.Issued() {
				if is.Name == string(promql.QAlerts) {
					assert.Equal(t, promql.Render(promql.QAlerts, time.Minute, promql.LabelKeys{}, vlrSel), is.Query)
					continue
				}
				bare := promql.Render(promql.Query(is.Name), time.Minute, promql.LabelKeys{}, vlrSel)
				assert.NotEqual(t, bare, is.Query, "%s is restricted beyond the request matchers", is.Name)
				restricted++
			}
			assert.NotZero(t, restricted, "a rooted build issues more than ALERTS")
		})
	}
}
