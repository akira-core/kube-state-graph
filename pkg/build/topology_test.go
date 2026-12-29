package build

import (
	"slices"
	"testing"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/graph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// TestParseTopology_PodRestartCollapsesToLatestUID — when the same
// (cluster, namespace, pod-name) churns UIDs within the window, only the
// newest UID survives. There is no reliable way to map old → new pod
// identity once kubelet has deleted the pod, so the API does not attempt it.
func TestParseTopology_PodRestartCollapsesToLatestUID(t *testing.T) {
	pod := func(uid string, ts model.Time) model.Sample {
		return model.Sample{
			Metric: model.Metric{
				"cluster":   "cluster-alpha",
				"namespace": "shop",
				"pod":       "checkout",
				"uid":       model.LabelValue(uid),
				"node":      "worker-0",
			},
			Value:     1,
			Timestamp: ts,
		}
	}
	vec := sampleVec(pod("uid-1", 100), pod("uid-2", 200))
	tp := parseTopology(topologyVectors{Pod: vec}, promql.LabelKeys{})
	require.Len(t, tp.Pods, 1, "older UID must be discarded; only newest survives")
	assert.Equal(t, "cluster-alpha/uid-2", tp.Pods[0].ID(), "newest UID must be canonical pod")
}

func TestParseTopology_MissingClusterBucketed(t *testing.T) {
	vec := sampleVec(model.Sample{
		Metric: model.Metric{
			"namespace": "shop",
			"pod":       "checkout",
			"uid":       "abc",
			"node":      "worker-0",
		},
	})
	tp := parseTopology(topologyVectors{Pod: vec}, promql.LabelKeys{})
	require.Len(t, tp.Pods, 1)
	assert.Equal(t, "unknown", tp.Pods[0].Labels()["cluster"])
	assert.Contains(t, tp.ClustersObserved, "unknown")
}

func TestParseTopology_PodIPAttribute(t *testing.T) {
	vec := sampleVec(model.Sample{
		Metric: model.Metric{
			"cluster":   "cluster-alpha",
			"namespace": "shop",
			"pod":       "checkout",
			"uid":       "uid-1",
			"node":      "worker-0",
			"pod_ip":    "10.244.0.42",
			"host_ip":   "10.0.0.7",
		},
		Value: 1,
	})
	tp := parseTopology(topologyVectors{Pod: vec}, promql.LabelKeys{})
	require.Len(t, tp.Pods, 1)
	pod := tp.Pods[0]
	assert.Equal(t, []string{"10.244.0.42"}, pod.IPAddress(),
		"pod_ip must surface as a top-level IPAddress attribute")
	labels := pod.Labels()
	_, hasPodIP := labels["pod_ip"]
	_, hasHostIP := labels["host_ip"]
	assert.False(t, hasPodIP, "pod_ip must not appear in labels")
	assert.False(t, hasHostIP, "host_ip is dropped — it is the node's IP, not the pod's")
}

// kube-state-metrics emits multiple kube_pod_info series for a single pod-UID
// while the pod is being scheduled — early scrapes lack node/pod_ip/host_ip.
// parseTopology must merge labels across same-UID samples so the emitted
// PodNode reflects the most informative observation, regardless of sample
// order or timestamp ties.
func TestParseTopology_MergesSameUIDPartialLabels(t *testing.T) {
	// Two samples for the same UID, identical timestamp:
	// 1. early scrape — no node, no pod_ip, no host_ip
	// 2. later scrape — full labels
	vec := sampleVec(
		model.Sample{
			Metric: model.Metric{
				"cluster":   "cluster-alpha",
				"namespace": "shop",
				"pod":       "checkout",
				"uid":       "uid-1",
			},
			Value: 1, Timestamp: 100,
		},
		model.Sample{
			Metric: model.Metric{
				"cluster":   "cluster-alpha",
				"namespace": "shop",
				"pod":       "checkout",
				"uid":       "uid-1",
				"node":      "worker-0",
				"pod_ip":    "10.244.0.42",
				"host_ip":   "10.0.0.7",
			},
			Value: 1, Timestamp: 100,
		},
	)
	tp := parseTopology(topologyVectors{Pod: vec}, promql.LabelKeys{})
	require.Len(t, tp.Pods, 1)
	pod := tp.Pods[0]
	assert.Equal(t, []string{"10.244.0.42"}, pod.IPAddress(),
		"pod_ip must survive merge from richer sample and surface on IPAddress")
	labels := pod.Labels()
	assert.Equal(t, "cluster-alpha/worker-0", labels["node"], "node must survive merge from richer sample")
}

func TestParseTopology_PodIPAbsentWhenMetricMissing(t *testing.T) {
	vec := sampleVec(model.Sample{
		Metric: model.Metric{
			"cluster":   "cluster-alpha",
			"namespace": "shop",
			"pod":       "checkout",
			"uid":       "uid-1",
			"node":      "worker-0",
		},
		Value: 1,
	})
	tp := parseTopology(topologyVectors{Pod: vec}, promql.LabelKeys{})
	require.Len(t, tp.Pods, 1)
	assert.Nil(t, tp.Pods[0].IPAddress(), "IPAddress should be nil when pod_ip is absent")
}

func TestParseTopology_K8sNodeLabelsFlattened(t *testing.T) {
	nodeVec := sampleVec(model.Sample{Metric: model.Metric{"cluster": "cluster-alpha", "node": "worker-0"}})
	addrVec := sampleVec(model.Sample{Metric: model.Metric{"cluster": "cluster-alpha", "node": "worker-0", "type": "ExternalIP", "address": "203.0.113.10"}})
	labelVec := sampleVec(model.Sample{
		Metric: model.Metric{
			"cluster":                           "cluster-alpha",
			"node":                              "worker-0",
			"label_topology_kubernetes_io_zone": "us-east-1a",
			"label_kubernetes_io_arch":          "amd64",
		},
	})
	tp := parseTopology(topologyVectors{Node: nodeVec, Addr: addrVec, NodeLabels: labelVec}, promql.LabelKeys{})
	require.Len(t, tp.Nodes, 1)
	n := tp.Nodes[0]
	assert.Equal(t, []string{"203.0.113.10"}, n.IPAddress(),
		"ExternalIP must surface on the K8sNode IPAddress attribute")
	_, hasExternalIP := n.Labels()["external_ip"]
	assert.False(t, hasExternalIP, "external_ip must not appear in labels")
	assert.Equal(t, "us-east-1a", n.Labels()["topology.kubernetes.io/zone"])
	assert.Equal(t, "amd64", n.Labels()["kubernetes.io/arch"])
}

// TestUnflattenLabel_HeuristicLimits documents both the supported case (DNS
// domain prefix label_<dns>_<segment> ⇒ <dns>/<segment>) and the known
// limitation: single-segment underscored labels collapse to dots because the
// heuristic cannot distinguish "domain prefix" from "underscored name".
//
// If you change the algorithm, expect to coordinate with kube-state-metrics
// label-flattening behaviour (k8s.io/kube-state-metrics/internal/store/utils).
// The lossy single-segment case is accepted because the dominant in-the-wild
// shape is the DNS-prefixed one.
func TestUnflattenLabel_HeuristicLimits(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in, want string
	}{
		// DNS-prefixed (correct round-trip)
		{"label_topology_kubernetes_io_zone", "topology.kubernetes.io/zone"},
		{"label_kubernetes_io_arch", "kubernetes.io/arch"},
		{"label_app_kubernetes_io_name", "app.kubernetes.io/name"},
		// Single-segment (no underscore in original) — round-trips fine.
		{"label_app", "app"},
		{"label_simple", "simple"},
		// KNOWN LIMITATION: underscored single-segment labels become dotted.
		// Documented here so the behaviour is intentional, not accidental.
		{"label_app_version", "app.version"},
	}
	for _, tc := range cases {
		if got := unflattenLabel(tc.in); got != tc.want {
			t.Errorf("unflattenLabel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestParseTopology_ServiceAndEndpointSliceIndexes — connection-string
// resolution indexes: kube_service_info → ServicesByNameNS (cluster_ip retained,
// including the headless "None" sentinel); kube_endpointslice_labels +
// kube_endpointslice_endpoints → EndpointsByService (slice→service via
// label_kubernetes_io_service_name, endpoint→pod via targetref).
func TestParseTopology_ServiceAndEndpointSliceIndexes(t *testing.T) {
	podVec := sampleVec(
		model.Sample{Metric: model.Metric{"cluster": "c-a", "namespace": "pay", "pod": "payments-0", "uid": "p1", "node": "w0", "pod_ip": "10.0.1.1"}},
		model.Sample{Metric: model.Metric{"cluster": "c-a", "namespace": "pay", "pod": "payments-1", "uid": "p2", "node": "w1", "pod_ip": "10.0.1.2"}},
	)
	svcVec := sampleVec(
		model.Sample{Metric: model.Metric{"cluster": "c-a", "namespace": "pay", "service": "payments", "cluster_ip": "10.96.0.5"}},
		model.Sample{Metric: model.Metric{"cluster": "c-a", "namespace": "pay", "service": "mongo", "cluster_ip": "None"}}, // headless
	)
	epLabelsVec := sampleVec(
		model.Sample{Metric: model.Metric{"cluster": "c-a", "namespace": "pay", "endpointslice": "payments-x1", "label_kubernetes_io_service_name": "payments"}},
	)
	epEndpointsVec := sampleVec(
		model.Sample{Metric: model.Metric{"cluster": "c-a", "namespace": "pay", "endpointslice": "payments-x1", "targetref_kind": "Pod", "targetref_name": "payments-0", "targetref_namespace": "pay"}},
		model.Sample{Metric: model.Metric{"cluster": "c-a", "namespace": "pay", "endpointslice": "payments-x1", "targetref_kind": "Pod", "targetref_name": "payments-1", "targetref_namespace": "pay"}},
	)

	tp := parseTopology(topologyVectors{Pod: podVec, Service: svcVec, EpEndpoints: epEndpointsVec, EpLabels: epLabelsVec}, promql.LabelKeys{})

	require.Contains(t, tp.ServicesByNameNS, serviceKey{"c-a", "pay", "payments"})
	assert.Equal(t, "10.96.0.5", tp.ServicesByNameNS[serviceKey{"c-a", "pay", "payments"}].ClusterIP)
	require.Contains(t, tp.ServicesByNameNS, serviceKey{"c-a", "pay", "mongo"})
	assert.Equal(t, "None", tp.ServicesByNameNS[serviceKey{"c-a", "pay", "mongo"}].ClusterIP,
		"headless cluster_ip=None must be retained so the resolver can distinguish it")

	eps := tp.EndpointsByService[serviceKey{"c-a", "pay", "payments"}]
	require.Len(t, eps, 2, "both backing pods must resolve")
	assert.ElementsMatch(t, []string{"c-a/p1", "c-a/p2"}, []string{eps[0].Pod.ID(), eps[1].Pod.ID()})
}

// TestParseTopology_PodOwnerAttribute — controller-owner resolution with the
// ReplicaSet skipped to its owning Deployment. Covers: RS→Deployment, bare RS,
// a direct non-RS controller, a pod with no controller owner, and total absence
// of the owner series.
func TestParseTopology_PodOwnerAttribute(t *testing.T) {
	pod := func(cluster, ns, name, uid string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": model.LabelValue(cluster), "namespace": model.LabelValue(ns),
			"pod": model.LabelValue(name), "uid": model.LabelValue(uid), "node": "w0",
		}}
	}
	owner := func(cluster, ns, name, kind, ownerName, ctrl string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": model.LabelValue(cluster), "namespace": model.LabelValue(ns),
			"pod": model.LabelValue(name), "owner_kind": model.LabelValue(kind),
			"owner_name": model.LabelValue(ownerName), "owner_is_controller": model.LabelValue(ctrl),
		}}
	}
	rsOwner := func(cluster, ns, rs, ownerName string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": model.LabelValue(cluster), "namespace": model.LabelValue(ns),
			"replicaset": model.LabelValue(rs), "owner_kind": "Deployment", "owner_name": model.LabelValue(ownerName),
		}}
	}

	podVec := sampleVec(
		pod("c", "shop", "checkout-1", "u1"), // RS → Deployment
		pod("c", "shop", "adhoc-1", "u2"),    // bare RS (no Deployment owner)
		pod("c", "logs", "fluentd-x", "u3"),  // DaemonSet (direct)
		pod("c", "shop", "static-1", "u4"),   // no controller owner
	)
	ownerVec := sampleVec(
		owner("c", "shop", "checkout-1", "ReplicaSet", "checkout-7f9c", "true"),
		owner("c", "shop", "adhoc-1", "ReplicaSet", "adhoc-rs", "true"),
		owner("c", "logs", "fluentd-x", "DaemonSet", "fluentd", "true"),
		// static-1: only a non-controller owner ref → must be ignored.
		owner("c", "shop", "static-1", "Node", "w0", "false"),
	)
	rsOwnerVec := sampleVec(rsOwner("c", "shop", "checkout-7f9c", "checkout"))

	tp := parseTopology(topologyVectors{Pod: podVec, PodOwner: ownerVec, ReplicaSetOwner: rsOwnerVec}, promql.LabelKeys{})
	byName := map[string]*graph.Owner{}
	for _, p := range tp.Pods {
		byName[p.Name()] = p.Owner()
	}

	require.NotNil(t, byName["checkout-1"], "checkout-1 must carry an owner")
	assert.Equal(t, "Deployment", byName["checkout-1"].Kind, "ReplicaSet must be skipped to its Deployment")
	assert.Equal(t, "checkout", byName["checkout-1"].Name)

	require.NotNil(t, byName["adhoc-1"])
	assert.Equal(t, "ReplicaSet", byName["adhoc-1"].Kind, "bare ReplicaSet with no Deployment owner stays as-is")
	assert.Equal(t, "adhoc-rs", byName["adhoc-1"].Name)

	require.NotNil(t, byName["fluentd-x"])
	assert.Equal(t, "DaemonSet", byName["fluentd-x"].Kind, "non-RS controller surfaced verbatim")
	assert.Equal(t, "fluentd", byName["fluentd-x"].Name)

	assert.Nil(t, byName["static-1"], "pod with no controller owner must carry no owner (nil, not empty)")

	// owner_* must NEVER leak into labels — it lives on the typed Owner attribute.
	for _, p := range tp.Pods {
		_, k := p.Labels()["owner_kind"]
		_, n := p.Labels()["owner_name"]
		assert.Falsef(t, k || n, "owner must not appear in labels for pod %q", p.Name())
	}

	// Owner series absent entirely → valid topology, no owner.
	tp2 := parseTopology(topologyVectors{Pod: podVec}, promql.LabelKeys{})
	for _, p := range tp2.Pods {
		assert.Nilf(t, p.Owner(), "no owner series → pod %q must carry no owner", p.Name())
	}
}

