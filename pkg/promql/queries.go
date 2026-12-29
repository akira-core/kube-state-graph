package promql

import (
	"errors"
	"fmt"
	"time"

	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
)

// Query identifies one of the PromQL templates the build pipeline issues.
// The name is also used as the `query` label on self-metrics.
//
// The constant values are the bare upstream metric names. The Query string
// itself is never rewritten so that self-metric and span dimensions stay
// stable. There is no configurable metric-name prefix — every series is
// queried at its bare name.
type Query string

const (
	QPodInfo           Query = "kube_pod_info"
	QNodeInfo          Query = "kube_node_info"
	QNodeAddresses     Query = "kube_node_status_addresses"
	QPVCBindings       Query = "kube_pod_spec_volumes_persistentvolumeclaims_info"
	QNodeLabels        Query = "kube_node_labels"
	QServiceGraphTotal Query = "traces_service_graph_request_total"
	// QServiceGraphFailedTotal is the Errors counter of the service-graph RED
	// triple. OPTIONAL — a missing metric, empty result, or query error degrades
	// to "no error_rate on the edge" and never fails the build. Alloy/Tempo
	// exporter family, same as QServiceGraphTotal.
	QServiceGraphFailedTotal Query = "traces_service_graph_request_failed_total"
	// QServiceGraphServerSecondsBucket is the Duration classic histogram of the
	// service-graph RED triple (server-observed). OPTIONAL — absence degrades to
	// "no p90_server_ms". The rendered PromQL is RAW: no upstream aggregation, so
	// each bucket series keeps the full dimension set of its request-total
	// series plus `le` and joins by exact identity, exactly like the failure
	// counter.
	QServiceGraphServerSecondsBucket Query = "traces_service_graph_request_server_seconds_bucket"
	QUpProbe                         Query = "up"

	// Service / endpointslice topology (connection-string resolution).
	QServiceInfo            Query = "kube_service_info"
	QEndpointSliceEndpoints Query = "kube_endpointslice_endpoints"
	QEndpointSliceLabels    Query = "kube_endpointslice_labels"

	// Pod controller-owner resolution. kube_pod_owner gives a pod's
	// owner refs; kube_replicaset_owner resolves a ReplicaSet owner up to
	// its owning Deployment (the ReplicaSet is skipped). The
	// owner_kind/owner_name/owner_is_controller labels are KSM defaults
	// (no --metric-labels-allowlist required). kube_pod_owner carries NO
	// application information: ArgoCD stamps its tracking-id on the managed
	// controller, never on the pods a controller spawns, so the pod's
	// Application is resolved from the controller label and annotation families
	// below.
	QPodOwner        Query = "kube_pod_owner"
	QReplicaSetOwner Query = "kube_replicaset_owner"

	// Job → CronJob resolution, for ArgoCD Application resolution ONLY.
	// The Kubernetes CronJob controller copies only spec.jobTemplate.metadata
	// annotations onto the Jobs it creates — never the CronJob object's own
	// annotations — so ArgoCD's tracking-id never reaches a Job and a
	// CronJob-managed pod can only resolve its Application one level up.
	// Keyed (cluster, namespace, job_name); the identity label is `job_name`,
	// NOT `job` (kube-state-metrics avoids Prometheus' reserved target label).
	// This leg NEVER alters the pod `owner` attribute — resolvePodOwners does
	// not read it. Queried at the fixed selector
	// `owner_kind="CronJob",owner_is_controller="true"`
	// (jobOwnerCronJobSelector) — a request-invariant metric-selection
	// contract mirroring resolveJobCronJobOwners, NOT a caller filter — so
	// Topology.RawSeriesCount counts CronJob-controlled Jobs, not all Jobs.
	// OPTIONAL on the EMPTY-VECTOR axis (a KSM default, absence degrades
	// gracefully to no Application for CronJob-managed pods); on the
	// QUERY-ERROR axis it is abort-on-error (`fetch`).
	QJobOwner Query = "kube_job_owner"

	// PVC StorageClass name + bound PV name. kube_persistentvolumeclaim_info
	// carries the `storageclass` and `volumename` labels that the pod→PVC
	// binding metric (QPVCBindings) lacks; joined on
	// (cluster, namespace, persistentvolumeclaim) to enrich existing PVC
	// nodes (never to materialise new ones). OPTIONAL — a KSM default, no
	// --metric-labels-allowlist required. The StorageClass name is the PVC's
	// own typed attribute (never a node); `volumename` roots the Harvest
	// volume join (see QVolumeLabels).
	QPVCInfo Query = "kube_persistentvolumeclaim_info"

	// Pod container list resolution. kube_pod_container_info emits one series
	// per container carrying the `container` (name) and `image` labels; joined
	// on (cluster, namespace, pod) to enrich existing pod nodes with their
	// typed `containers` attribute (never new nodes). OPTIONAL — a KSM
	// default, no --metric-labels-allowlist required.
	QPodContainerInfo Query = "kube_pod_container_info"

	// K8s node Ready-status resolution. kube_node_status_condition emits one
	// series per (condition, status) with value 1 for the active combination;
	// the topology reader reads the active condition="Ready" row's `status`
	// label (true/false/unknown, matched case-insensitively — a raw-enum
	// exporter emits True/False/Unknown) to enrich the node's typed
	// `ready_status` attribute (never a label, never a new node).
	// The condition="Ready" selector is a fixed, request-invariant metric-
	// selection contract (same class as the QNodeAddresses type selector and the
	// service-graph sentinel selector), NOT a caller filter. OPTIONAL — a KSM default,
	// absence degrades gracefully to no `ready_status`.
	QNodeStatusCondition Query = "kube_node_status_condition"

	// Service / PVC ArgoCD Application resolution under the annotation source.
	// kube_service_annotations / kube_persistentvolumeclaim_annotations
	// carry the `annotation_argocd_argoproj_io_tracking_id` label — KSM's sanitised
	// form of the argocd.argoproj.io/tracking-id annotation — whose value uses the
	// <app>:<group>/<kind>:<ns>/<name> grammar, so the Application is the segment
	// before the first ":". Joined on
	// (cluster, namespace, service) / (cluster, namespace, persistentvolumeclaim) to
	// enrich existing service / PVC nodes (never new nodes). OPTIONAL — the
	// annotation label requires the operator's --metric-annotations-allowlist;
	// absence degrades gracefully to no `application` attribute.
	QServiceAnnotations Query = "kube_service_annotations"
	QPVCAnnotations     Query = "kube_persistentvolumeclaim_annotations"

	// Pod ArgoCD Application resolution under the annotation source — the
	// controller-annotation families.
	// ArgoCD stamps `argocd.argoproj.io/tracking-id` on the workload objects it
	// applies, never on the pods a controller spawns, so a pod's Application is
	// read from its CONTROLLER's series. Each family carries the same
	// sanitised `annotation_argocd_argoproj_io_tracking_id` label and the same
	// <app>:<group>/<kind>:<ns>/<name> grammar as the service / PVC families
	// above, and each is keyed by its own resource-identity label:
	//
	//	Deployment   kube_deployment_annotations   `deployment`
	//	StatefulSet  kube_statefulset_annotations  `statefulset`
	//	DaemonSet    kube_daemonset_annotations    `daemonset`
	//	ReplicaSet   kube_replicaset_annotations   `replicaset`
	//	Job          kube_job_annotations          `job_name`   (NOT `job`)
	//	CronJob      kube_cronjob_annotations      `cronjob`
	//
	// The Job family's identity label is `job_name` — kube-state-metrics avoids
	// Prometheus' reserved `job` target label. Joined on
	// (cluster, namespace, kind, name) against the pod's already-resolved
	// controller owner, so the Deployment case needs no extra owner hop (the
	// ReplicaSet skip has already collapsed it). ALL are OPTIONAL on the
	// EMPTY-VECTOR axis — each annotation label requires the operator's
	// --metric-annotations-allowlist=<plural-resource>=[argocd.argoproj.io/tracking-id],
	// and because that flag is per-resource the degradation is per-family: an
	// operator may enable `deployments` alone. Absence degrades gracefully to no
	// `application` attribute.
	//
	// All six are queried at the fixed selector
	// `annotation_argocd_argoproj_io_tracking_id!=""`
	// (argoTrackingIDPresentSelector) — a request-invariant metric-selection
	// contract mirroring resolveApplications' skip, NOT a caller filter — so an
	// ALLOWLISTED family returns only its annotated objects rather than one
	// series per workload object, and Topology.RawSeriesCount counts ANNOTATED
	// objects. An UN-allowlisted family was already empty at the KSM end.
	//
	// On the QUERY-ERROR axis they split: kube_replicaset_annotations and
	// kube_job_annotations are `fetchOptional` (log-and-continue — their
	// cardinality accumulates with revisionHistoryLimit / Job history limits);
	// the other four are abort-on-error `fetch`. See ReadTopology.
	QDeploymentAnnotations  Query = "kube_deployment_annotations"
	QStatefulSetAnnotations Query = "kube_statefulset_annotations"
	QDaemonSetAnnotations   Query = "kube_daemonset_annotations"
	QReplicaSetAnnotations  Query = "kube_replicaset_annotations"
	QJobAnnotations         Query = "kube_job_annotations"
	QCronJobAnnotations     Query = "kube_cronjob_annotations"

	// ArgoCD Application resolution under the label source, the default: the
	// app.kubernetes.io/instance label of the same eight kinds, whose value is
	// the Application verbatim. A build reads these or the annotation families
	// above, never both. Each family is keyed by the same identity label as its
	// annotation counterpart (the Job one by `job_name`), and requires the
	// operator's --metric-labels-allowlist=<plural-resource>=[app.kubernetes.io/instance];
	// without it the family is empty and the kind has no `application`.
	//
	// All eight carry the fixed instanceLabelPresentSelector and split on the
	// QUERY-ERROR axis as their annotation counterparts do.
	QDeploymentLabels  Query = "kube_deployment_labels"
	QStatefulSetLabels Query = "kube_statefulset_labels"
	QDaemonSetLabels   Query = "kube_daemonset_labels"
	QReplicaSetLabels  Query = "kube_replicaset_labels"
	QJobLabels         Query = "kube_job_labels"
	QCronJobLabels     Query = "kube_cronjob_labels"
	QServiceLabels     Query = "kube_service_labels"
	QPVCLabels         Query = "kube_persistentvolumeclaim_labels"

	// NetApp Harvest volume label series — the SOLE source of the storage
	// topology (hop A of the storage join): the pvc-to-netapp-aggr edge, the
	// netapp-aggr / netapp-node entities and the PVC `svm` label all derive
	// from this one series and nothing else. It is an info series: its sample
	// value is discarded, only its label set is consumed. The join key is the
	// STOCK `volume` label (the ONTAP FlexVol name); no deployment relabel is
	// required, because pkg/build derives a match token from each claim's PV
	// name and matches it against `volume`. OPTIONAL: a query error or empty
	// vector degrades to no storage topology, never a build failure.
	QVolumeLabels Query = "volume_labels"

	// NetApp Harvest QoS workload I/O (hop B of the storage join). Harvest has
	// already resolved ONTAP base counters — ops are per-second, latency is an
	// average in microseconds, data is bytes per second — so a rollup reduces
	// those resolved values and the query is NEVER wrapped in rate(). The
	// build renders each series through RenderQoSVolumeScopedRollup, per
	// series, as last_over_time, max_over_time or avg_over_time. /v1/graph
	// always selects last. The unscoped Render arm below stays last_over_time
	// and is not the build path. Volume granularity is the reader's rule, not
	// a matcher. OPTIONAL and independent of the topology source: a miss
	// leaves the claim's edge in place carrying no metrics at all.
	QQoSReadOps      Query = "qos_read_ops"
	QQoSWriteOps     Query = "qos_write_ops"
	QQoSReadLatency  Query = "qos_read_latency"
	QQoSWriteLatency Query = "qos_write_latency"
	QQoSReadData     Query = "qos_read_data"
	QQoSWriteData    Query = "qos_write_data"

	// NetApp Harvest QoS fixed-policy ceilings (hop C of the storage join),
	// joined on the (ontap_cluster, svm, policy_group) triple: cluster and svm
	// from hop A's matched volume_labels series, policy group from the matched
	// QoS workload series. Rendered bare — a policy object has no LUN
	// dimension. OPTIONAL: absence means "no declared ceiling", which is
	// never rendered as a number.
	QQoSPolicyFixedMaxIOPS Query = "qos_policy_fixed_max_throughput_iops"
	QQoSPolicyFixedMaxMBps Query = "qos_policy_fixed_max_throughput_mbps"

	// NetApp Harvest aggregate + controller gauges. Read verbatim via
	// last_over_time on every build (never the QoS rollup); OPTIONAL;
	// log-and-continue on query error.
	QAggrStatus       Query = "aggr_new_status"
	QAggrSpaceUsed    Query = "aggr_space_used"
	QAggrSpaceTotal   Query = "aggr_space_total"
	QNetAppNodeStatus Query = "node_new_status"

	// NetApp Harvest controller hardware identity. An INFO series: its sample
	// value is discarded, only the labels are read (`cluster` — the ONTAP
	// cluster, `node`, and any of `model`, `serial`, `version`, `vendor`,
	// `location`). Feeds the netapp-node `data.hardware` attribute. OPTIONAL:
	// absence omits the attribute, never a build failure. Stock Harvest
	// `conf/rest/9.12.0/node.yaml` (object `node`) — see
	// docs/netapp-harvest-preconditions.md for the catalogue reference.
	QNetAppNodeLabels Query = "node_labels"

	// NetApp Harvest controller performance counters, from the stock
	// `system_node` template (`conf/restperf/9.12.0/system_node.yaml`, object
	// `node`, counters `cpu_busy` / `total_ops` / `total_latency` /
	// `total_data`). Harvest has already resolved the ONTAP base counters —
	// cpu_busy is a percent, total_ops per-second, total_latency an average in
	// microseconds, total_data bytes per second — so these are read VERBATIM
	// via last_over_time, NEVER wrapped in rate(). They stay on last_over_time
	// on every build; only the six QoS workload queries take the rollup. These
	// counters feed the netapp-node `data.perf` attribute and
	// are NEVER turned into a health verdict: thresholds are model- and
	// estate-specific and belong in the operator's alert rules, whose verdicts
	// reach the node through the alert overlay (QAlerts). Each leg is
	// independently OPTIONAL — a miss omits one `perf` field.
	QNetAppNodeCPUBusy      Query = "node_cpu_busy"
	QNetAppNodeTotalOps     Query = "node_total_ops"
	QNetAppNodeTotalLatency Query = "node_total_latency"
	QNetAppNodeTotalData    Query = "node_total_data"

	// Kubelet PVC usage (bytes). OPTIONAL; per-field independent; joined on
	// (cluster, namespace, persistentvolumeclaim). Introduces kubelet as a
	// fourth upstream family.
	QKubeletVolumeUsedBytes     Query = "kubelet_volume_stats_used_bytes"
	QKubeletVolumeCapacityBytes Query = "kubelet_volume_stats_capacity_bytes"

	// cAdvisor pod usage, read only by the node-pod-usage range path
	// (build.ResolveNodePodUsage), never by a graph build. Each value is the
	// bare metric name; RenderNodeUsage renders the per-pod aggregation and
	// Render returns "" for them. The kubelet serves /metrics/cadvisor beside
	// its volume stats, so they ride the kubelet family's stores.
	QContainerCPUUsage         Query = "container_cpu_usage_seconds_total"
	QContainerMemoryWorkingSet Query = "container_memory_working_set_bytes"
	QContainerNetworkReceive   Query = "container_network_receive_bytes_total"
	QContainerNetworkTransmit  Query = "container_network_transmit_bytes_total"

	// cAdvisor root-cgroup (`id="/"`) usage: the node's whole-machine figures.
	// These are LOGICAL names: a Query value is also the self-metric `query`
	// label and must be unique, and the four metrics above already carry their
	// own names. RenderNodeUsage maps each to its metric; the logical name is
	// never sent upstream.
	QNodeRootCPUUsage         Query = "node_root_cpu_usage"
	QNodeRootMemoryWorkingSet Query = "node_root_memory_working_set"
	QNodeRootNetworkReceive   Query = "node_root_network_receive"
	QNodeRootNetworkTransmit  Query = "node_root_network_transmit"

	// Pressure reads of the node pod usage range path, asked for only on
	// request. Logical names: each merges several metrics by a `signal` label,
	// and RenderNodeUsage renders them.
	QNodeUsageCPUPressure    Query = "node_usage_cpu_pressure"
	QNodeUsageMemoryPressure Query = "node_usage_memory_pressure"
	QNodeUsageIOPressure     Query = "node_usage_io_pressure"
	QNodeUsageCPUThrottling  Query = "node_usage_cpu_throttling"

	// The node detail summary reads, issued only by Router.QueryNodeDetail.
	// Logical names too: each is a window evaluation over one or more metrics,
	// so Render returns "" for them.
	QNodeDetailPodCPU                 Query = "node_detail_pod_cpu"
	QNodeDetailPodMemory              Query = "node_detail_pod_memory"
	QNodeDetailNodeUsage              Query = "node_detail_node_usage"
	QNodeDetailNodePressure           Query = "node_detail_node_pressure"
	QNodeDetailPodPressure            Query = "node_detail_pod_pressure"
	QNodeDetailContainerPressure      Query = "node_detail_container_pressure"
	QNodeDetailContainerUnderPressure Query = "node_detail_container_under_pressure"
	QNodeDetailCPUUnderPressure       Query = "node_detail_cpu_under_pressure"
	QNodeDetailMemoryUnderPressure    Query = "node_detail_memory_under_pressure"
	QNodeDetailIOUnderPressure        Query = "node_detail_io_under_pressure"
	QNodeDetailCapacity               Query = "node_detail_capacity"

	// QAlerts is the Prometheus / vmalert ALERTS series — the alert overlay's
	// single leg (the alert-overlay capability). It is the sole member of the
	// FamilyAlerts family. FamilyAlerts is the one OPTIONAL family a valid
	// routing table may leave unserved: the alerting store is commonly a
	// different installation from the one holding kube_*, and requiring it
	// would invalidate every existing backends file.
	//
	// OPTIONAL in every direction: an unserved family, a query error, or an
	// empty vector each leave every node without `data.alerts` and never fail
	// the build.
	//
	// The leg is rendered with the MetricsQL tlast_over_time, so each sample's
	// value is the series' last-sample Unix timestamp in seconds. A store that
	// rejects it as an invalid query (a plain Prometheus) is asked once more
	// with RenderAlertsPortable: alerts still attach, without a time.
	QAlerts Query = "ALERTS"
)

