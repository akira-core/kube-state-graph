package promql

import "slices"

// Family classifies a Query by the upstream metric family it belongs to. It is
// the routing counterpart of queryDims: queryDims decides which request
// dimension narrows a query, Family decides which upstream installation is
// asked to answer it (see the upstream-backend-routing capability).
//
// The two are deliberately separate contracts. A deployment may ingest the
// NetApp Harvest series into a different VictoriaMetrics installation from the
// kube-state-metrics series without that changing one character of either
// query string.
type Family string

const (
	// FamilyKSM is every kube-state-metrics `kube_*` series — pod, node,
	// claim, Service, EndpointSlice, owner and controller-annotation.
	FamilyKSM Family = "ksm"
	// FamilyKubelet is the kubelet volume-stats pair, the cAdvisor queries of
	// the node pod usage range path, and the pressure and node detail reads,
	// which also read node_exporter's node_pressure_* series. Separate from
	// KSM because these come from their own scrape jobs, which a deployment
	// may route elsewhere.
	FamilyKubelet Family = "kubelet"
	// FamilyHarvest is every NetApp Harvest series. This is the split the
	// routing capability exists for: ONTAP metrics commonly land in their own
	// installation.
	FamilyHarvest Family = "harvest"
	// FamilyServiceGraph is the three traces_service_graph_* series.
	FamilyServiceGraph Family = "servicegraph"
	// FamilyProbe is the up{} store-health probe.
	FamilyProbe Family = "probe"
	// FamilyAlerts is the ALERTS series of the alert overlay. It is OPTIONAL:
	// a routing table serving it on no backend is valid, the leg is simply
	// not issued, and no node carries `data.alerts`. Requiring it would break
	// every backends file written before the overlay existed.
	FamilyAlerts Family = "alerts"
)

// Families lists every declared family in a fixed order. It is the set a
// routing table validates a declared family NAME against, and the set
// SingleBackendTable serves in full.
//
// It is NOT the set a table must cover — that is requiredFamilies. The two
// differ by exactly FamilyAlerts.
var Families = []Family{
	FamilyKSM,
	FamilyKubelet,
	FamilyHarvest,
	FamilyServiceGraph,
	FamilyProbe,
	FamilyAlerts,
}

// requiredFamilies is the subset of Families a routing table MUST cover. A
// required family served by no backend is a configuration error, because its
// queries would have nowhere to go and the resulting empty vector is
// indistinguishable from a genuinely empty estate.
//
// FamilyAlerts is deliberately absent: an unserved optional family is the
// documented normal state, not a misconfiguration.

var requiredFamilies = []Family{
	FamilyKSM,
	FamilyKubelet,
	FamilyHarvest,
	FamilyServiceGraph,
	FamilyProbe,
}

// RequiredFamilies returns the families a routing table must cover, in the
// fixed order of Families. Exported so a configuration layer can report the
// requirement without restating the set.
func RequiredFamilies() []Family { return slices.Clone(requiredFamilies) }

// Optional reports whether a table may leave family f served by no backend.
func (f Family) Optional() bool {
	for _, req := range requiredFamilies {
		if f == req {
			return false
		}
	}
	return true
}

// ParseFamily resolves a configured family name. The bool reports whether the
// name is one of Families; an unknown name is a validation error at the
// configuration boundary, never a silent no-op.
func ParseFamily(s string) (Family, bool) {
	for _, f := range Families {
		if Family(s) == f {
			return f, true
		}
	}
	return "", false
}