// TestParseTopology_PodOwnerDeterministic — when a pod reports multiple
// controller owners, the lexically-smallest (kind, name) wins regardless of
// the upstream vector order, so the emitted entity is stable across rebuilds.
func TestParseTopology_PodOwnerDeterministic(t *testing.T) {
	pod := model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "n", "pod": "p", "uid": "u", "node": "w0"}}
	ctrlA := model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "n", "pod": "p", "owner_kind": "DaemonSet", "owner_name": "a", "owner_is_controller": "true"}}
	ctrlB := model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "n", "pod": "p", "owner_kind": "StatefulSet", "owner_name": "b", "owner_is_controller": "true"}}

	forward := parseTopology(topologyVectors{Pod: sampleVec(pod), PodOwner: sampleVec(ctrlA, ctrlB)}, promql.LabelKeys{})
	reverse := parseTopology(topologyVectors{Pod: sampleVec(pod), PodOwner: sampleVec(ctrlB, ctrlA)}, promql.LabelKeys{})

	require.Len(t, forward.Pods, 1)
	require.Len(t, reverse.Pods, 1)
	require.NotNil(t, forward.Pods[0].Owner())
	require.NotNil(t, reverse.Pods[0].Owner())
	assert.Equal(t, "DaemonSet", forward.Pods[0].Owner().Kind, "lexically-smallest kind wins")
	assert.Equal(t, forward.Pods[0].Owner().Kind, reverse.Pods[0].Owner().Kind, "order-independent")
	assert.Equal(t, forward.Pods[0].Owner().Name, reverse.Pods[0].Owner().Name, "order-independent")
}

// TestParseTopology_ReplicaSetDeploymentOwnerDeterministic — when one
// ReplicaSet reports several Deployment owners, the lexically-smallest
// Deployment wins regardless of the upstream vector order, the pick
// ResolvePodApplication makes, so the owner and the Application it resolves
// through are stable across rebuilds.
func TestParseTopology_ReplicaSetDeploymentOwnerDeterministic(t *testing.T) {
	pod := model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "n", "pod": "p", "uid": "u", "node": "w0"}}
	owner := model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "n", "pod": "p", "owner_kind": "ReplicaSet", "owner_name": "rs", "owner_is_controller": "true"}}
	rsOwner := func(dep model.LabelValue) model.Sample {
		return model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "n", "replicaset": "rs", "owner_kind": "Deployment", "owner_name": dep}}
	}
	annotation := func(dep, trackingID model.LabelValue) model.Sample {
		return model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "n", "deployment": dep, promql.TrackingIDLabel: trackingID}}
	}
	annotations := sampleVec(annotation("web-a", "a-app:apps/Deployment:n/web-a"), annotation("web-b", "b-app:apps/Deployment:n/web-b"))

	for name, rsOwners := range map[string]model.Vector{
		"smaller first": sampleVec(rsOwner("web-a"), rsOwner("web-b")),
		"smaller last":  sampleVec(rsOwner("web-b"), rsOwner("web-a")),
	} {
		t.Run(name, func(t *testing.T) {
			tp := parseTopology(topologyVectors{
				ApplicationSource: ApplicationSourceAnnotation,
				Pod:               sampleVec(pod), PodOwner: sampleVec(owner), ReplicaSetOwner: rsOwners,
				DeploymentAnnotations: annotations,
			}, promql.LabelKeys{})
			require.Len(t, tp.Pods, 1)
			require.NotNil(t, tp.Pods[0].Owner())
			assert.Equal(t, graph.Owner{Kind: "Deployment", Name: "web-a"}, *tp.Pods[0].Owner())
			assert.Equal(t, "a-app", tp.Pods[0].Application())
		})
	}
}