// queryDims is the hardcoded "which request dimension reaches which series"
// contract. It is a TABLE, not per-case logic, so the contract is greppable in
// one place and a new Query constant cannot silently default into accepting
// (or refusing) a caller filter: TestQueryDims_EveryQueryListed parses this
// file's Query constants and fails on a missing entry.
//
// The three groupings and their reasons:
//
//   - dimsNamespaced — pod-, claim-, Service- and EndpointSlice-scoped
//     kube-state-metrics series plus the kubelet volume-stats family. These
//     carry every label, so every dimension applies.
//   - dimsClusterScoped — the kube_node_* family: cluster-keyed, no namespace.
//     A namespace filter reaches K8s nodes by REFERENCE (a node is emitted when
//     an in-scope pod is scheduled on it), never by matcher.
//   - dimsHarvest — every NetApp Harvest series. Their `cluster` label is the
//     ONTAP cluster name, NOT a Kubernetes cluster, so pushing a Kubernetes
//     cluster value into it would match nothing; they carry no namespace
//     either. They take NO request matcher. `az` still routes them
//     (dimAZRoute): the store is the zone boundary. Narrowed by reference,
//     beyond that, through the loaded claims' volumename join.
//   - dimsNone — the three traces_service_graph_* series (read in full for
//     every request: their `cluster` label is the unreliable trace-source
//     cluster and their namespace labels describe only the caller's own view,
//     so narrowing here would drop edges the loaded topology still needs) and
//     the up{} probe (it measures the store, not the data).
var queryDims = map[Query]dims{
	// kube-state-metrics — namespaced.
	QPodInfo:                dimsNamespaced,
	QPVCBindings:            dimsNamespaced,
	QServiceInfo:            dimsNamespaced,
	QEndpointSliceEndpoints: dimsNamespaced,
	QEndpointSliceLabels:    dimsNamespaced,
	QPodOwner:               dimsNamespaced,
	QReplicaSetOwner:        dimsNamespaced,
	QJobOwner:               dimsNamespaced,
	QPVCInfo:                dimsNamespaced,
	QPodContainerInfo:       dimsNamespaced,
	QServiceAnnotations:     dimsNamespaced,
	QPVCAnnotations:         dimsNamespaced,

	// kube-state-metrics — the controller-annotation families feeding the pod
	// ArgoCD Application. Namespaced like every other workload family, which is
	// not merely permissible but REQUIRED for correctness under a filter: a
	// pod's controller always lives in the pod's own (cluster, namespace), so
	// narrowing both sides by the same matcher keeps every join intact.
	QDeploymentAnnotations:  dimsNamespaced,
	QStatefulSetAnnotations: dimsNamespaced,
	QDaemonSetAnnotations:   dimsNamespaced,
	QReplicaSetAnnotations:  dimsNamespaced,
	QJobAnnotations:         dimsNamespaced,
	QCronJobAnnotations:     dimsNamespaced,

	// The instance-label families, narrowed like the annotation families.
	QDeploymentLabels:  dimsNamespaced,
	QStatefulSetLabels: dimsNamespaced,
	QDaemonSetLabels:   dimsNamespaced,
	QReplicaSetLabels:  dimsNamespaced,
	QJobLabels:         dimsNamespaced,
	QCronJobLabels:     dimsNamespaced,
	QServiceLabels:     dimsNamespaced,
	QPVCLabels:         dimsNamespaced,

	// kubelet — namespaced.
	QKubeletVolumeUsedBytes:     dimsNamespaced,
	QKubeletVolumeCapacityBytes: dimsNamespaced,
	QContainerCPUUsage:          dimsNamespaced,
	QContainerMemoryWorkingSet:  dimsNamespaced,
	QContainerNetworkReceive:    dimsNamespaced,
	QContainerNetworkTransmit:   dimsNamespaced,

	// kubelet — the root cgroup carries no namespace.
	QNodeRootCPUUsage:         dimsClusterScoped,
	QNodeRootMemoryWorkingSet: dimsClusterScoped,
	QNodeRootNetworkReceive:   dimsClusterScoped,
	QNodeRootNetworkTransmit:  dimsClusterScoped,

	// kube-state-metrics — cluster-scoped (node objects have no namespace).
	QNodeInfo:            dimsClusterScoped,
	QNodeAddresses:       dimsClusterScoped,
	QNodeLabels:          dimsClusterScoped,
	QNodeStatusCondition: dimsClusterScoped,

	// NetApp Harvest — zone-routed (dimAZRoute), no request matcher.
	QVolumeLabels:           dimsHarvest,
	QQoSReadOps:             dimsHarvest,
	QQoSWriteOps:            dimsHarvest,
	QQoSReadLatency:         dimsHarvest,
	QQoSWriteLatency:        dimsHarvest,
	QQoSReadData:            dimsHarvest,
	QQoSWriteData:           dimsHarvest,
	QQoSPolicyFixedMaxIOPS:  dimsHarvest,
	QQoSPolicyFixedMaxMBps:  dimsHarvest,
	QAggrStatus:             dimsHarvest,
	QAggrSpaceUsed:          dimsHarvest,
	QAggrSpaceTotal:         dimsHarvest,
	QNetAppNodeStatus:       dimsHarvest,
	QNetAppNodeLabels:       dimsHarvest,
	QNetAppNodeCPUBusy:      dimsHarvest,
	QNetAppNodeTotalOps:     dimsHarvest,
	QNetAppNodeTotalLatency: dimsHarvest,
	QNetAppNodeTotalData:    dimsHarvest,

	// Alerting store — az / env / namespace, but deliberately NOT cluster.
	QAlerts: dimsAlerts,

	// Read unfiltered for every request.
	QServiceGraphTotal:               dimsNone,
	QServiceGraphFailedTotal:         dimsNone,
	QServiceGraphServerSecondsBucket: dimsNone,
	QUpProbe:                         dimsNone,

	// Node pressure range reads and node detail reads: cluster-scoped like the
	// node-root reads, because no namespace is ever requested for one node.
	QNodeUsageCPUPressure:             dimsClusterScoped,
	QNodeUsageMemoryPressure:          dimsClusterScoped,
	QNodeUsageIOPressure:              dimsClusterScoped,
	QNodeUsageCPUThrottling:           dimsClusterScoped,
	QNodeDetailPodCPU:                 dimsClusterScoped,
	QNodeDetailPodMemory:              dimsClusterScoped,
	QNodeDetailNodeUsage:              dimsClusterScoped,
	QNodeDetailNodePressure:           dimsClusterScoped,
	QNodeDetailPodPressure:            dimsClusterScoped,
	QNodeDetailContainerPressure:      dimsClusterScoped,
	QNodeDetailContainerUnderPressure: dimsClusterScoped,
	QNodeDetailCPUUnderPressure:       dimsClusterScoped,
	QNodeDetailMemoryUnderPressure:    dimsClusterScoped,
	QNodeDetailIOUnderPressure:        dimsClusterScoped,
	QNodeDetailCapacity:               dimsClusterScoped,
}