// queryFamily is the hardcoded "which series belongs to which upstream family"
// contract. It is a TABLE, not per-case logic, for the same reason queryDims
// is: the contract stays greppable in one place and a new Query constant
// cannot silently default into a family.
// TestQueryFamily_EveryQueryListed parses this file's Query constants and
// fails on a missing entry.
var queryFamily = map[Query]Family{
	// kube-state-metrics.
	QPodInfo:                FamilyKSM,
	QNodeInfo:               FamilyKSM,
	QNodeAddresses:          FamilyKSM,
	QNodeLabels:             FamilyKSM,
	QNodeStatusCondition:    FamilyKSM,
	QPVCBindings:            FamilyKSM,
	QPVCInfo:                FamilyKSM,
	QPVCAnnotations:         FamilyKSM,
	QServiceInfo:            FamilyKSM,
	QServiceAnnotations:     FamilyKSM,
	QEndpointSliceEndpoints: FamilyKSM,
	QEndpointSliceLabels:    FamilyKSM,
	QPodOwner:               FamilyKSM,
	QReplicaSetOwner:        FamilyKSM,
	QJobOwner:               FamilyKSM,
	QPodContainerInfo:       FamilyKSM,
	QDeploymentAnnotations:  FamilyKSM,
	QStatefulSetAnnotations: FamilyKSM,
	QDaemonSetAnnotations:   FamilyKSM,
	QReplicaSetAnnotations:  FamilyKSM,
	QJobAnnotations:         FamilyKSM,
	QCronJobAnnotations:     FamilyKSM,
	QDeploymentLabels:       FamilyKSM,
	QStatefulSetLabels:      FamilyKSM,
	QDaemonSetLabels:        FamilyKSM,
	QReplicaSetLabels:       FamilyKSM,
	QJobLabels:              FamilyKSM,
	QCronJobLabels:          FamilyKSM,
	QServiceLabels:          FamilyKSM,
	QPVCLabels:              FamilyKSM,
	QNodeDetailCapacity:     FamilyKSM,

	// kubelet.
	QKubeletVolumeUsedBytes:     FamilyKubelet,
	QKubeletVolumeCapacityBytes: FamilyKubelet,
	QContainerCPUUsage:          FamilyKubelet,
	QContainerMemoryWorkingSet:  FamilyKubelet,
	QContainerNetworkReceive:    FamilyKubelet,
	QContainerNetworkTransmit:   FamilyKubelet,
	QNodeRootCPUUsage:           FamilyKubelet,
	QNodeRootMemoryWorkingSet:   FamilyKubelet,
	QNodeRootNetworkReceive:     FamilyKubelet,
	QNodeRootNetworkTransmit:    FamilyKubelet,

	// Node pressure and node detail reads. They join node_exporter and
	// cAdvisor series in one expression, so both must live in this store.
	QNodeUsageCPUPressure:             FamilyKubelet,
	QNodeUsageMemoryPressure:          FamilyKubelet,
	QNodeUsageIOPressure:              FamilyKubelet,
	QNodeUsageCPUThrottling:           FamilyKubelet,
	QNodeDetailPodCPU:                 FamilyKubelet,
	QNodeDetailPodMemory:              FamilyKubelet,
	QNodeDetailNodeUsage:              FamilyKubelet,
	QNodeDetailNodePressure:           FamilyKubelet,
	QNodeDetailPodPressure:            FamilyKubelet,
	QNodeDetailContainerPressure:      FamilyKubelet,
	QNodeDetailContainerUnderPressure: FamilyKubelet,
	QNodeDetailCPUUnderPressure:       FamilyKubelet,
	QNodeDetailMemoryUnderPressure:    FamilyKubelet,
	QNodeDetailIOUnderPressure:        FamilyKubelet,
	QNodeDetailMissingSteps:           FamilyKubelet,

	// NetApp Harvest.
	QVolumeLabels:           FamilyHarvest,
	QQoSReadOps:             FamilyHarvest,
	QQoSWriteOps:            FamilyHarvest,
	QQoSReadLatency:         FamilyHarvest,
	QQoSWriteLatency:        FamilyHarvest,
	QQoSReadData:            FamilyHarvest,
	QQoSWriteData:           FamilyHarvest,
	QQoSPolicyFixedMaxIOPS:  FamilyHarvest,
	QQoSPolicyFixedMaxMBps:  FamilyHarvest,
	QAggrStatus:             FamilyHarvest,
	QAggrSpaceUsed:          FamilyHarvest,
	QAggrSpaceTotal:         FamilyHarvest,
	QNetAppNodeStatus:       FamilyHarvest,
	QNetAppNodeLabels:       FamilyHarvest,
	QNetAppNodeCPUBusy:      FamilyHarvest,
	QNetAppNodeTotalOps:     FamilyHarvest,
	QNetAppNodeTotalLatency: FamilyHarvest,
	QNetAppNodeTotalData:    FamilyHarvest,

	// Service graph.
	QServiceGraphTotal:               FamilyServiceGraph,
	QServiceGraphFailedTotal:         FamilyServiceGraph,
	QServiceGraphServerSecondsBucket: FamilyServiceGraph,

	// Store health.
	QUpProbe: FamilyProbe,

	// Alert overlay.
	QAlerts: FamilyAlerts,
}