// TestParseTopology_PodContainersAttribute — the container list is resolved
// from kube_pod_container_info onto the typed Containers attribute (never
// labels), ordered by (name, image); a pod with no container series carries
// nil; the metric absent entirely degrades gracefully.
func TestParseTopology_PodContainersAttribute(t *testing.T) {
	pod := func(ns, name, uid string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": model.LabelValue(ns),
			"pod": model.LabelValue(name), "uid": model.LabelValue(uid), "node": "w0",
		}}
	}
	ctr := func(ns, name, container, image string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": model.LabelValue(ns), "pod": model.LabelValue(name),
			"container": model.LabelValue(container), "image": model.LabelValue(image),
		}}
	}

	podVec := sampleVec(
		pod("shop", "checkout-1", "u1"), // two containers
		pod("shop", "bare-1", "u2"),     // no container series
	)
	// Deliberately not in (name, image) order to prove the sort.
	ctrVec := sampleVec(
		ctr("shop", "checkout-1", "sidecar", "reg/proxy:0.9"),
		ctr("shop", "checkout-1", "app", "reg/app:1.2"),
	)

	tp := parseTopology(topologyVectors{Pod: podVec, PodContainerInfo: ctrVec}, promql.LabelKeys{})
	byName := map[string]*graph.PodNode{}
	for _, p := range tp.Pods {
		byName[p.Name()] = p
	}

	require.NotNil(t, byName["checkout-1"])
	assert.Equal(t, []graph.Container{
		{Name: "app", Image: "reg/app:1.2"},
		{Name: "sidecar", Image: "reg/proxy:0.9"},
	}, byName["checkout-1"].Containers(), "containers ordered by (name, image)")
	assert.Nil(t, byName["bare-1"].Containers(), "pod with no container series carries nil")

	// container/image must NEVER leak into labels.
	for _, p := range tp.Pods {
		for k := range p.Labels() {
			assert.NotContainsf(t, []string{"container", "containers", "image"}, k,
				"container data must not appear in labels for pod %q", p.Name())
		}
	}

	// Container metric absent entirely → valid topology, no containers.
	tp2 := parseTopology(topologyVectors{Pod: podVec}, promql.LabelKeys{})
	for _, p := range tp2.Pods {
		assert.Nilf(t, p.Containers(), "no container series → pod %q carries nil containers", p.Name())
	}
}

// TestParseTopology_PodContainersLatestImageWins — when one container reports
// two images in the window (a mid-window image change: each image is a distinct
// series), the image last SEEN latest wins. The sample VALUE carries the
// tlast_over_time last-sample timestamp; the resolver argmaxes over it. The newer
// image is lexically LARGER here, proving the pick is by recency, not lexical.
func TestParseTopology_PodContainersLatestImageWins(t *testing.T) {
	pod := model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "n", "pod": "p", "uid": "u", "node": "w0"}}
	// Value = last-sample timestamp (tlast_over_time output).
	ctr := func(container, image string, lastSeen model.SampleValue) model.Sample {
		return model.Sample{
			Metric: model.Metric{
				"cluster": "c", "namespace": "n", "pod": "p",
				"container": model.LabelValue(container), "image": model.LabelValue(image),
			},
			Value: lastSeen,
		}
	}
	older := ctr("app", "reg/app:1.0", 100)
	newer := ctr("app", "reg/app:2.0", 200) // seen later AND lexically larger
	z := ctr("zzz", "reg/z:1.0", 150)

	forward := parseTopology(topologyVectors{Pod: sampleVec(pod), PodContainerInfo: sampleVec(older, newer, z)}, promql.LabelKeys{})
	reverse := parseTopology(topologyVectors{Pod: sampleVec(pod), PodContainerInfo: sampleVec(z, newer, older)}, promql.LabelKeys{})

	require.Len(t, forward.Pods, 1)
	want := []graph.Container{{Name: "app", Image: "reg/app:2.0"}, {Name: "zzz", Image: "reg/z:1.0"}}
	assert.Equal(t, want, forward.Pods[0].Containers(), "latest-seen image wins (not lexical), sorted by name")
	assert.Equal(t, forward.Pods[0].Containers(), reverse.Pods[0].Containers(), "order-independent")
}

// TestParseTopology_PodContainersTieIsDeterministic — when two images for one
// container share the same last-sample timestamp (co-scraped), the lexically-
// smallest image breaks the tie deterministically, independent of upstream order.
func TestParseTopology_PodContainersTieIsDeterministic(t *testing.T) {
	pod := model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "n", "pod": "p", "uid": "u", "node": "w0"}}
	ctr := func(image string) model.Sample {
		return model.Sample{
			Metric: model.Metric{"cluster": "c", "namespace": "n", "pod": "p", "container": "app", "image": model.LabelValue(image)},
			Value:  100, // identical last-seen timestamp
		}
	}
	a := ctr("reg/app:1.0")
	b := ctr("reg/app:2.0")

	forward := parseTopology(topologyVectors{Pod: sampleVec(pod), PodContainerInfo: sampleVec(a, b)}, promql.LabelKeys{})
	reverse := parseTopology(topologyVectors{Pod: sampleVec(pod), PodContainerInfo: sampleVec(b, a)}, promql.LabelKeys{})

	require.Len(t, forward.Pods, 1)
	assert.Equal(t, []graph.Container{{Name: "app", Image: "reg/app:1.0"}}, forward.Pods[0].Containers(),
		"equal last-seen → lexically-smallest image wins")
	assert.Equal(t, forward.Pods[0].Containers(), reverse.Pods[0].Containers(), "order-independent")
}

// TestParseTopology_PodContainersSkipsEmptyImage — a kube_pod_container_info
// series with an empty image label must NOT win the per-container slot (it
// carries no information and, even with a later last-seen timestamp, must not
// mask a populated sibling); a container with only an empty-image series is
// omitted entirely.
func TestParseTopology_PodContainersSkipsEmptyImage(t *testing.T) {
	pod := model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "n", "pod": "p", "uid": "u", "node": "w0"}}
	ctr := func(container, image string, lastSeen model.SampleValue) model.Sample {
		return model.Sample{
			Metric: model.Metric{
				"cluster": "c", "namespace": "n", "pod": "p",
				"container": model.LabelValue(container), "image": model.LabelValue(image),
			},
			Value: lastSeen,
		}
	}
	// "app" has an empty-image series seen LATER (200) than its populated one (100);
	// the empty must still not win. "side" has only an empty-image series.
	vec := sampleVec(ctr("app", "", 200), ctr("app", "reg/app:1.4", 100), ctr("side", "", 150))
	tp := parseTopology(topologyVectors{Pod: sampleVec(pod), PodContainerInfo: vec}, promql.LabelKeys{})

	require.Len(t, tp.Pods, 1)
	assert.Equal(t, []graph.Container{{Name: "app", Image: "reg/app:1.4"}}, tp.Pods[0].Containers(),
		"empty image must not win even if seen later; container with only an empty image is dropped")
}

// appPod is a kube_pod_info sample for the Application tests below.
func appPod(ns, name, uid string) model.Sample {
	return model.Sample{Metric: model.Metric{
		"cluster": "c", "namespace": model.LabelValue(ns),
		"pod": model.LabelValue(name), "uid": model.LabelValue(uid), "node": "w0",
	}}
}

// appOwner is a controller kube_pod_owner row. It deliberately never carries an
// argocd_tracking_id label: that label has no producer and is not read.
func appOwner(ns, pod, kind, name string) model.Sample {
	return model.Sample{Metric: model.Metric{
		"cluster": "c", "namespace": model.LabelValue(ns), "pod": model.LabelValue(pod),
		"owner_kind": model.LabelValue(kind), "owner_name": model.LabelValue(name),
		"owner_is_controller": "true",
	}}
}

// ctrlAnn is one kube_<controller>_annotations series: nameLabel is the family's
// resource-identity label (`deployment`, `statefulset`, …, `job_name`).
func ctrlAnn(nameLabel, ns, name, tracking string) model.Sample {
	m := model.Metric{
		"cluster": "c", "namespace": model.LabelValue(ns),
		model.LabelName(nameLabel): model.LabelValue(name),
	}
	if tracking != "" {
		m["annotation_argocd_argoproj_io_tracking_id"] = model.LabelValue(tracking)
	}
	return model.Sample{Metric: m}
}