// HarvestVolumeLabel is the STOCK Harvest label naming the ONTAP FlexVol, on
// both the volume-object family (QVolumeLabels) and the six QoS workload
// families. It is the storage join's key on the Harvest side; the Kubernetes
// side is the PVC's bound PV name put through pkg/build's rewrite. Exported so
// the reader, the scope computation and RenderQoSVolumeScoped share one
// spelling.
const HarvestVolumeLabel = "volume"

// jobOwnerCronJobSelector keeps kube_job_owner at the rows
// resolveJobCronJobOwners retains: CronJob controller owners. It is a
// request-invariant metric-selection contract, NOT a caller filter — the
// reader already drops every other row before it is keyed or counted, so
// selecting them upstream is output-preserving.
const jobOwnerCronJobSelector = `owner_kind="CronJob",owner_is_controller="true"`

// argoTrackingIDPresentSelector keeps each controller-annotation family at
// series that actually carry a tracking-id. It is a request-invariant
// metric-selection contract, NOT a caller filter — resolveApplications
// skips an empty or absent tracking-id before keyOf, so selecting them
// upstream is output-preserving.
//
// What it actually saves is the ALLOWLISTED-BUT-UNANNOTATED majority: once
// --metric-annotations-allowlist names the resource, kube-state-metrics emits
// one series per object of that kind and attaches the annotation label only to
// the objects that hold the annotation. PromQL treats the missing label as "",
// so this matcher drops the rest. It saves NOTHING on the un-allowlisted case —
// KSM short-circuits an un-allowlisted resource to an EMPTY family (no series
// at all), as docs/kube-state-metrics-preconditions.md records; there is
// nothing there to drop.
const argoTrackingIDPresentSelector = `annotation_argocd_argoproj_io_tracking_id!=""`