// FamilyOf returns the family query q belongs to. The bool reports whether q
// is a known Query; a caller reaching an unknown query has bypassed the
// constant set, which the completeness test makes impossible for code in this
// repository.
func FamilyOf(q Query) (Family, bool) {
	f, ok := queryFamily[q]
	return f, ok
}

// familyAcceptsAZ is derived from queryDims once, at package initialisation:
// a family is zone-routable iff EVERY query in it carries dimAZ or the
// routing-only dimAZRoute bit. Harvest carries dimAZRoute only, so it is
// routed and not matched.
//
// Deriving it (rather than restating it) is what keeps backend selection and
// matcher rendering reading the same table. The service-graph and probe
// families carry neither bit, so narrowing them by zone at the routing layer
// would drop exactly the series the matcher layer deliberately keeps.
//
// A family whose queries disagreed would resolve to false (not zone-routable,
// so fanned out to every backend serving it), which is the safe direction.
// TestFamilyAcceptsAZ_HomogeneousWithinFamily fails on such a disagreement.
var familyAcceptsAZ = buildFamilyDim(dimAZ | dimAZRoute)

// buildFamilyDim folds queryDims into a per-family bit: a family carries the
// bit iff EVERY query in it does. A family whose queries disagreed resolves to
// false, which is the safe direction for both derivations below (not
// zone-routable, and no matcher rendered).
func buildFamilyDim(mask dims) map[Family]bool {
	out := make(map[Family]bool, len(Families))
	seen := make(map[Family]bool, len(Families))
	for q, f := range queryFamily {
		set := queryDims[q]&mask != 0
		if !seen[f] {
			seen[f] = true
			out[f] = set
			continue
		}
		out[f] = out[f] && set
	}
	return out
}

// AcceptsAZ reports whether the queries in family f carry the `az` request
// dimension, and therefore whether backend selection may narrow this family by
// the requested zones. A family that accepts no dimension is always fanned out
// to every backend serving it.
func (f Family) AcceptsAZ() bool { return familyAcceptsAZ[f] }

// familyRendersAZ is derived from queryDims once, at package initialisation:
// a family renders an `az` matcher iff EVERY query in it carries dimAZ.
// dimAZRoute does not count, so Harvest is zone-routed (AcceptsAZ) without
// the matcher.
//
// QueryLabels reads this bit for an arbitrary metric that has no queryDims
// entry of its own: the family's queries are the only honest statement of
// what that store's series are labelled with. TestFamilyRendersAZ_HomogeneousWithinFamily
// fails the build if a family's queries disagree.
var familyRendersAZ = buildFamilyDim(dimAZ)

// RendersAZ reports whether a query in family f carries the `az` matcher.
// It agrees with AcceptsAZ for every family except harvest, which is routed
// by az and renders no matcher. The two stay separate methods because they
// answer different questions (does az route / does az render).
func (f Family) RendersAZ() bool { return familyRendersAZ[f] }