// TestParseTopology_PodApplicationAttribute — the ArgoCD Application is joined
// from the pod's CONTROLLER's annotation_argocd_argoproj_io_tracking_id (segment
// before the first ":"), surfaced on the typed Application attribute (never
// labels); a value with no ":" is verbatim; an empty leading segment and an
// absent annotation both yield no Application.
func TestParseTopology_PodApplicationAttribute(t *testing.T) {
	podVec := sampleVec(
		appPod("shop", "checkout-1", "u1"), // full tracking-id
		appPod("shop", "bare-1", "u2"),     // tracking-id with no colon
		appPod("shop", "plain-1", "u3"),    // controller with no annotation
		appPod("shop", "colon-1", "u4"),    // tracking-id beginning with ":"
	)
	ownerVec := sampleVec(
		appOwner("shop", "checkout-1", "Deployment", "checkout"),
		appOwner("shop", "bare-1", "Deployment", "billing"),
		appOwner("shop", "plain-1", "Deployment", "plain"),
		appOwner("shop", "colon-1", "Deployment", "colon"),
	)
	deployVec := sampleVec(
		ctrlAnn("deployment", "shop", "checkout", "checkout:apps/Deployment:shop/checkout"),
		ctrlAnn("deployment", "shop", "billing", "billing"),
		ctrlAnn("deployment", "shop", "plain", ""),
		ctrlAnn("deployment", "shop", "colon", ":apps/Deployment:shop/x"),
	)

	tp := parseTopology(topologyVectors{ApplicationSource: ApplicationSourceAnnotation, Pod: podVec, PodOwner: ownerVec, DeploymentAnnotations: deployVec}, promql.LabelKeys{})
	byName := map[string]*graph.PodNode{}
	for _, p := range tp.Pods {
		byName[p.Name()] = p
	}

	assert.Equal(t, "checkout", byName["checkout-1"].Application(), "segment before the first ':'")
	assert.Equal(t, "billing", byName["bare-1"].Application(), "value with no ':' is verbatim")
	assert.Empty(t, byName["plain-1"].Application(), "controller with no annotation → no Application")
	assert.Empty(t, byName["colon-1"].Application(), "leading ':' → empty segment → no Application (absent, not present-but-empty)")

	// The tracking-id / application must NEVER leak into labels.
	for _, p := range tp.Pods {
		_, hasTrack := p.Labels()["annotation_argocd_argoproj_io_tracking_id"]
		_, hasLegacy := p.Labels()["argocd_tracking_id"]
		_, hasApp := p.Labels()["application"]
		assert.Falsef(t, hasTrack || hasLegacy || hasApp, "application must not appear in labels for pod %q", p.Name())
	}

	// Annotation families absent entirely → valid topology, no application.
	tp2 := parseTopology(topologyVectors{Pod: podVec, PodOwner: ownerVec}, promql.LabelKeys{})
	for _, p := range tp2.Pods {
		assert.Emptyf(t, p.Application(), "no annotation series → pod %q carries no application", p.Name())
		assert.NotNilf(t, p.Owner(), "pod %q keeps its controller owner", p.Name())
	}
}

// TestParseTopology_PodApplicationPerOwnerKind — every controller kind
// kube-state-metrics can describe resolves through its own annotation family.
// The Deployment case goes through the ReplicaSet skip, proving the join
// keys on the ALREADY-RESOLVED owner and needs no extra hop of its own.
func TestParseTopology_PodApplicationPerOwnerKind(t *testing.T) {
	v := topologyVectors{
		ApplicationSource: ApplicationSourceAnnotation,
		Pod: sampleVec(
			appPod("shop", "via-rs", "u1"),
			appPod("db", "mongo-0", "u2"),
			appPod("platform", "fluentd-x", "u3"),
			appPod("shop", "adhoc-1", "u4"),
		),
		PodOwner: sampleVec(
			appOwner("shop", "via-rs", "ReplicaSet", "checkout-7f9c"),
			appOwner("db", "mongo-0", "StatefulSet", "mongo"),
			appOwner("platform", "fluentd-x", "DaemonSet", "fluentd"),
			appOwner("shop", "adhoc-1", "ReplicaSet", "adhoc-rs"),
		),
		// via-rs' ReplicaSet resolves up to a Deployment; adhoc-rs is bare.
		ReplicaSetOwner: sampleVec(model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "shop", "replicaset": "checkout-7f9c",
			"owner_kind": "Deployment", "owner_name": "checkout",
		}}),
		DeploymentAnnotations:  sampleVec(ctrlAnn("deployment", "shop", "checkout", "storefront:apps/Deployment:shop/checkout")),
		StatefulSetAnnotations: sampleVec(ctrlAnn("statefulset", "db", "mongo", "mongo:apps/StatefulSet:db/mongo")),
		DaemonSetAnnotations:   sampleVec(ctrlAnn("daemonset", "platform", "fluentd", "logging:apps/DaemonSet:platform/fluentd")),
		ReplicaSetAnnotations:  sampleVec(ctrlAnn("replicaset", "shop", "adhoc-rs", "adhoc:apps/ReplicaSet:shop/adhoc-rs")),
	}

	tp := parseTopology(v, promql.LabelKeys{})
	got := map[string]string{}
	for _, p := range tp.Pods {
		got[p.Name()] = p.Application()
	}

	assert.Equal(t, map[string]string{
		"via-rs":    "storefront",
		"mongo-0":   "mongo",
		"fluentd-x": "logging",
		"adhoc-1":   "adhoc",
	}, got)
}

// TestParseTopology_PodApplicationCronJobHop — a CronJob-created Job carries no
// tracking-id of its own (the CronJob controller copies only
// spec.jobTemplate.metadata annotations), so the Application resolves one level
// up via kube_job_owner. The hop is resolution-only: the pod's owner attribute
// MUST still name the Job.
func TestParseTopology_PodApplicationCronJobHop(t *testing.T) {
	tp := parseTopology(topologyVectors{
		ApplicationSource: ApplicationSourceAnnotation,
		Pod:               sampleVec(appPod("batch", "nightly-28901-abc", "u1")),
		PodOwner:          sampleVec(appOwner("batch", "nightly-28901-abc", "Job", "nightly-28901")),
		JobOwner: sampleVec(model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "batch", "job_name": "nightly-28901",
			"owner_kind": "CronJob", "owner_name": "nightly", "owner_is_controller": "true",
		}}),
		CronJobAnnotations: sampleVec(ctrlAnn("cronjob", "batch", "nightly", "reports:batch/CronJob:batch/nightly")),
	}, promql.LabelKeys{})

	require.Len(t, tp.Pods, 1)
	assert.Equal(t, "reports", tp.Pods[0].Application(), "Application resolves through the CronJob hop")
	require.NotNil(t, tp.Pods[0].Owner())
	assert.Equal(t, graph.Owner{Kind: "Job", Name: "nightly-28901"}, *tp.Pods[0].Owner(),
		"the hop must not rewrite the owner attribute")
}

// TestParseTopology_PodApplicationJobOwnAnnotationWins — a Job ArgoCD manages
// directly keeps its own Application; the CronJob hop runs only on a miss
// ("nearest managed ancestor wins", as the ReplicaSet collapse implies).
func TestParseTopology_PodApplicationJobOwnAnnotationWins(t *testing.T) {
	tp := parseTopology(topologyVectors{
		ApplicationSource: ApplicationSourceAnnotation,
		Pod:               sampleVec(appPod("shop", "migrate-1-xyz", "u1")),
		PodOwner:          sampleVec(appOwner("shop", "migrate-1-xyz", "Job", "migrate-1")),
		JobOwner: sampleVec(model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "shop", "job_name": "migrate-1",
			"owner_kind": "CronJob", "owner_name": "nightly", "owner_is_controller": "true",
		}}),
		JobAnnotations:     sampleVec(ctrlAnn("job_name", "shop", "migrate-1", "migrations:batch/Job:shop/migrate-1")),
		CronJobAnnotations: sampleVec(ctrlAnn("cronjob", "shop", "nightly", "reports:batch/CronJob:shop/nightly")),
	}, promql.LabelKeys{})

	require.Len(t, tp.Pods, 1)
	assert.Equal(t, "migrations", tp.Pods[0].Application(), "the Job's own annotation wins over the CronJob's")
}

// TestParseTopology_PodApplicationJobOwnerNonController — kube_job_owner rows
// that are not the controller, or do not name a CronJob, must not be followed.
func TestParseTopology_PodApplicationJobOwnerNonController(t *testing.T) {
	jobOwner := func(kind, name, isController string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "batch", "job_name": "j1",
			"owner_kind": model.LabelValue(kind), "owner_name": model.LabelValue(name),
			"owner_is_controller": model.LabelValue(isController),
		}}
	}
	base := topologyVectors{
		ApplicationSource:  ApplicationSourceAnnotation,
		Pod:                sampleVec(appPod("batch", "j1-pod", "u1")),
		PodOwner:           sampleVec(appOwner("batch", "j1-pod", "Job", "j1")),
		CronJobAnnotations: sampleVec(ctrlAnn("cronjob", "batch", "nightly", "reports:batch/CronJob:batch/nightly")),
	}

	for _, tc := range []struct {
		name string
		row  model.Sample
	}{
		{"non-controller row", jobOwner("CronJob", "nightly", "false")},
		{"owner is not a CronJob", jobOwner("Workflow", "nightly", "true")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := base
			v.JobOwner = sampleVec(tc.row)
			tp := parseTopology(v, promql.LabelKeys{})
			require.Len(t, tp.Pods, 1)
			assert.Empty(t, tp.Pods[0].Application(), "the hop must not be followed")
		})
	}

	// Defensive collision: two controller CronJob owners → lexically smallest.
	v := base
	v.JobOwner = sampleVec(jobOwner("CronJob", "zeta", "true"), jobOwner("CronJob", "alpha", "true"))
	v.CronJobAnnotations = sampleVec(
		ctrlAnn("cronjob", "batch", "zeta", "zed:batch/CronJob:batch/zeta"),
		ctrlAnn("cronjob", "batch", "alpha", "aye:batch/CronJob:batch/alpha"),
	)
	tp := parseTopology(v, promql.LabelKeys{})
	require.Len(t, tp.Pods, 1)
	assert.Equal(t, "aye", tp.Pods[0].Application(), "lexically-smallest CronJob name wins")
}