// instanceLabelPresentSelector keeps each instance-label family at series
// that carry the instance label. The reader discards an empty value before it
// keys or tallies a series, so selecting upstream is output-preserving.
const instanceLabelPresentSelector = InstanceLabel + `!=""`

// selectorBraces joins a query's fixed selector with the request matchers its
// queryDims entry admits, omitting the braces entirely when neither is present.
func selectorBraces(q Query, keys LabelKeys, sel Selector) string {
	fixed := fixedSelector[q]
	req := sel.render(queryDims[q], keys)
	switch {
	case fixed == "" && req == "":
		return ""
	case req == "":
		return "{" + fixed + "}"
	case fixed == "":
		return "{" + req + "}"
	default:
		return "{" + fixed + "," + req + "}"
	}
}

// RenderAlertsPortable is the QAlerts read in its portable PromQL form,
// `last_over_time(ALERTS{…}[w])`, over exactly the selector Render(QAlerts)
// composes. The build issues it once, under the same query name, when the
// alerts store rejects the MetricsQL tlast_over_time read as an invalid query
// (IsBadQuery) — a plain Prometheus. It returns the same series selection; its
// values are the constant 1 rather than a timestamp, so every alert still
// attaches and only its last-seen time is absent.
//
// It is a separate render rather than a Query constant on purpose: the leg,
// its family, its dimensions and its self-metric name are QAlerts'.
func RenderAlertsPortable(window time.Duration, keys LabelKeys, sel Selector) string {
	return fmt.Sprintf(`last_over_time(ALERTS%s[%s])`, selectorBraces(QAlerts, keys, sel), FormatDuration(window))
}

// IsBadQuery reports whether err is the store rejecting the query itself — a
// Prometheus HTTP API `bad_data` error, which is what Prometheus answers for a
// function it does not know — through any number of %w wraps. Transport,
// timeout, server and context errors are not: retrying those with another
// query would only double the cost of a store that is down.
func IsBadQuery(err error) bool {
	var apiErr *v1.Error
	return errors.As(err, &apiErr) && apiErr.Type == v1.ErrBadData
}

// alertsFiringSelector keeps the ALERTS read at alerts that are actually
// firing. It is a request-invariant metric-selection contract of the same
// class as the service-graph sentinel and condition="Ready" — NOT a caller filter: a
// `pending` alert is a threshold crossed for less than its `for:` duration,
// and surfacing it would make the graph flap on every rebuild. The value is
// compiled in; there is no knob.
const alertsFiringSelector = `alertstate="firing"`

// serviceGraphSentinelSelector excludes the servicegraph connector's virtual
// peers from the service-graph series at the query layer: an
// uninstrumented caller surfaces as client="user", an unresolved peer as
// "unknown", neither carrying a pod UID. `!~` is a fully-anchored RE2 match, so
// a series is dropped only when the WHOLE client/server value equals a sentinel
// (case-sensitive) — a "http://user/..." connection string is unaffected, so
// connection-string resolution is untouched. The set is fixed, no operator
// knob (as with the removal of KSG_OTHERS_NAME_PATTERN).
//
// The two matchers are independent. The
// client matcher excludes both sentinels: by the connector's contract a
// sentinel client never co-occurs with a populated pod UID, so dropping the
// whole series upstream discards no real pod-resolved edge, and an unresolved
// caller carries no identity worth recovering anyway. The server matcher is
// narrowed to `server!~"user"` so a literal server="unknown" reaches Go, where
// the "Unknown-server peer-label enrichment" branch resolves it from the
// client-recorded peer-address labels (client_net_peer_name /
// client_server_address), or drops it. This is not a general relaxation: every
// server="unknown" outside that narrow trigger is still dropped in Go with the
// identical no-node/no-edge outcome as the old exclusion — see
// resolveUnknownServerPeer in pkg/build/servicegraph.go.
//
// The numeric service-graph metrics (traces_service_graph_request_failed_total,
// traces_service_graph_request_server_seconds_bucket) reuse this fragment so the
// three series always describe one edge population.
const serviceGraphSentinelSelector = `client!~"user|unknown",server!~"user"`