// TestParseTopology_PodApplicationDeterministic — on a per-controller collision
// the lexically-smallest non-empty raw tracking-id wins, independent of vector
// order.
func TestParseTopology_PodApplicationDeterministic(t *testing.T) {
	pod := appPod("n", "p", "u")
	owner := appOwner("n", "p", "Deployment", "d")
	a := ctrlAnn("deployment", "n", "d", "alpha:apps/Deployment:n/alpha")
	b := ctrlAnn("deployment", "n", "d", "beta:apps/Deployment:n/beta")

	forward := parseTopology(topologyVectors{
		ApplicationSource: ApplicationSourceAnnotation,
		Pod:               sampleVec(pod), PodOwner: sampleVec(owner), DeploymentAnnotations: sampleVec(a, b),
	}, promql.LabelKeys{})
	reverse := parseTopology(topologyVectors{
		ApplicationSource: ApplicationSourceAnnotation,
		Pod:               sampleVec(pod), PodOwner: sampleVec(owner), DeploymentAnnotations: sampleVec(b, a),
	}, promql.LabelKeys{})

	require.Len(t, forward.Pods, 1)
	assert.Equal(t, "alpha", forward.Pods[0].Application(), "lexically-smallest tracking-id wins")
	assert.Equal(t, forward.Pods[0].Application(), reverse.Pods[0].Application(), "order-independent")
}

// TestParseTopology_PodApplicationNoControllerOwner — the Application is keyed
// on the controller owner, so a pod with none resolves nothing. This replaces
// the withdrawn "resolves from a non-controller row" case: with no pod-level
// label there is no source that can bypass the controller pick.
func TestParseTopology_PodApplicationNoControllerOwner(t *testing.T) {
	tp := parseTopology(topologyVectors{
		ApplicationSource: ApplicationSourceAnnotation,
		Pod:               sampleVec(appPod("shop", "checkout", "u1")),
		// Only a non-controller owner row exists.
		PodOwner: sampleVec(model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "shop", "pod": "checkout",
			"owner_kind": "Node", "owner_name": "w0", "owner_is_controller": "false",
		}}),
		DeploymentAnnotations: sampleVec(ctrlAnn("deployment", "shop", "checkout", "storefront:apps/Deployment:shop/checkout")),
	}, promql.LabelKeys{})

	require.Len(t, tp.Pods, 1)
	assert.Nil(t, tp.Pods[0].Owner(), "non-controller row must not set an owner")
	assert.Empty(t, tp.Pods[0].Application(), "no controller owner → no Application lookup")
}

// TestParseTopology_PodApplicationUnsupportedOwnerKind — an owner kind with no
// kube-state-metrics annotation family (a CRD controller, ReplicationController)
// keeps its owner, resolves no Application, and never fails the parse.
func TestParseTopology_PodApplicationUnsupportedOwnerKind(t *testing.T) {
	tp := parseTopology(topologyVectors{
		ApplicationSource: ApplicationSourceAnnotation,
		Pod:               sampleVec(appPod("shop", "canary-1", "u1"), appPod("shop", "legacy-1", "u2")),
		PodOwner: sampleVec(
			appOwner("shop", "canary-1", "Rollout", "canary"),
			appOwner("shop", "legacy-1", "ReplicationController", "legacy"),
		),
		DeploymentAnnotations: sampleVec(ctrlAnn("deployment", "shop", "canary", "nope:apps/Deployment:shop/canary")),
	}, promql.LabelKeys{})

	require.Len(t, tp.Pods, 2)
	for _, p := range tp.Pods {
		require.NotNilf(t, p.Owner(), "pod %q keeps its owner", p.Name())
		assert.Emptyf(t, p.Application(), "pod %q resolves no Application", p.Name())
	}
}

// TestParseTopology_PodLevelTrackingIDIgnored — a populated argocd_tracking_id
// on kube_pod_owner is NOT a source. The label has no stock producer, so a
// deployment still synthesising it must not resolve an Application from it.
func TestParseTopology_PodLevelTrackingIDIgnored(t *testing.T) {
	forEachSource(t, testParseTopology_PodLevelTrackingIDIgnored)
}

func testParseTopology_PodLevelTrackingIDIgnored(t *testing.T, source ApplicationSource) {
	owner := appOwner("shop", "checkout-1", "Deployment", "checkout")
	owner.Metric["argocd_tracking_id"] = "legacy:apps/Deployment:shop/checkout"

	tp := parseTopology(topologyVectors{
		ApplicationSource: source,
		Pod:               sampleVec(appPod("shop", "checkout-1", "u1")),
		PodOwner:          sampleVec(owner),
	}, promql.LabelKeys{})

	require.Len(t, tp.Pods, 1)
	assert.Empty(t, tp.Pods[0].Application(),
		"the pod-level label is not read; only the controller's own metadata is")
	_, hasTrack := tp.Pods[0].Labels()["argocd_tracking_id"]
	assert.False(t, hasTrack, "the label must not leak into labels either")
}

// TestParseTopology_NoServiceSeriesYieldsEmptyIndexes — absence of
// service/endpointslice series (KSM without those resources) yields empty
// indexes and never errors.
func TestParseTopology_NoServiceSeriesYieldsEmptyIndexes(t *testing.T) {
	podVec := sampleVec(model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "n", "pod": "p", "uid": "u", "node": "w"}})
	tp := parseTopology(topologyVectors{Pod: podVec}, promql.LabelKeys{})
	assert.Empty(t, tp.ServicesByNameNS)
	assert.Empty(t, tp.EndpointsByService)
}

// TestParseTopology_PVCStorageClass — StorageClass resolution from
// kube_persistentvolumeclaim_info, joined on (cluster, namespace, claim) to PVC
// nodes that already exist (from the binding metric). Covers: resolved (never a
// label), no matching info series (empty), and the info metric absent entirely
// (all empty, build succeeds).
func TestParseTopology_PVCStorageClass(t *testing.T) {
	binding := func(cluster, ns, pod, claim string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": model.LabelValue(cluster), "namespace": model.LabelValue(ns),
			"pod": model.LabelValue(pod), "persistentvolumeclaim": model.LabelValue(claim),
		}}
	}
	info := func(cluster, ns, claim, sc string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": model.LabelValue(cluster), "namespace": model.LabelValue(ns),
			"persistentvolumeclaim": model.LabelValue(claim), "storageclass": model.LabelValue(sc),
		}}
	}

	pvcVec := sampleVec(
		binding("c-a", "db", "mongo-0", "data-mongo-0"), // matched by info → gp3
		binding("c-a", "db", "redis-0", "data-redis-0"), // no matching info → empty
	)
	infoVec := sampleVec(info("c-a", "db", "data-mongo-0", "gp3"))

	tp := parseTopology(topologyVectors{PVC: pvcVec, PVCInfo: infoVec}, promql.LabelKeys{})
	byID := map[string]*graph.PVCNode{}
	for _, p := range tp.PVCs {
		byID[p.ID()] = p
	}

	mongo := byID["c-a/db/data-mongo-0"]
	require.NotNil(t, mongo)
	assert.Equal(t, "gp3", mongo.StorageClass(), "storageclass resolved from kube_persistentvolumeclaim_info")
	_, hasLabel := mongo.Labels()["storageclass"]
	assert.False(t, hasLabel, "storageclass must NEVER appear in labels")

	redis := byID["c-a/db/data-redis-0"]
	require.NotNil(t, redis)
	assert.Empty(t, redis.StorageClass(), "PVC with no matching info series carries empty StorageClass")

	// Info metric absent entirely → every PVC empty, build still succeeds.
	tp2 := parseTopology(topologyVectors{PVC: pvcVec}, promql.LabelKeys{})
	require.Len(t, tp2.PVCs, 2)
	for _, p := range tp2.PVCs {
		assert.Emptyf(t, p.StorageClass(), "no info series → PVC %q must be empty", p.ID())
	}
}

// TestParseTopology_PVCStorageClassDeterministic — a duplicate
// (cluster, namespace, claim) in kube_persistentvolumeclaim_info resolves to the
// lexically-smallest storageclass regardless of upstream vector order.
func TestParseTopology_PVCStorageClassDeterministic(t *testing.T) {
	binding := model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "n", "pod": "p", "persistentvolumeclaim": "claim"}}
	scGP3 := model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "n", "persistentvolumeclaim": "claim", "storageclass": "gp3"}}
	scGP2 := model.Sample{Metric: model.Metric{"cluster": "c", "namespace": "n", "persistentvolumeclaim": "claim", "storageclass": "gp2"}}

	fwd := parseTopology(topologyVectors{PVC: sampleVec(binding), PVCInfo: sampleVec(scGP3, scGP2)}, promql.LabelKeys{})
	rev := parseTopology(topologyVectors{PVC: sampleVec(binding), PVCInfo: sampleVec(scGP2, scGP3)}, promql.LabelKeys{})
	require.Len(t, fwd.PVCs, 1)
	require.Len(t, rev.PVCs, 1)
	assert.Equal(t, "gp2", fwd.PVCs[0].StorageClass(), "lexically-smallest storageclass wins")
	assert.Equal(t, fwd.PVCs[0].StorageClass(), rev.PVCs[0].StorageClass(), "order-independent")
}