// serviceGraphLinkExclusionSelector drops span-link virtual edges from the two
// OPTIONAL RED series. The
// operator-configured `edge_relation="link"` dimension marks an edge the
// servicegraph connector materialised from a SPAN LINK rather than from a
// paired client/server span: the two spans belong to different trace contexts
// and the interaction physically traverses a queue or a database, so the RED
// series measure something that is not a request-response call. The edge is
// still emitted (the request-total selector deliberately does NOT carry this
// matcher) — only its measurement is suppressed.
//
// Same class as the service-graph sentinel and the node condition="Ready" selector: a
// fixed contract that never varies per request, NOT a caller filter, so the
// "no filters pushed to PromQL" rule is preserved. The label name and the value
// are compiled in — no knob.
//
// PromQL `!=` treats an ABSENT label as the empty string, so this retains every
// series that does not carry the dimension at all: inert for a producer that
// never configured it.
//
// Deliberately NOT equivalent to the attachment rule — the rule's remaining
// conditions (both endpoints resolved to a pod or a service; not the ingress
// chain's entry hop) are functions of topology and of the route index and have
// no label-level form. The queried population is a SUPERSET of the attached
// one; what matters is the other direction, which holds: every query-layer
// exclusion here is mirrored in pkg/build, so no eligible edge can have its
// failure/bucket series filtered away upstream and then read as error_rate=0.
const serviceGraphLinkExclusionSelector = `edge_relation!="link"`

// serviceGraphFailedSelector and serviceGraphBucketSelector are the two
// OPTIONAL RED series' fixed selectors: the service-graph sentinel composed
// with the span-link exclusion. Named separately from the two constants above so
// fixedSelector (below) can hold one string per query without recomputing the
// concatenation at every Render call.
const (
	serviceGraphFailedSelector = serviceGraphSentinelSelector + "," + serviceGraphLinkExclusionSelector
	serviceGraphBucketSelector = serviceGraphSentinelSelector + "," + serviceGraphLinkExclusionSelector
)

// fixedSelector is the query's request-invariant metric-selection contract —
// identical for every request, rendered FIRST by Render's braces helper and by
// RenderScoped (scope.go), so a scoped rendering of a family can never drop
// the fixed selector its unscoped rendering carries. A query with no entry renders no fixed selector — the zero
// value of a missing map key is "", and braces("") is exactly the pre-existing
// behaviour. This is a single source of truth: Render's switch below reads it
// through braces(fixedSelector[q]) instead of restating each literal, so the
// scoped and unscoped renderings of the same family cannot drift.
var fixedSelector = map[Query]string{
	QNodeAddresses:                   `type=~"ExternalIP|InternalIP"`,
	QNodeStatusCondition:             `condition="Ready"`,
	QJobOwner:                        jobOwnerCronJobSelector,
	QDeploymentAnnotations:           argoTrackingIDPresentSelector,
	QStatefulSetAnnotations:          argoTrackingIDPresentSelector,
	QDaemonSetAnnotations:            argoTrackingIDPresentSelector,
	QReplicaSetAnnotations:           argoTrackingIDPresentSelector,
	QJobAnnotations:                  argoTrackingIDPresentSelector,
	QCronJobAnnotations:              argoTrackingIDPresentSelector,
	QDeploymentLabels:                instanceLabelPresentSelector,
	QStatefulSetLabels:               instanceLabelPresentSelector,
	QDaemonSetLabels:                 instanceLabelPresentSelector,
	QReplicaSetLabels:                instanceLabelPresentSelector,
	QJobLabels:                       instanceLabelPresentSelector,
	QCronJobLabels:                   instanceLabelPresentSelector,
	QServiceLabels:                   instanceLabelPresentSelector,
	QPVCLabels:                       instanceLabelPresentSelector,
	QAlerts:                          alertsFiringSelector,
	QServiceGraphTotal:               serviceGraphSentinelSelector,
	QServiceGraphFailedTotal:         serviceGraphFailedSelector,
	QServiceGraphServerSecondsBucket: serviceGraphBucketSelector,
}

// Render returns the PromQL string for the named query, parameterised by
// `window` (the bucketed end-start) and by the request-scoped `sel` selector.
// Every series is queried at its bare name — there is no configurable
// metric-name prefix.
//
// Two selector layers meet here and MUST NOT be conflated. A query's FIXED
// selector (`type=~"ExternalIP|InternalIP"`, `condition="Ready"`,
// `owner_kind="CronJob",owner_is_controller="true"`,
// `annotation_argocd_argoproj_io_tracking_id!=""`,
// `label_app_kubernetes_io_instance!=""`, the service-graph
// sentinel and link matchers) is a request-invariant metric-selection
// contract, identical for every request. `sel` carries the
// caller's `az` / `env` / `cluster` / `namespace` values and reaches only the
// dimensions queryDims grants this query. The fixed part is always rendered
// FIRST, so composing the two never reorders an existing matcher.
//
// A zero Selector renders every query exactly as it was rendered before
// request-scoped selectors existed (pinned by
// TestRender_EmptySelectorMatchesBaseline).
func Render(q Query, window time.Duration, keys LabelKeys, sel Selector) string {
	w := FormatDuration(window)
	fx := selectorBraces(q, keys, sel)

	switch q {
	case QPodInfo:
		return fmt.Sprintf(`last_over_time(kube_pod_info%s[%s])`, fx, w)
	case QNodeInfo:
		return fmt.Sprintf(`last_over_time(kube_node_info%s[%s])`, fx, w)
	case QNodeAddresses:
		// ExternalIP preferred, InternalIP fallback; anchored alternation
		// selects exactly the two types — the topology reader applies the
		// preference at parse time.
		return fmt.Sprintf(`last_over_time(kube_node_status_addresses%s[%s])`, fx, w)
	case QPVCBindings:
		return fmt.Sprintf(`last_over_time(kube_pod_spec_volumes_persistentvolumeclaims_info%s[%s])`, fx, w)
	case QNodeLabels:
		return fmt.Sprintf(`last_over_time(kube_node_labels%s[%s])`, fx, w)
	case QServiceInfo:
		return fmt.Sprintf(`last_over_time(kube_service_info%s[%s])`, fx, w)
	case QEndpointSliceEndpoints:
		return fmt.Sprintf(`last_over_time(kube_endpointslice_endpoints%s[%s])`, fx, w)
	case QEndpointSliceLabels:
		return fmt.Sprintf(`last_over_time(kube_endpointslice_labels%s[%s])`, fx, w)
	case QPodOwner:
		return fmt.Sprintf(`last_over_time(kube_pod_owner%s[%s])`, fx, w)
	case QReplicaSetOwner:
		return fmt.Sprintf(`last_over_time(kube_replicaset_owner%s[%s])`, fx, w)
	case QJobOwner:
		return fmt.Sprintf(`last_over_time(kube_job_owner%s[%s])`, fx, w)
	case QPVCInfo:
		return fmt.Sprintf(`last_over_time(kube_persistentvolumeclaim_info%s[%s])`, fx, w)
	case QPodContainerInfo:
		// tlast_over_time (MetricsQL) — value is each series' last-sample timestamp
		// (unix seconds). A container that changed image in the window has one
		// series per image (image is a label); the resolver picks the image with
		// the greatest last-sample timestamp (the current one). last_over_time
		// would stamp every series at the eval instant, flattening recency.
		return fmt.Sprintf(`tlast_over_time(kube_pod_container_info%s[%s])`, fx, w)
	case QNodeStatusCondition:
		// condition="Ready" is a fixed, request-invariant metric-selection
		// contract (anchored equality), not a caller filter — the reader reads
		// the active row's `status` label at parse time. The four other node
		// conditions (MemoryPressure/DiskPressure/PIDPressure/NetworkUnavailable)
		// are never surfaced, so they are excluded here.
		return fmt.Sprintf(`last_over_time(kube_node_status_condition%s[%s])`, fx, w)
	case QServiceAnnotations:
		return fmt.Sprintf(`last_over_time(kube_service_annotations%s[%s])`, fx, w)
	case QPVCAnnotations:
		return fmt.Sprintf(`last_over_time(kube_persistentvolumeclaim_annotations%s[%s])`, fx, w)
	case QDeploymentAnnotations, QStatefulSetAnnotations, QDaemonSetAnnotations,
		QReplicaSetAnnotations, QJobAnnotations, QCronJobAnnotations,
		QDeploymentLabels, QStatefulSetLabels, QDaemonSetLabels,
		QReplicaSetLabels, QJobLabels, QCronJobLabels,
		QServiceLabels, QPVCLabels:
		// One grouped arm for the controller annotation and the label families
		// (same shape as the QQoS* arm below): each Query constant IS its bare
		// metric name, so `q` renders it and a further family costs one
		// constant in the case list rather than a copy-pasted Sprintf whose
		// hand-typed metric name only render-baseline.txt would catch.
		return fmt.Sprintf(`last_over_time(%s%s[%s])`, q, fx, w)
	case QVolumeLabels:
		return fmt.Sprintf(`last_over_time(volume_labels%s[%s])`, fx, w)
	case QQoSReadOps, QQoSWriteOps, QQoSReadLatency, QQoSWriteLatency, QQoSReadData, QQoSWriteData:
		// Unscoped Render only, so this arm stays last_over_time and
		// render-baseline.txt does not move. The build path is
		// RenderQoSVolumeScopedRollup, which selects last_over_time,
		// max_over_time or avg_over_time per series. Volume granularity is
		// the reader's rule: a LUN workload carries its FlexVol's `volume`,
		// and no matcher here drops it.
		return fmt.Sprintf(`last_over_time(%s%s[%s])`, q, fx, w)
	case QQoSPolicyFixedMaxIOPS:
		return fmt.Sprintf(`last_over_time(qos_policy_fixed_max_throughput_iops%s[%s])`, fx, w)
	case QQoSPolicyFixedMaxMBps:
		return fmt.Sprintf(`last_over_time(qos_policy_fixed_max_throughput_mbps%s[%s])`, fx, w)
	case QAggrStatus:
		return fmt.Sprintf(`last_over_time(aggr_new_status%s[%s])`, fx, w)
	case QAggrSpaceUsed:
		return fmt.Sprintf(`last_over_time(aggr_space_used%s[%s])`, fx, w)
	case QAggrSpaceTotal:
		return fmt.Sprintf(`last_over_time(aggr_space_total%s[%s])`, fx, w)
	case QNetAppNodeStatus:
		return fmt.Sprintf(`last_over_time(node_new_status%s[%s])`, fx, w)
	case QNetAppNodeLabels, QNetAppNodeCPUBusy, QNetAppNodeTotalOps,
		QNetAppNodeTotalLatency, QNetAppNodeTotalData:
		// One grouped arm for the five Harvest controller legs (same shape as
		// the QQoS* and controller-annotation arms): each Query constant IS
		// its bare metric name, so `q` renders it and a hand-typed name cannot
		// drift from the constant. No fixed selector — the identity is the
		// (cluster, node) label pair the reader joins on.
		return fmt.Sprintf(`last_over_time(%s%s[%s])`, q, fx, w)
	case QKubeletVolumeUsedBytes:
		return fmt.Sprintf(`last_over_time(kubelet_volume_stats_used_bytes%s[%s])`, fx, w)
	case QKubeletVolumeCapacityBytes:
		return fmt.Sprintf(`last_over_time(kubelet_volume_stats_capacity_bytes%s[%s])`, fx, w)
	case QServiceGraphTotal:
		// Service-graph metrics come from Alloy/Tempo, not kube-state-metrics.
		// The metric carries a single `cluster` label representing the trace
		// source (client-side) cluster; server-side cluster is recovered at
		// build time via the topology pod-UID index, not via PromQL.
		//
		// The fixed sentinel matcher drops the connector's virtual
		// `user` / `unknown` peers upstream. It is a metric-selection contract,
		// identical for every request — NOT a caller-supplied filter — so it
		// does not violate the "no filters pushed to PromQL" rule.
		return fmt.Sprintf(`rate(traces_service_graph_request_total%s[%s])`, fx, w)
	case QServiceGraphFailedTotal:
		// OPTIONAL Errors counter. Raw label granularity so failures join the
		// total series by exact identity.
		return fmt.Sprintf(`rate(traces_service_graph_request_failed_total%s[%s])`, fx, w)
	case QServiceGraphServerSecondsBucket:
		// OPTIONAL Duration classic histogram.
		//
		// Read RAW — deliberately no upstream `sum by`. Once an
		// endpoint may be resolved from a peer address or a connection string,
		// no low-cardinality label subset identifies an edge: grouping by the
		// pod-pair triple merges every peer-resolved destination of one client
		// pod into a single bucket set, and recovering the distinction means
		// tracking the resolver's full peer-label set in the group-by forever.
		// Series identity has no such coupling. The cost is bucket-count
		// multiplied cardinality on the wire; the metric is OPTIONAL, so a store
		// that refuses the query degrades exactly as an absent one.
		return fmt.Sprintf(`rate(traces_service_graph_request_server_seconds_bucket%s[%s])`, fx, w)
	case QAlerts:
		// Read over the WHOLE window, not at the end instant: the endpoint's
		// contract is "what was true in [start, end]", so an alert that fired
		// and resolved inside the window is part of the answer. The fixed
		// alertstate="firing" selector is rendered first, so a request matcher
		// composes with it rather than replacing it.
		//
		// tlast_over_time (MetricsQL, the QPodContainerInfo precedent) returns
		// the same series selection as last_over_time (its label sets may lack
		// __name__, which no reader keys on), but its VALUE is each
		// series' last-sample Unix timestamp in seconds rather than the
		// constant 1 — the alert's "last seen firing" time. Matching is
		// unaffected. RenderAlertsPortable is the fallback form.
		return fmt.Sprintf(`tlast_over_time(ALERTS%s[%s])`, fx, w)
	case QContainerCPUUsage, QContainerMemoryWorkingSet, QContainerNetworkReceive, QContainerNetworkTransmit,
		QNodeRootCPUUsage, QNodeRootMemoryWorkingSet, QNodeRootNetworkReceive, QNodeRootNetworkTransmit,
		QNodeUsageCPUPressure, QNodeUsageMemoryPressure, QNodeUsageIOPressure, QNodeUsageCPUThrottling:
		// Range-only: each needs a node and a per-pod or per-node aggregation,
		// so it goes through RenderNodeUsage, never through Render.
		return ""
	case QNodeDetailPodCPU, QNodeDetailPodMemory, QNodeDetailNodeUsage, QNodeDetailNodePressure,
		QNodeDetailPodPressure, QNodeDetailContainerPressure, QNodeDetailContainerUnderPressure,
		QNodeDetailCPUUnderPressure, QNodeDetailMemoryUnderPressure, QNodeDetailIOUnderPressure,
		QNodeDetailCapacity:
		// Each needs a node, a step and a lookback that Render has no
		// arguments for, so Router.QueryNodeDetail renders them.
		return ""
	case QUpProbe:
		// count(up), not the bare up: every consumer tests only success and
		// emptiness (count of an empty vector is empty, so an up-less store
		// still answers empty), and one series per store keeps an
		// unauthenticated readiness probe's cost independent of how many
		// targets the store scrapes.
		return `count(up)`
	}
	return ""
}