// TestParseTopology_PVCApplicationAttribute — the PVC ArgoCD Application is
// parsed from the annotation_argocd_argoproj_io_tracking_id label on
// kube_persistentvolumeclaim_annotations (segment before the first ":"), joined
// on (cluster, namespace, claim) and surfaced on the typed Application attribute
// (never labels). Covers: full tracking-id, no-colon verbatim, absent → empty,
// empty leading segment → empty, and the annotation metric absent entirely.
func TestParseTopology_PVCApplicationAttribute(t *testing.T) {
	binding := func(ns, claim string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": model.LabelValue(ns), "pod": "p",
			"persistentvolumeclaim": model.LabelValue(claim),
		}}
	}
	ann := func(ns, claim, tracking string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": model.LabelValue(ns),
			"persistentvolumeclaim":                     model.LabelValue(claim),
			"annotation_argocd_argoproj_io_tracking_id": model.LabelValue(tracking),
		}}
	}

	pvcVec := sampleVec(
		binding("db", "data-mongo"), // full tracking-id → mongo
		binding("db", "data-redis"), // no-colon verbatim → cache
		binding("db", "data-plain"), // no annotation → empty
		binding("db", "data-colon"), // leading ":" → empty segment → empty
	)
	annVec := sampleVec(
		ann("db", "data-mongo", "mongo:apps/StatefulSet:db/mongo"),
		ann("db", "data-redis", "cache"),
		ann("db", "data-colon", ":apps/Deployment:db/x"),
	)

	tp := parseTopology(topologyVectors{ApplicationSource: ApplicationSourceAnnotation, PVC: pvcVec, PVCAnnotations: annVec}, promql.LabelKeys{})
	byID := map[string]*graph.PVCNode{}
	for _, p := range tp.PVCs {
		byID[p.ID()] = p
	}

	assert.Equal(t, "mongo", byID["c/db/data-mongo"].Application(), "segment before the first ':'")
	assert.Equal(t, "cache", byID["c/db/data-redis"].Application(), "value with no ':' is verbatim")
	assert.Empty(t, byID["c/db/data-plain"].Application(), "no annotation → empty Application")
	assert.Empty(t, byID["c/db/data-colon"].Application(), "leading ':' → empty segment → no Application")

	for _, p := range tp.PVCs {
		_, hasTrack := p.Labels()["annotation_argocd_argoproj_io_tracking_id"]
		_, hasApp := p.Labels()["application"]
		assert.Falsef(t, hasTrack || hasApp, "application must not appear in labels for PVC %q", p.ID())
	}

	// Annotation metric absent entirely → valid topology, no application.
	tp2 := parseTopology(topologyVectors{PVC: pvcVec}, promql.LabelKeys{})
	for _, p := range tp2.PVCs {
		assert.Emptyf(t, p.Application(), "no annotation series → PVC %q carries no application", p.ID())
	}
}

// TestPVCInheritedApps — the pure inheritance helper: per PVC, the
// lexically-smallest non-empty ArgoCD Application among its mounting pods,
// order-independent; a PVC whose mounting pods carry no Application is absent.
func TestPVCInheritedApps(t *testing.T) {
	bindings := []PodPVCBinding{
		{PodID: "c/uA", PVCID: "c/ns/X"},
		{PodID: "c/uB", PVCID: "c/ns/X"},
		{PodID: "c/uC", PVCID: "c/ns/Y"},
	}
	// uA→b-app, uB→a-app both mount X; uC (no app) mounts Y.
	podApp := map[string]string{"c/uA": "b-app", "c/uB": "a-app"}

	got := pvcInheritedApps(bindings, podApp)
	assert.Equal(t, "a-app", got["c/ns/X"], "lexically-smallest non-empty mounting-pod app wins")
	_, hasY := got["c/ns/Y"]
	assert.False(t, hasY, "PVC whose only mounting pod has no app gets no inherited app")

	rev := pvcInheritedApps([]PodPVCBinding{bindings[2], bindings[1], bindings[0]}, podApp)
	assert.Equal(t, got, rev, "result independent of binding order")
}

// TestParseTopology_PVCInheritsApplicationFromMountingPod — end-to-end: an
// app-less PVC inherits the lexically-smallest Application of the pods that
// mount it; a PVC with its own annotation keeps it (own wins); a PVC whose
// only mounting pod has no Application stays app-less; the inherited value never
// leaks into labels.
func TestParseTopology_PVCInheritsApplicationFromMountingPod(t *testing.T) {
	podInfo := func(name, uid string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "shop",
			"pod": model.LabelValue(name), "uid": model.LabelValue(uid), "node": "w0",
		}}
	}
	mount := func(name, claim string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "shop",
			"pod": model.LabelValue(name), "persistentvolumeclaim": model.LabelValue(claim),
		}}
	}
	pvcAnn := func(claim, tracking string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "shop",
			"persistentvolumeclaim":                     model.LabelValue(claim),
			"annotation_argocd_argoproj_io_tracking_id": model.LabelValue(tracking),
		}}
	}

	podVec := sampleVec(
		podInfo("checkout-a", "ua"), // app checkout
		podInfo("checkout-b", "ub"), // app billing (billing < checkout)
		podInfo("noapp", "un"),      // no app
		podInfo("declarer", "ud"),   // app web; mounts a PVC carrying its OWN annotation
	)
	// Each pod sits under its own Deployment; the Application comes from that
	// Deployment's annotation, never from the pod.
	ownerVec := sampleVec(
		appOwner("shop", "checkout-a", "Deployment", "checkout"),
		appOwner("shop", "checkout-b", "Deployment", "billing"),
		appOwner("shop", "noapp", "Deployment", "noapp"),
		appOwner("shop", "declarer", "Deployment", "web"),
	)
	deployVec := sampleVec(
		ctrlAnn("deployment", "shop", "checkout", "checkout:apps/Deployment:shop/checkout"),
		ctrlAnn("deployment", "shop", "billing", "billing:apps/Deployment:shop/billing"),
		ctrlAnn("deployment", "shop", "web", "web:apps/Deployment:shop/web"),
	)
	// shared:   mounted by checkout-a (checkout) + checkout-b (billing) → inherits billing
	// lonely:   mounted by noapp only → stays app-less
	// declared: mounted by declarer (web) but has own annotation mongo → keeps mongo
	pvcVec := sampleVec(
		mount("checkout-a", "shared"),
		mount("checkout-b", "shared"),
		mount("noapp", "lonely"),
		mount("declarer", "declared"),
	)
	annVec := sampleVec(
		pvcAnn("declared", "mongo:apps/StatefulSet:shop/mongo"),
	)

	tp := parseTopology(topologyVectors{
		ApplicationSource: ApplicationSourceAnnotation,
		Pod:               podVec, PodOwner: ownerVec, DeploymentAnnotations: deployVec,
		PVC: pvcVec, PVCAnnotations: annVec,
	}, promql.LabelKeys{})
	byID := map[string]*graph.PVCNode{}
	for _, p := range tp.PVCs {
		byID[p.ID()] = p
	}

	require.Contains(t, byID, "c/shop/shared")
	require.Contains(t, byID, "c/shop/lonely")
	require.Contains(t, byID, "c/shop/declared")
	assert.Equal(t, "billing", byID["c/shop/shared"].Application(), "app-less PVC inherits lexically-smallest mounting-pod Application")
	assert.Empty(t, byID["c/shop/lonely"].Application(), "PVC whose only mounting pod has no Application stays app-less")
	assert.Equal(t, "mongo", byID["c/shop/declared"].Application(), "PVC's own annotation wins over inheritance")

	_, hasApp := byID["c/shop/shared"].Labels()["application"]
	assert.False(t, hasApp, "inherited application must not appear in labels")
}

// TestResolveServiceApplications — the (cluster, namespace, service) → ArgoCD
// Application index from kube_service_annotations: parse before ":", no-colon
// verbatim, empty leading segment dropped, lexically-smallest tracking-id wins
// on collision, missing cluster bucketed to "unknown", and parseTopology
// surfaces the index on Topology.ServiceApplications.
func TestResolveServiceApplications(t *testing.T) {
	ann := func(cluster, ns, svc, tracking string) model.Sample {
		m := model.Metric{"namespace": model.LabelValue(ns), "service": model.LabelValue(svc)}
		if cluster != "" {
			m["cluster"] = model.LabelValue(cluster)
		}
		if tracking != "" {
			m["annotation_argocd_argoproj_io_tracking_id"] = model.LabelValue(tracking)
		}
		return model.Sample{Metric: m}
	}

	got := resolveServiceApplications(ApplicationSourceAnnotation, topologyVectors{ApplicationSource: ApplicationSourceAnnotation, ServiceAnnotations: sampleVec(
		ann("c", "shop", "checkout", "checkout:apps/Deployment:shop/checkout"),
		ann("c", "shop", "web", "web"),             // no colon → verbatim
		ann("c", "shop", "noapp", ""),              // no annotation → absent
		ann("c", "shop", "colon", ":apps/x"),       // empty leading segment → dropped
		ann("", "shop", "orphan", "orphan:apps/x"), // missing cluster → "unknown"
	)}, newClusterResolver(promql.LabelKeys{}))

	assert.Equal(t, "checkout", got[serviceKey{"c", "shop", "checkout"}])
	assert.Equal(t, "web", got[serviceKey{"c", "shop", "web"}])
	assert.Equal(t, "orphan", got[serviceKey{"unknown", "shop", "orphan"}], "missing cluster bucketed to unknown")
	_, hasNoApp := got[serviceKey{"c", "shop", "noapp"}]
	_, hasColon := got[serviceKey{"c", "shop", "colon"}]
	assert.False(t, hasNoApp, "absent annotation → no entry")
	assert.False(t, hasColon, "empty leading segment → no entry")

	// Collision: lexically-smallest raw tracking-id wins, order-independent.
	fwd := resolveServiceApplications(ApplicationSourceAnnotation, topologyVectors{ApplicationSource: ApplicationSourceAnnotation, ServiceAnnotations: sampleVec(
		ann("c", "n", "s", "beta:apps/x"), ann("c", "n", "s", "alpha:apps/x"),
	)}, newClusterResolver(promql.LabelKeys{}))
	rev := resolveServiceApplications(ApplicationSourceAnnotation, topologyVectors{ApplicationSource: ApplicationSourceAnnotation, ServiceAnnotations: sampleVec(
		ann("c", "n", "s", "alpha:apps/x"), ann("c", "n", "s", "beta:apps/x"),
	)}, newClusterResolver(promql.LabelKeys{}))
	assert.Equal(t, "alpha", fwd[serviceKey{"c", "n", "s"}], "lexically-smallest tracking-id wins")
	assert.Equal(t, fwd[serviceKey{"c", "n", "s"}], rev[serviceKey{"c", "n", "s"}], "order-independent")

	// parseTopology surfaces the index on Topology.ServiceApplications.
	tp := parseTopology(topologyVectors{ApplicationSource: ApplicationSourceAnnotation, ServiceAnnotations: sampleVec(
		ann("c", "shop", "checkout", "checkout:apps/Deployment:shop/checkout"),
	)}, promql.LabelKeys{})
	assert.Equal(t, "checkout", tp.ServiceApplications[serviceKey{"c", "shop", "checkout"}])
}

// TestResolveApplications_MalformedSiblingDoesNotSuppressValid — when one series
// for a key has an empty leading segment (":apps/...", which derives to "") and a
// sibling is valid, the valid Application must survive. The malformed value sorts
// lexically below the valid one (':' = 0x3A < letters), so a naive smallest-raw
// pick would let it win and then drop the key — this guards against that.
func TestResolveApplications_MalformedSiblingDoesNotSuppressValid(t *testing.T) {
	ann := func(svc, tracking string) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": "c", "namespace": "shop", "service": model.LabelValue(svc),
			"annotation_argocd_argoproj_io_tracking_id": model.LabelValue(tracking),
		}}
	}
	fwd := resolveServiceApplications(ApplicationSourceAnnotation, topologyVectors{ApplicationSource: ApplicationSourceAnnotation, ServiceAnnotations: sampleVec(
		ann("checkout", ":apps/Deployment:shop/x"),                // malformed: empty leading segment
		ann("checkout", "checkout:apps/Deployment:shop/checkout"), // valid
	)}, newClusterResolver(promql.LabelKeys{}))
	rev := resolveServiceApplications(ApplicationSourceAnnotation, topologyVectors{ApplicationSource: ApplicationSourceAnnotation, ServiceAnnotations: sampleVec(
		ann("checkout", "checkout:apps/Deployment:shop/checkout"),
		ann("checkout", ":apps/Deployment:shop/x"),
	)}, newClusterResolver(promql.LabelKeys{}))
	assert.Equal(t, "checkout", fwd[serviceKey{"c", "shop", "checkout"}], "valid Application survives a malformed sibling")
	assert.Equal(t, fwd[serviceKey{"c", "shop", "checkout"}], rev[serviceKey{"c", "shop", "checkout"}], "order-independent")
}

// TestResolveJobCronJobOwners_QuerySelectorIsOutputPreserving pins that the
// rows the kube_job_owner fixed selector will exclude are already invisible to
// the reader: owner_kind!="CronJob", owner_is_controller!="true", and a row
// missing owner_is_controller. They are dropped before mc.bucket, so even the
// missing-cluster tally is identical to a vector that never contained them.
func TestResolveJobCronJobOwners_QuerySelectorIsOutputPreserving(t *testing.T) {
	row := func(cluster, job, ownerKind, ownerName, isController string, includeController bool) model.Sample {
		m := model.Metric{
			"namespace":  "batch",
			"job_name":   model.LabelValue(job),
			"owner_kind": model.LabelValue(ownerKind),
			"owner_name": model.LabelValue(ownerName),
		}
		if cluster != "" {
			m["cluster"] = model.LabelValue(cluster)
		}
		if includeController {
			m["owner_is_controller"] = model.LabelValue(isController)
		}
		return model.Sample{Metric: m}
	}

	admitted := []model.Sample{
		row("c", "nightly-1", "CronJob", "nightly", "true", true),
		row("", "orphan-1", "CronJob", "orphan", "true", true), // missing cluster → tally
	}
	excluded := []model.Sample{
		row("c", "ci-1", "Job", "parent", "true", true),            // owner_kind="Job"
		row("c", "nightly-2", "CronJob", "nightly", "false", true), // owner_is_controller="false"
		row("c", "nightly-3", "CronJob", "nightly", "", false),     // missing owner_is_controller
		row("", "ghost-1", "Job", "x", "true", true),               // excluded + missing cluster → must not tally
	}

	mcFull, mcKept := newClusterResolver(promql.LabelKeys{}), newClusterResolver(promql.LabelKeys{})
	gotFull := resolveJobCronJobOwners(sampleVec(slices.Concat(admitted, excluded)...), mcFull)
	gotKept := resolveJobCronJobOwners(sampleVec(admitted...), mcKept)

	require.NotEmpty(t, gotKept, "sanity: admitted CronJob-controller rows must resolve")
	assert.Equal(t, gotKept, gotFull, "rows the selector excludes must not change the index")
	assert.Equal(t, mcKept, mcFull, "excluded rows must not reach mc.bucket")
}

// TestResolveApplications_TrackingIDPresenceIsOutputPreserving pins the same
// property for the six controller-annotation families: empty-tracking-id and
// absent-tracking-id series are skipped before keyOf, so they never reach
// mc.bucket. The index and the tally match a vector that only held the
// annotated series.
func TestResolveApplications_TrackingIDPresenceIsOutputPreserving(t *testing.T) {
	ann := func(nameLabel, cluster, ns, name, tracking string, includeTracking bool) model.Sample {
		m := model.Metric{
			"namespace":                model.LabelValue(ns),
			model.LabelName(nameLabel): model.LabelValue(name),
		}
		if cluster != "" {
			m["cluster"] = model.LabelValue(cluster)
		}
		if includeTracking {
			m["annotation_argocd_argoproj_io_tracking_id"] = model.LabelValue(tracking)
		}
		return model.Sample{Metric: m}
	}

	const src = ApplicationSourceAnnotation
	for _, f := range src.families().controllers {
		t.Run(string(f.query), func(t *testing.T) {
			set := func(v *topologyVectors, vec model.Vector) { *f.slot(v) = vec }
			nameLabel := string(f.nameLabel)

			admitted := []model.Sample{
				ann(nameLabel, "c", "shop", "checkout", "checkout:apps/x", true),
				ann(nameLabel, "", "shop", "orphan", "orphan:apps/x", true), // missing cluster → tally
			}
			excluded := []model.Sample{
				ann(nameLabel, "c", "shop", "empty", "", true),   // empty tracking-id
				ann(nameLabel, "c", "shop", "absent", "", false), // absent tracking-id
				ann(nameLabel, "", "shop", "ghost", "", true),    // empty + missing cluster → must not tally
				ann(nameLabel, "", "shop", "ghost2", "", false),  // absent + missing cluster → must not tally
			}

			var full, kept topologyVectors
			set(&full, sampleVec(slices.Concat(admitted, excluded)...))
			set(&kept, sampleVec(admitted...))

			mcFull, mcKept := newClusterResolver(promql.LabelKeys{}), newClusterResolver(promql.LabelKeys{})
			gotFull := resolveControllerApplications(src, full, mcFull)
			gotKept := resolveControllerApplications(src, kept, mcKept)

			require.NotEmpty(t, gotKept, "sanity: annotated series must resolve")
			assert.Equal(t, gotKept, gotFull, "un-annotated series must not change the index")
			assert.Equal(t, mcKept, mcFull, "un-annotated series must not reach mc.bucket")
		})
	}
}

// TestParseTopology_NodeReadyStatusAttribute — kube_node_status_condition's
// active condition="Ready" row sets each K8s node's typed ready_status:
// true→Ready, false→NotReady, unknown→Unknown. A node with no Ready series omits
// the attribute (distinct from "Unknown"), a non-Ready condition is ignored, and
// the status never leaks into labels. The metric is optional.
func TestParseTopology_NodeReadyStatusAttribute(t *testing.T) {
	node := func(name string) model.Sample {
		return model.Sample{Metric: model.Metric{"cluster": "c", "node": model.LabelValue(name)}}
	}
	// One series per status; value 1 = active. condition="Ready".
	cond := func(name, status string, val model.SampleValue) model.Sample {
		return model.Sample{
			Metric: model.Metric{
				"cluster": "c", "node": model.LabelValue(name),
				"condition": "Ready", "status": model.LabelValue(status),
			},
			Value: val,
		}
	}
	nodeVec := sampleVec(node("ready-0"), node("notready-0"), node("unknown-0"), node("nocond-0"))
	condVec := sampleVec(
		cond("ready-0", "true", 1), cond("ready-0", "false", 0), cond("ready-0", "unknown", 0),
		cond("notready-0", "true", 0), cond("notready-0", "false", 1), cond("notready-0", "unknown", 0),
		cond("unknown-0", "true", 0), cond("unknown-0", "false", 0), cond("unknown-0", "unknown", 1),
		// nocond-0 has only a non-Ready condition active → ready_status must stay empty.
		model.Sample{Metric: model.Metric{"cluster": "c", "node": "nocond-0", "condition": "MemoryPressure", "status": "true"}, Value: 1},
	)

	tp := parseTopology(topologyVectors{Node: nodeVec, NodeStatus: condVec}, promql.LabelKeys{})
	byName := map[string]*graph.K8sNode{}
	for _, n := range tp.Nodes {
		byName[n.Name()] = n
	}

	assert.Equal(t, graph.ReadyStatusReady, byName["ready-0"].ReadyStatus())
	assert.Equal(t, graph.ReadyStatusNotReady, byName["notready-0"].ReadyStatus())
	assert.Equal(t, graph.ReadyStatusUnknown, byName["unknown-0"].ReadyStatus(), "kubelet-lost Unknown is a real value")
	assert.Empty(t, byName["nocond-0"].ReadyStatus(), "no Ready series (only MemoryPressure) → ready_status omitted, distinct from Unknown")

	// ready status must NEVER leak into labels.
	for _, n := range tp.Nodes {
		for k := range n.Labels() {
			assert.NotContainsf(t, []string{"ready_status", "status", "condition", "ready"}, k,
				"ready status must not appear in labels for node %q", n.Name())
		}
	}

	// Metric absent entirely → valid topology, no ready_status.
	tp2 := parseTopology(topologyVectors{Node: nodeVec}, promql.LabelKeys{})
	for _, n := range tp2.Nodes {
		assert.Emptyf(t, n.ReadyStatus(), "no status series → node %q omits ready_status", n.Name())
	}
}

// TestParseTopology_NodeReadyStatusNoActiveRowOmitted — when no condition="Ready"
// row is active (all value 0, a pathological scrape), the node omits ready_status
// rather than picking an inactive row.
func TestParseTopology_NodeReadyStatusNoActiveRowOmitted(t *testing.T) {
	nodeVec := sampleVec(model.Sample{Metric: model.Metric{"cluster": "c", "node": "w0"}})
	condVec := sampleVec(
		model.Sample{Metric: model.Metric{"cluster": "c", "node": "w0", "condition": "Ready", "status": "true"}, Value: 0},
		model.Sample{Metric: model.Metric{"cluster": "c", "node": "w0", "condition": "Ready", "status": "false"}, Value: 0},
	)
	tp := parseTopology(topologyVectors{Node: nodeVec, NodeStatus: condVec}, promql.LabelKeys{})
	require.Len(t, tp.Nodes, 1)
	assert.Empty(t, tp.Nodes[0].ReadyStatus(), "no active (value==1) row → ready_status omitted")
}

// TestParseTopology_NodeReadyStatusCaseInsensitive — the `status` label casing
// is NOT pinned by the KSM-shaped contract. Stock kube-state-metrics lowercases
// it (addConditionMetrics → strings.ToLower → "true"/"false"/"unknown"), but an
// exporter that re-publishes the raw Kubernetes v1.ConditionStatus enum verbatim
// emits the capitalised "True"/"False"/"Unknown". The resolver MUST accept both
// (real-world bug: every node's ready_status was silently dropped because the
// upstream carried "True").
func TestParseTopology_NodeReadyStatusCaseInsensitive(t *testing.T) {
	node := func(name string) model.Sample {
		return model.Sample{Metric: model.Metric{"cluster": "c", "node": model.LabelValue(name)}}
	}
	cond := func(name, status string, val model.SampleValue) model.Sample {
		return model.Sample{Metric: model.Metric{
			"cluster": "c", "node": model.LabelValue(name),
			"condition": "Ready", "status": model.LabelValue(status),
		}, Value: val}
	}
	nodeVec := sampleVec(node("ready-0"), node("notready-0"), node("unknown-0"))
	// Capitalised raw-enum casing (k8s v1.ConditionStatus), not KSM lowercase.
	condVec := sampleVec(
		cond("ready-0", "True", 1), cond("ready-0", "False", 0), cond("ready-0", "Unknown", 0),
		cond("notready-0", "True", 0), cond("notready-0", "False", 1), cond("notready-0", "Unknown", 0),
		cond("unknown-0", "True", 0), cond("unknown-0", "False", 0), cond("unknown-0", "Unknown", 1),
	)
	tp := parseTopology(topologyVectors{Node: nodeVec, NodeStatus: condVec}, promql.LabelKeys{})
	byName := map[string]*graph.K8sNode{}
	for _, n := range tp.Nodes {
		byName[n.Name()] = n
	}
	assert.Equal(t, graph.ReadyStatusReady, byName["ready-0"].ReadyStatus(), `"True" → Ready`)
	assert.Equal(t, graph.ReadyStatusNotReady, byName["notready-0"].ReadyStatus(), `"False" → NotReady`)
	assert.Equal(t, graph.ReadyStatusUnknown, byName["unknown-0"].ReadyStatus(), `"Unknown" → Unknown`)
}

// TestParseTopology_NodeReadyStatusOrderFree — the active-row pick and the
// defensive multi-active tie-break are pure functions of the data, independent
// of upstream vector order.
func TestParseTopology_NodeReadyStatusOrderFree(t *testing.T) {
	node := model.Sample{Metric: model.Metric{"cluster": "c", "node": "w0"}}
	r := func(status string, v model.SampleValue) model.Sample {
		return model.Sample{Metric: model.Metric{"cluster": "c", "node": "w0", "condition": "Ready", "status": model.LabelValue(status)}, Value: v}
	}

	fwd := parseTopology(topologyVectors{Node: sampleVec(node), NodeStatus: sampleVec(r("true", 0), r("unknown", 1), r("false", 0))}, promql.LabelKeys{})
	rev := parseTopology(topologyVectors{Node: sampleVec(node), NodeStatus: sampleVec(r("false", 0), r("unknown", 1), r("true", 0))}, promql.LabelKeys{})
	require.Len(t, fwd.Nodes, 1)
	require.Len(t, rev.Nodes, 1)
	assert.Equal(t, graph.ReadyStatusUnknown, fwd.Nodes[0].ReadyStatus())
	assert.Equal(t, fwd.Nodes[0].ReadyStatus(), rev.Nodes[0].ReadyStatus(), "active-row pick is order-independent")

	// Defensive multi-active tie (correct KSM never emits this): lexically-
	// smallest status label wins → "false" → NotReady, regardless of order.
	tieF := parseTopology(topologyVectors{Node: sampleVec(node), NodeStatus: sampleVec(r("true", 1), r("false", 1))}, promql.LabelKeys{})
	tieR := parseTopology(topologyVectors{Node: sampleVec(node), NodeStatus: sampleVec(r("false", 1), r("true", 1))}, promql.LabelKeys{})
	require.Len(t, tieF.Nodes, 1)
	require.Len(t, tieR.Nodes, 1)
	assert.Equal(t, graph.ReadyStatusNotReady, tieF.Nodes[0].ReadyStatus(), "multi-active tie → lexically-smallest status (false) wins")
	assert.Equal(t, tieF.Nodes[0].ReadyStatus(), tieR.Nodes[0].ReadyStatus(), "tie-break is order-free")
}

// TestParseTopology_NodeReadyStatusMissingClusterDoesNotJoin — a status row
// whose cluster label is missing buckets to "unknown" and must NOT enrich a
// real-cluster node (same (cluster, node)-join fragility as IPs/labels).
func TestParseTopology_NodeReadyStatusMissingClusterDoesNotJoin(t *testing.T) {
	nodeVec := sampleVec(model.Sample{Metric: model.Metric{"cluster": "prod", "node": "w0"}})
	condVec := sampleVec(model.Sample{Metric: model.Metric{"node": "w0", "condition": "Ready", "status": "true"}, Value: 1})
	tp := parseTopology(topologyVectors{Node: nodeVec, NodeStatus: condVec}, promql.LabelKeys{})
	require.Len(t, tp.Nodes, 1)
	assert.Equal(t, "prod/w0", tp.Nodes[0].ID())
	assert.Empty(t, tp.Nodes[0].ReadyStatus(), "status row missing cluster label buckets to unknown; does not join the prod node")
}
