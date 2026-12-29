## RENAMED Requirements

- FROM: `### Requirement: Degraded Job annotation family suppresses the CronJob hop`
- TO: `### Requirement: A degraded Job family suppresses the CronJob hop`

- FROM: `### Requirement: Application-rooted recovery reads of the owner and annotation families`
- TO: `### Requirement: Application-rooted recovery reads of the owner and Application families`

- FROM: `### Requirement: A controller's label decides before its annotation`
- TO: `### Requirement: The selected source alone decides a controller's Application`

## ADDED Requirements

### Requirement: Label families queried with a fixed instance-label matcher

Under the label source the reader SHALL consume the eight OPTIONAL **[AECN]** label families that feed the ArgoCD Application, each keyed by its own resource-identity label and each queried with the fixed, request-invariant matcher `label_app_kubernetes_io_instance!=""`. The matcher SHALL be output-preserving. No other `kube_*_labels` family SHALL be read for an Application. Under the annotation source the reader SHALL NOT issue any of the eight.

#### Scenario: Eight label families

- **WHEN** a `/v1/graph` build runs under the default Application source
- **THEN** the reader issues `kube_deployment_labels{cluster, namespace, deployment, label_app_kubernetes_io_instance!="", ...}` **[AECN]**
- **AND** `kube_statefulset_labels{cluster, namespace, statefulset, label_app_kubernetes_io_instance!="", ...}` **[AECN]**
- **AND** `kube_daemonset_labels{cluster, namespace, daemonset, label_app_kubernetes_io_instance!="", ...}` **[AECN]**
- **AND** `kube_replicaset_labels{cluster, namespace, replicaset, label_app_kubernetes_io_instance!="", ...}` **[AECN]**
- **AND** `kube_job_labels{cluster, namespace, job_name, label_app_kubernetes_io_instance!="", ...}` **[AECN]** — the Job family's identity label is `job_name`, not `job`
- **AND** `kube_cronjob_labels{cluster, namespace, cronjob, label_app_kubernetes_io_instance!="", ...}` **[AECN]**
- **AND** `kube_service_labels{cluster, namespace, service, label_app_kubernetes_io_instance!="", ...}` **[AECN]**
- **AND** `kube_persistentvolumeclaim_labels{cluster, namespace, persistentvolumeclaim, label_app_kubernetes_io_instance!="", ...}` **[AECN]**
- **AND** each family carries the `label_app_kubernetes_io_instance` label only under the operator's `--metric-labels-allowlist=<plural-resource>=[app.kubernetes.io/instance]`

#### Scenario: Fixed instance-label matcher is output-preserving

- **WHEN** a label family holds series whose `label_app_kubernetes_io_instance` is absent or empty
- **THEN** excluding them upstream changes neither a resolved Application nor the missing-`cluster` diagnostic tally, because the reader discards a series with an empty value before it is counted or keyed

#### Scenario: Store without the label families

- **WHEN** the source is `label` and the upstream holds none of the eight families, or none of their series carries the label
- **THEN** each query returns an empty vector, the build does not fail, and no entity of the body carries an `application`, whatever tracking-ids the upstream holds

#### Scenario: Annotation source issues no label family

- **WHEN** a build runs under the annotation source against an upstream that holds the eight label families
- **THEN** none of the eight is queried

## MODIFIED Requirements

### Requirement: Topology series consumed

The topology reader SHALL consume at minimum the `kube-state-metrics` series listed in this requirement's scenarios, each carrying a `cluster` external label, and SHALL query every series at its bare (unprefixed) name — there is no configurable metric-name prefix. A request with no selector-level filter SHALL issue each query exactly as listed, with no request-scoped matcher.

#### Scenario: Tags name the request-scoped matchers a series receives

- **WHEN** a consumed series is tagged in this spec
- **THEN** **[AECN]** means it receives the `az`, `env`, `cluster`, `namespace` request-scoped matchers and **[AEC]** means it receives `az`, `env`, `cluster` (see "Request-scoped upstream selectors")

#### Scenario: Pod, node and claim-binding series consumed

- **WHEN** a `/v1/graph` build runs
- **THEN** the reader consumes `kube_pod_info{cluster, namespace, pod, uid, node, pod_ip, host_ip, ...}` **[AECN]**, surfacing `pod_ip` when present; `host_ip` is not read
- **AND** it consumes `kube_node_info{cluster, node, ...}` **[AEC]**
- **AND** it consumes `kube_node_status_addresses{cluster, node, type=~"ExternalIP|InternalIP", address, ...}` **[AEC]**, whose anchored alternation selects exactly the two address types; ExternalIP is preferred and InternalIP is the fallback for the node `ipaddress` attribute
- **AND** it consumes `kube_pod_spec_volumes_persistentvolumeclaims_info{cluster, namespace, pod, volume, claim_name, ...}` **[AECN]**
- **AND** it consumes `kube_node_labels{cluster, node, label_*, ...}` **[AEC]**

#### Scenario: Optional service and endpointslice series consumed

- **WHEN** a `/v1/graph` build runs
- **THEN** the reader consumes the OPTIONAL `kube_service_info{cluster, namespace, service, cluster_ip, ...}` **[AECN]** and `kube_endpointslice_endpoints{cluster, namespace, endpointslice, address, targetref_kind, targetref_name, targetref_namespace, ...}` **[AECN]**, which feed the service/endpoint indexes
- **AND** it consumes the OPTIONAL `kube_endpointslice_labels{cluster, namespace, endpointslice, label_kubernetes_io_service_name, ...}` **[AECN]**, which joins each slice back to its owning service

#### Scenario: Optional owner series consumed

- **WHEN** a `/v1/graph` build runs
- **THEN** the reader consumes the OPTIONAL `kube_pod_owner{cluster, namespace, pod, owner_kind, owner_name, owner_is_controller, ...}` **[AECN]**, which feeds the pod controller-owner attribute and, through the resolved owner, the pod ArgoCD Application attribute
- **AND** it consumes the OPTIONAL `kube_replicaset_owner{cluster, namespace, replicaset, owner_kind, owner_name, ...}` **[AECN]**, which resolves a ReplicaSet pod owner up to its owning Deployment
- **AND** it consumes the OPTIONAL `kube_job_owner` **[AECN]** under the fixed matchers of "Job-owner series queried with fixed CronJob matchers"
- **AND** it SHALL NOT read any `argocd_tracking_id` label from `kube_pod_owner`; that label is no longer part of the series contract

#### Scenario: Optional claim, container and node-condition series consumed

- **WHEN** a `/v1/graph` build runs
- **THEN** the reader consumes the OPTIONAL `kube_persistentvolumeclaim_info{cluster, namespace, persistentvolumeclaim, storageclass, volumename, ...}` **[AECN]**, which feeds the PVC `storageclass` attribute and — via the `volumename` label — the PVC `volumename` label that roots the NetApp Harvest join defined by the `netapp-storage-graph` capability
- **AND** it consumes the OPTIONAL `kube_pod_container_info{cluster, namespace, pod, uid, container, image, ...}` **[AECN]**, one series per container, which feeds the per-pod container list attribute; its cardinality multiplies with image variants and with pod churn inside the window, so it is the first family to meet an upstream series limit (see "Query errors degrade only the high-cardinality topology legs")
- **AND** it consumes the OPTIONAL `kube_node_status_condition{cluster, node, condition="Ready", status, ...}` **[AEC]**, which feeds the K8s node `ready_status` attribute; the `condition="Ready"` selector is a fixed, request-invariant metric-selection contract, and the `status` label carries `true`/`false`/`unknown` **matched case-insensitively** (stock kube-state-metrics lowercases the value, while an exporter re-publishing the raw Kubernetes `v1.ConditionStatus` enum verbatim emits `True`/`False`/`Unknown`), with the active row's sample value being `1`

#### Scenario: Optional PVC and service label series consumed

- **WHEN** a `/v1/graph` build runs under the label source
- **THEN** the reader consumes the OPTIONAL `kube_persistentvolumeclaim_labels{cluster, namespace, persistentvolumeclaim, label_app_kubernetes_io_instance!="", ...}` **[AECN]**, which feeds the PVC ArgoCD Application attribute; its `label_app_kubernetes_io_instance` label is kube-state-metrics' sanitised form of the `app.kubernetes.io/instance` label and requires the operator's `--metric-labels-allowlist=persistentvolumeclaims=[app.kubernetes.io/instance]`
- **AND** it consumes the OPTIONAL `kube_service_labels{cluster, namespace, service, label_app_kubernetes_io_instance!="", ...}` **[AECN]**, which feeds the service ArgoCD Application attribute; its `label_app_kubernetes_io_instance` label requires the operator's `--metric-labels-allowlist=services=[app.kubernetes.io/instance]`

#### Scenario: Optional PVC and service annotation series consumed

- **WHEN** a `/v1/graph` build runs under the annotation source
- **THEN** the reader consumes the OPTIONAL `kube_persistentvolumeclaim_annotations{cluster, namespace, persistentvolumeclaim, annotation_argocd_argoproj_io_tracking_id, ...}` **[AECN]**, which feeds the PVC ArgoCD Application attribute; its `annotation_argocd_argoproj_io_tracking_id` label is kube-state-metrics' sanitised form of the `argocd.argoproj.io/tracking-id` annotation and requires the operator's `--metric-annotations-allowlist=persistentvolumeclaims=[argocd.argoproj.io/tracking-id]`
- **AND** it consumes the OPTIONAL `kube_service_annotations{cluster, namespace, service, annotation_argocd_argoproj_io_tracking_id, ...}` **[AECN]**, which feeds the service ArgoCD Application attribute; its `annotation_argocd_argoproj_io_tracking_id` label requires the operator's `--metric-annotations-allowlist=services=[argocd.argoproj.io/tracking-id]`
- **AND** neither query carries a fixed selector

#### Scenario: Kubelet and Harvest series matchers

- **WHEN** a build reads the kubelet volume-stats series of "PVC usage from kubelet volume stats"
- **THEN** those series are **[AECN]**
- **AND** the NetApp Harvest series of the `netapp-storage-graph` capability receive **no** request-scoped matcher (that capability's "Harvest legs are zone-routed and carry no request matcher"), while the `az` dimension still selects their backends (the `upstream-backend-routing` capability's zone rule)

#### Scenario: Missing optional family

- **WHEN** the upstream contains `kube_pod_info` and `kube_node_info` but no `kube_node_labels` series for the window
- **THEN** the reader produces a valid topology with empty `labels` maps on node entities and does not fail the build

#### Scenario: StorageClass info metric absent

- **WHEN** the upstream contains `kube_storageclass_info` series for the window
- **THEN** the reader never queries the metric (it is removed from the topology fan-out), no `storageclass` entity is materialised, and PVC entities still resolve their `storageclass` attribute from `kube_persistentvolumeclaim_info`

#### Scenario: Trident custom-resource metrics absent

- **WHEN** the upstream contains (or lacks) `kube_tridentvolume_info` / `kube_tridentbackend_info` series for the window
- **THEN** the reader never queries either metric (the Trident chain is removed from the topology fan-out) and the PVC `svm` label resolves solely via the `netapp-storage-graph` capability's `volume_labels` join

#### Scenario: Pod-level tracking-id label is not read

- **WHEN** the upstream contains `kube_pod_owner` series carrying a non-empty `argocd_tracking_id` label
- **THEN** the reader ignores that label entirely and resolves each pod's Application solely from its controller — a pod whose controller has no Application in the selected source has no `application` attribute even though the pod-level label is populated

#### Scenario: Namespace-scoped series narrowed at the source

- **WHEN** a build runs with the namespace filter `shop` against an upstream holding pods in `shop` and `payments`
- **THEN** every **[AECN]** series is issued with `namespace="shop"`, every **[AEC]** series is issued without a namespace matcher, the topology holds only `shop` pods, claims, services, and endpoints, and every node of the loaded clusters

### Requirement: Controller-annotation families queried with a fixed tracking-id matcher

Under the annotation source the reader SHALL consume six OPTIONAL **[AECN]** controller-annotation families that feed the pod ArgoCD Application attribute, each keyed by its own resource-identity label and each queried with the fixed, request-invariant matcher `annotation_argocd_argoproj_io_tracking_id!=""`. The matcher SHALL be output-preserving. Under the label source the reader SHALL NOT issue any of the six.

#### Scenario: Six controller-annotation families

- **WHEN** a `/v1/graph` build runs under the annotation source
- **THEN** the reader issues `kube_deployment_annotations{cluster, namespace, deployment, annotation_argocd_argoproj_io_tracking_id!="", ...}` **[AECN]**
- **AND** `kube_statefulset_annotations{cluster, namespace, statefulset, annotation_argocd_argoproj_io_tracking_id!="", ...}` **[AECN]**
- **AND** `kube_daemonset_annotations{cluster, namespace, daemonset, annotation_argocd_argoproj_io_tracking_id!="", ...}` **[AECN]**
- **AND** `kube_replicaset_annotations{cluster, namespace, replicaset, annotation_argocd_argoproj_io_tracking_id!="", ...}` **[AECN]**
- **AND** `kube_job_annotations{cluster, namespace, job_name, annotation_argocd_argoproj_io_tracking_id!="", ...}` **[AECN]** — the Job family's identity label is `job_name`, not `job`
- **AND** `kube_cronjob_annotations{cluster, namespace, cronjob, annotation_argocd_argoproj_io_tracking_id!="", ...}` **[AECN]**
- **AND** each family carries the `annotation_argocd_argoproj_io_tracking_id` label only under the operator's `--metric-annotations-allowlist=<plural-resource>=[argocd.argoproj.io/tracking-id]`

#### Scenario: Fixed tracking-id matcher is output-preserving

- **WHEN** kube-state-metrics emits one series per workload object of a kind, whether or not the annotation is allowlisted or present
- **THEN** restricting the query to annotated objects resolves the same set of pods to the same Applications and leaves the missing-`cluster` diagnostic tally unchanged, because the reader discards every series whose tracking-id is empty before it is counted or keyed
- **AND** since PromQL treats an absent label as the empty string, a build against a kube-state-metrics with no annotation allowlist receives an empty vector rather than one series per workload object

#### Scenario: Annotation allowlist not configured yields an empty vector

- **WHEN** the source is `annotation` and kube-state-metrics runs the `deployments` collector but no `--metric-annotations-allowlist` entry for it, so every `kube_deployment_annotations` series lacks the `annotation_argocd_argoproj_io_tracking_id` label
- **THEN** the query returns no series at all (the fixed matcher excludes a series whose label is absent), no pod resolves an Application from that family, the build does not fail, and the outcome is indistinguishable from the family being absent

### Requirement: Topology family selection per endpoint

A `/v1/graph` build SHALL issue every topology family unrestricted, except as "All families queried" states. A `/v1/storage-graph` build SHALL issue only the subset that the `storage-graph-api` capability's "Storage build reads every family by reference" requirement defines, reading `ALERTS` under the request-scoped matchers alone and every other family by reference.

#### Scenario: Storage build reads only what its body can carry

- **WHEN** a `/v1/storage-graph` build runs
- **THEN** the families whose output that body cannot carry are not read at all
- **AND** `ALERTS` is the one family read across the whole requested zone
- **AND** every other family is read **by reference** — restricted to the object names the request's root or the families read before it actually carry — composed with the family's fixed selector and the request-scoped matchers of "Topology series consumed"

#### Scenario: By-reference restriction keys

- **WHEN** a `/v1/storage-graph` build reads a family by reference
- **THEN** pods are restricted by Kubernetes node or by `(namespace, pod)` pair, claim bindings by `(namespace, pod)` pair or by `(namespace, claim)` pair, and claims by PersistentVolume or by `(namespace, claim)` pair
- **AND** the selected source's claim family is restricted by `(namespace, claim)` pair or by Application — the instance-label value under the label source, the tracking-id under the annotation source — and the kubelet volume-stats families by `(namespace, claim)` pair
- **AND** Kubernetes nodes are restricted by name, the selected source's controller families by object name or by Application in the same way, and the Harvest families by ONTAP component, token or `(ONTAP cluster, SVM)`

#### Scenario: All families queried

- **WHEN** a `/v1/graph` build runs against an upstream containing all families above
- **THEN** the reader emits exactly one PromQL query per family for the build, the Application families of the source that is not selected excepted, each evaluated at the caller-supplied `end` over `end - start`; a `/v1/storage-graph` build against the same upstream issues only the subset the `storage-graph-api` capability defines, its by-reference families one query per chunk of their scope
- **AND** under the label source none of the eight annotation families (six controller kinds, Service, PersistentVolumeClaim) is issued, and under the annotation source none of the eight label families is
- **AND** either source gives the same number of queries
- **AND** a Harvest QoS workload family is restricted to the volumes the build's claims matched: one query per chunk of them, none when no claim matched

#### Scenario: Storage build reads no family but ALERTS across the zone

- **WHEN** a `/v1/storage-graph` build for `?az=zone-a&env=prod&node=worker-1` runs
- **THEN** every query it issues other than `ALERTS` carries a restriction on the family's identity label (or labels) beyond the request-scoped matchers, and `ALERTS` carries the request-scoped matchers alone

### Requirement: Per-family series tally

A family a build does not issue — including a by-reference family whose scope came out empty — SHALL be absent from that build's per-family series tally, never reported as zero. A by-reference family's count SHALL be the count of series its restriction matched.

#### Scenario: Zero means read and matched nothing

- **WHEN** a build issues a family and the query matches no series
- **THEN** that family's tally entry is zero, meaning "read, matched nothing"
- **AND** a family the build did not issue carries no tally key at all

#### Scenario: Storage build tallies a by-reference family by what it matched

- **WHEN** a `/v1/storage-graph` build under the label source loads pods owned by two StatefulSets and no other controller kind
- **THEN** the build's per-family tally carries `kube_statefulset_labels` with the count of series its `statefulset` restriction matched and carries no key at all for `kube_replicaset_owner`, `kube_job_owner`, `kube_deployment_labels`, `kube_daemonset_labels`, `kube_replicaset_labels`, `kube_job_labels`, `kube_cronjob_labels` or any annotation family
- **AND** under the annotation source the same holds with the annotation and label families exchanged

### Requirement: Optional topology families degrade when absent

When an OPTIONAL topology family is absent, or no series of it matches a given entity, the reader SHALL still build a valid topology, SHALL NOT fail the build, and SHALL omit only what that family would have supplied.

#### Scenario: Service and endpointslice families absent

- **WHEN** kube-state-metrics does not export services or endpointslices, so the three service/endpointslice families are absent
- **THEN** the service/endpoint indexes are simply empty and connection-string resolution in the pod-service-graph reader degrades gracefully: `"://"` service endpoints that cannot be resolved against an empty index become `external/<label>` nodes

#### Scenario: Indexes under a selector-level filter

- **WHEN** a build runs under a selector-level filter
- **THEN** the service/endpoint indexes hold only the in-scope services and the in-scope backing pods

#### Scenario: PVC info unmatched for one claim

- **WHEN** `kube_persistentvolumeclaim_info` is present but no series matches a given PVC
- **THEN** that PVC carries no `storageclass` attribute and no `volumename` label (and hence no `svm` label and no `pvc-to-netapp-aggr` edge — see the `netapp-storage-graph` capability)
- **AND** the Cytoscape serialiser nests that PVC under its namespace group (`cluster > namespace > pvc`) like any other PVC

#### Scenario: Controller instance label unmatched or empty

- **WHEN** under the label source no controller-label series matches a given pod's resolved controller owner, or the matched series carry no value
- **THEN** that pod carries no `application` attribute and nests directly under its `controller` group (or its namespace group when it also has no controller owner), and the build does not fail

#### Scenario: Controller annotation unmatched or empty

- **WHEN** under the annotation source no controller-annotation series matches a given pod's resolved controller owner, or the matched series carry no value
- **THEN** that pod carries no `application` attribute and nests directly under its `controller` group (or its namespace group when it also has no controller owner), and the build does not fail

#### Scenario: Service and endpointslice metrics absent

- **WHEN** the upstream contains `kube_pod_info` and `kube_node_info` but no `kube_service_info`, `kube_endpointslice_endpoints`, or `kube_endpointslice_labels` series for the window
- **THEN** the reader produces a valid topology with empty service/endpoint indexes, the build does not fail, and any `"://"` connection-string endpoint that would otherwise resolve to an in-cluster service falls back to an `external/<label>` node with empty `labels`

#### Scenario: PVC info metric absent

- **WHEN** the upstream contains `kube_pod_spec_volumes_persistentvolumeclaims_info` but no `kube_persistentvolumeclaim_info` series for the window
- **THEN** the reader produces a valid topology in which every PVC entity has no `storageclass` attribute, carries no `volumename` or `svm` label, emits no `pvc-to-netapp-aggr` edge, the build does not fail, and the serialiser nests every PVC under its namespace group

#### Scenario: Container info metric absent

- **WHEN** the upstream contains `kube_pod_info` but no `kube_pod_container_info` series for the window
- **THEN** the reader produces a valid topology in which every pod entity carries no `containers` attribute, and the build does not fail

#### Scenario: Node status-condition metric absent

- **WHEN** the upstream contains `kube_node_info` but no `kube_node_status_condition` series for the window
- **THEN** the reader produces a valid topology in which every K8s node entity carries no `ready_status` attribute, and the build does not fail

#### Scenario: PVC/service label metrics absent

- **WHEN** under the label source the upstream contains `kube_persistentvolumeclaim_info` and `kube_service_info` but no `kube_persistentvolumeclaim_labels` or `kube_service_labels` series for the window, and no mounting pod resolves an Application
- **THEN** the reader produces a valid topology in which every PVC and service entity carries no `application` attribute and nests under its namespace group, and the build does not fail

#### Scenario: PVC/service annotation metrics absent

- **WHEN** under the annotation source the upstream contains `kube_persistentvolumeclaim_info` and `kube_service_info` but no `kube_persistentvolumeclaim_annotations` or `kube_service_annotations` series for the window, and no mounting pod resolves an Application
- **THEN** the reader produces a valid topology in which every PVC and service entity carries no `application` attribute and nests under its namespace group, and the build does not fail

#### Scenario: Controller label metrics absent

- **WHEN** under the label source the upstream contains `kube_pod_owner` and `kube_replicaset_owner` but none of the six controller-label families and no `kube_job_owner` series for the window
- **THEN** the reader produces a valid topology in which every pod entity keeps its `owner` attribute and carries no `application` attribute, no PVC inherits an Application from a mounting pod, and the build does not fail

#### Scenario: Controller annotation metrics absent

- **WHEN** under the annotation source the upstream contains `kube_pod_owner` and `kube_replicaset_owner` but none of the six controller-annotation families and no `kube_job_owner` series for the window
- **THEN** the reader produces a valid topology in which every pod entity keeps its `owner` attribute and carries no `application` attribute, no PVC inherits an Application from a mounting pod, and the build does not fail

#### Scenario: Store with only annotations under the label source

- **WHEN** the source is `label` and the upstream holds tracking-ids for every workload, Service and claim but no instance label on any of them
- **THEN** no entity carries an `application` attribute, the build does not fail, and no Application family is named among its degraded inputs

### Requirement: Query errors degrade only the high-cardinality topology legs

A query error SHALL be handled separately from an empty vector. Outside the fail-closed endpoints, a query error on the selected source's ReplicaSet family, its Job family or `kube_pod_container_info` SHALL be logged, named among the build's degraded inputs, and that family treated as an empty vector, while every other kube-state-metrics topology leg, the other Application families of the selected source included, SHALL fail the build. Caller-originated cancellation SHALL still fail the request.

#### Scenario: Accumulating-cardinality legs degrade

- **WHEN** an estate retains ReplicaSets under a Deployment's `revisionHistoryLimit` and Jobs under a CronJob's history limits
- **THEN** `kube_replicaset_labels` or `kube_replicaset_annotations` (one series per retained ReplicaSet) and `kube_job_labels` or `kube_job_annotations` (one per retained Job) accumulate cardinality with history rather than tracking the live object count, so they can exceed an upstream series or sample limit in an estate whose live object count is unremarkable
- **AND** they degrade rather than fail, because losing an `application` string is never worth failing the whole graph

#### Scenario: Multiplying-cardinality leg degrades

- **WHEN** `kube_pod_container_info` is read over the whole window
- **THEN** its cardinality multiplies with the live object count — one series per container per image variant, and one per pod that existed at any instant of the window, so pod churn inflates it further — making it the largest kube-state-metrics family and the first to meet a memory-derived upstream series limit
- **AND** it degrades rather than fails, because the `containers` attribute it feeds is a presentation attribute whose loss is subtractive

#### Scenario: Degrading leg reports through the build without what it supplied

- **WHEN** one of the degrading legs fails upstream
- **THEN** the failure is logged, the family is treated as an empty vector, and the build completes without what that family would have supplied
- **AND** caller-originated cancellation — a build timeout or a disconnected client — still fails the request on these legs, since the caller is no longer waiting for any result

#### Scenario: Accumulating-cardinality family degrades on a query error

- **WHEN** the selected source's ReplicaSet or Job query — `kube_replicaset_labels` or `kube_job_labels` under the label source, `kube_replicaset_annotations` or `kube_job_annotations` under the annotation source — fails upstream — a timeout, a 5xx, or a series/sample limit exceeded — while the caller's own deadline has not expired
- **THEN** the failure is logged, that family is treated as an empty vector, every other family still resolves, pods owned by a bare ReplicaSet (or a Job) carry no `application` attribute, and the request returns a valid `200` graph
- **AND** the build's degraded inputs name the failed query

#### Scenario: A required label family fails the build

- **WHEN** the source is `label` and the `kube_deployment_labels`, `kube_statefulset_labels`, `kube_daemonset_labels`, `kube_cronjob_labels`, `kube_service_labels`, `kube_persistentvolumeclaim_labels`, or `kube_job_owner` query of a `/v1/graph` build fails upstream
- **THEN** the build fails and the request returns an error, as it does for every other kube-state-metrics topology leg

#### Scenario: A required annotation family still fails the build

- **WHEN** the source is `annotation` and the `kube_deployment_annotations`, `kube_statefulset_annotations`, `kube_daemonset_annotations`, `kube_cronjob_annotations`, `kube_service_annotations`, `kube_persistentvolumeclaim_annotations`, or `kube_job_owner` query fails upstream
- **THEN** the build fails and the request returns an error, as it does for every other kube-state-metrics topology leg

#### Scenario: A failed label query on a storage build

- **WHEN** a `kube_deployment_labels` or `kube_job_labels` query of a `/v1/storage-graph` build fails
- **THEN** the request fails with an upstream error naming that query

#### Scenario: Caller cancellation still fails a degrading family

- **WHEN** the selected source's Job query (`kube_job_labels` or `kube_job_annotations`) fails because the caller's own context is already done — the build timeout elapsed or the client disconnected
- **THEN** the request fails rather than degrading, since the failure is the caller's deadline rather than an upstream fault

#### Scenario: Container info query error degrades

- **WHEN** the `kube_pod_container_info` query fails with an upstream error (for example a series-limit rejection) while every other family succeeds
- **THEN** the build completes, no pod entity carries a `containers` attribute, `kube_state_graph_upstream_query_failures_total{query="kube_pod_container_info"}` increments by 1, and every other attribute, node and edge is unchanged

#### Scenario: Caller cancellation still fails the container leg

- **WHEN** the caller's context is already cancelled when the `kube_pod_container_info` query returns its error
- **THEN** the build returns an error rather than degrading

### Requirement: A degraded Job family suppresses the CronJob hop

A degrade SHALL be **subtractive** for controllers and their pods: it removes Applications the failed family would have supplied and never substitutes a different one. When the selected source's Job query — `kube_job_labels` or `kube_job_annotations` — fails, the reader SHALL suppress the Job → CronJob hop for that build rather than let every Job miss fall through to its owning CronJob's Application. A node detail that loses that query SHALL suppress the hop in the same way.

#### Scenario: A claim inherits from the mounters that still resolve one

- **WHEN** a PVC has no Application of its own, a Job's pod resolving `a` and a StatefulSet's pod resolving `b` mount it, and the selected source's Job query fails
- **THEN** the Job's pod has no Application and the PVC inherits `b`

#### Scenario: Why the hop needs the Job family

- **WHEN** the selected source's Job family was not read because its query failed
- **THEN** the reader cannot establish that a Job has no Application of its own, the fact the hop is taken on, so the hop is suppressed
- **AND** a Job that genuinely has no Application of its own therefore also resolves none while that leg is degraded

#### Scenario: Bare ReplicaSet needs no gate

- **WHEN** the selected source's ReplicaSet query fails
- **THEN** no equivalent gate applies, because a bare ReplicaSet has no further ancestor to consult and its miss resolves nothing either way

#### Scenario: A degraded Job label family suppresses the CronJob hop

- **WHEN** under the label source the `kube_job_labels` query of a `/v1/graph` build fails upstream while `kube_job_owner` and `kube_cronjob_labels` both resolve, and a pod is owned by a Job under a CronJob that carries the instance label `reports`
- **THEN** the request returns `200`, the pod carries no `application` attribute, and the build's degraded inputs name `kube_job_labels`
- **AND** the same fixture with the Job family read but genuinely empty resolves `reports` through the hop

#### Scenario: A degraded Job annotation family suppresses the CronJob hop

- **WHEN** under the annotation source the `kube_job_annotations` query fails upstream while `kube_job_owner` and `kube_cronjob_annotations` both resolve, and a pod is owned by a Job that carries its own tracking-id under a CronJob that carries a different one
- **THEN** the pod carries no `application` attribute — the hop is suppressed for the build, so the pod is never attributed to the CronJob's Application — while the same fixture with the Job family read but genuinely empty still resolves the CronJob's Application through the hop

### Requirement: Pod ArgoCD Application attribute

The topology reader SHALL resolve each pod's **ArgoCD Application** from its **controller**, as "The selected source alone decides a controller's Application" states, and surface it as a typed, nullable `application` attribute (a string), serialised as `data.application` (`omitempty`) and **never inside `labels`**. It SHALL NOT read any `argocd_tracking_id` label from `kube_pod_owner`. The controller chain SHALL be its only source.

#### Scenario: The controller is the only annotation source

- **WHEN** ArgoCD applies a workload
- **THEN** it stamps its tracking label or annotation on the workload objects it applies, not on the pods a controller spawns, so the controller is where the selected source is read

#### Scenario: Controller lookup key

- **WHEN** the reader resolves a pod's Application through its controller
- **THEN** the lookup key is the pod's own resolved controller owner from "Pod controller-owner attribute with ReplicaSet skip" — `(cluster, namespace, owner_kind, owner_name)` — so a pod owned through a ReplicaSet is looked up against its already-resolved **Deployment** and no additional owner hop is needed for that case
- **AND** a pod with no controller owner resolves no Application

#### Scenario: Controller-label index

- **WHEN** the reader builds the controller index under the label source
- **THEN** it builds one index keyed `(cluster, namespace, kind, name)` from the six controller-label families, each contributing its own owner kind and identity label
- **AND** owner kind `Deployment` reads `kube_deployment_labels` by `deployment`, `StatefulSet` reads `kube_statefulset_labels` by `statefulset`, and `DaemonSet` reads `kube_daemonset_labels` by `daemonset`
- **AND** owner kind `ReplicaSet` reads `kube_replicaset_labels` by `replicaset`, `Job` reads `kube_job_labels` by `job_name`, and `CronJob` reads `kube_cronjob_labels` by `cronjob`
- **AND** a series whose identity label is empty is skipped, and a series missing the `cluster` label is bucketed under `cluster="unknown"` (the same rule as every other topology series)

#### Scenario: Controller-annotation index

- **WHEN** the reader builds the controller index under the annotation source
- **THEN** it builds one index keyed `(cluster, namespace, kind, name)` from the six controller-annotation families, each contributing its own owner kind and identity label
- **AND** owner kind `Deployment` reads `kube_deployment_annotations` by `deployment`, `StatefulSet` reads `kube_statefulset_annotations` by `statefulset`, and `DaemonSet` reads `kube_daemonset_annotations` by `daemonset`
- **AND** owner kind `ReplicaSet` reads `kube_replicaset_annotations` by `replicaset`, `Job` reads `kube_job_annotations` by `job_name`, and `CronJob` reads `kube_cronjob_annotations` by `cronjob`
- **AND** a series whose identity label is empty is skipped, and a series missing the `cluster` label is bucketed under `cluster="unknown"` (the same rule as every other topology series)

#### Scenario: Unconfigured allowlist and missing label emit no Application

- **WHEN** the allowlist of the selected source is not configured (the common state under stock kube-state-metrics), so its controller families return empty vectors
- **THEN** no pod resolves an Application from the controller chain and the build does not fail
- **AND** when the selected source's value is absent, empty, or unmatched for a pod, the reader emits a nil `application` so `data.application` is omitted entirely, never an empty string or any application key in `labels`

#### Scenario: Application adds no node or edge type

- **WHEN** a pod carries an `application`
- **THEN** no new node or edge type is introduced — the Application is a typed attribute on the existing `type="pod"` node (the same precedent as the `owner` attribute), keeping `labels` a strict `map[string]string` of typological metadata

#### Scenario: Pod whose Deployment carries the instance label

- **WHEN** under the label source `kube_pod_owner{cluster="cluster-alpha", namespace="shop", pod="checkout-1", owner_kind="ReplicaSet", owner_name="checkout-7f9c", owner_is_controller="true"}`, `kube_replicaset_owner{cluster="cluster-alpha", namespace="shop", replicaset="checkout-7f9c", owner_kind="Deployment", owner_name="checkout"}` and `kube_deployment_labels{cluster="cluster-alpha", namespace="shop", deployment="checkout", label_app_kubernetes_io_instance="storefront"}` are present
- **THEN** the emitted pod entity has `application="storefront"`, `owner={kind:"Deployment", name:"checkout"}`, and no instance-label key in `labels`

#### Scenario: Pod with a full ArgoCD tracking-id

- **WHEN** under the annotation source `kube_pod_owner{cluster="cluster-alpha", namespace="shop", pod="checkout-1", owner_kind="ReplicaSet", owner_name="checkout-7f9c", owner_is_controller="true"}`, `kube_replicaset_owner{cluster="cluster-alpha", namespace="shop", replicaset="checkout-7f9c", owner_kind="Deployment", owner_name="checkout"}` and `kube_deployment_annotations{cluster="cluster-alpha", namespace="shop", deployment="checkout", annotation_argocd_argoproj_io_tracking_id="storefront:apps/Deployment:shop/checkout"}` are present
- **THEN** the emitted pod entity has `application="storefront"` (the segment before the first `:`), `owner={kind:"Deployment", name:"checkout"}`, and no tracking-id key in `labels`

#### Scenario: Pod owned directly by a StatefulSet

- **WHEN** a pod's resolved owner is `{kind:"StatefulSet", name:"mongo"}` and, under the label source, `kube_statefulset_labels{cluster="cluster-alpha", namespace="db", statefulset="mongo", label_app_kubernetes_io_instance="mongo"}` is present — or, under the annotation source, `kube_statefulset_annotations{cluster="cluster-alpha", namespace="db", statefulset="mongo", annotation_argocd_argoproj_io_tracking_id="mongo:apps/StatefulSet:db/mongo"}`
- **THEN** the emitted pod entity has `application="mongo"`

#### Scenario: Pod owned directly by a DaemonSet

- **WHEN** a pod's resolved owner is `{kind:"DaemonSet", name:"fluentd"}` and, under the label source, `kube_daemonset_labels{cluster="cluster-alpha", namespace="platform", daemonset="fluentd", label_app_kubernetes_io_instance="logging"}` is present — or, under the annotation source, `kube_daemonset_annotations{cluster="cluster-alpha", namespace="platform", daemonset="fluentd", annotation_argocd_argoproj_io_tracking_id="logging:apps/DaemonSet:platform/fluentd"}`
- **THEN** the emitted pod entity has `application="logging"`

#### Scenario: Pod owned by a bare ReplicaSet

- **WHEN** a pod's resolved owner is `{kind:"ReplicaSet", name:"adhoc-rs"}` (no owning Deployment) and, under the label source, `kube_replicaset_labels{cluster="cluster-alpha", namespace="shop", replicaset="adhoc-rs", label_app_kubernetes_io_instance="adhoc"}` is present — or, under the annotation source, `kube_replicaset_annotations{cluster="cluster-alpha", namespace="shop", replicaset="adhoc-rs", annotation_argocd_argoproj_io_tracking_id="adhoc:apps/ReplicaSet:shop/adhoc-rs"}`
- **THEN** the emitted pod entity has `application="adhoc"`

#### Scenario: Pod with no ArgoCD label

- **WHEN** a pod's resolved owner is `{kind:"Deployment", name:"checkout"}` and the selected source's Deployment family has no series for it, or one with an empty value
- **THEN** the emitted pod entity has a nil `application` (`data.application` omitted entirely) and carries no application key in `labels`

#### Scenario: Pod with no controller owner

- **WHEN** no `kube_pod_owner` series with `owner_is_controller="true"` exists for a pod
- **THEN** the emitted pod entity has a nil `application` and no controller lookup is attempted

#### Scenario: ArgoCD label absent entirely

- **WHEN** the upstream contains `kube_pod_owner` series but none of the selected source's six controller families for the window
- **THEN** the reader produces a valid topology with no `application` on any pod and does not fail the build

### Requirement: Job to CronJob hop for the pod Application

When a pod's resolved owner kind is `Job` and that Job has no Application of its own in the selected source, the reader SHALL resolve the Job's owning CronJob via `kube_job_owner` and use that CronJob's Application from the same source. The hop SHALL be **resolution-only**: it SHALL NOT change the pod's `owner` attribute or its `controller` compound group.

#### Scenario: Hop lookup keys

- **WHEN** the hop is taken
- **THEN** the reader reads `kube_job_owner` keyed `(cluster, namespace, job_name=<owner_name>)`, selecting the series with `owner_is_controller="true"` and `owner_kind="CronJob"`, and looks the index up again at `(cluster, namespace, "CronJob", <owner_name of the job_owner series>)`
- **AND** the pod's `owner` stays `{kind:"Job", name:<job>}`

#### Scenario: Why the hop exists

- **WHEN** the Kubernetes CronJob controller creates a Job
- **THEN** it propagates only `spec.jobTemplate.metadata` labels and annotations onto the Job — never the CronJob object's own — so an instance label or tracking-id set on the CronJob alone never reaches the Job and the hop recovers it from the CronJob
- **AND** a Job that has a value of its own in the selected source, applied by ArgoCD or copied from the job template, is resolved by that value before the hop is attempted

#### Scenario: Colliding CronJob owners

- **WHEN** more than one controller CronJob owner is reported for a Job (a defensive collision)
- **THEN** the lexically-smallest `owner_name` wins

#### Scenario: Pod owned by a CronJob-created Job

- **WHEN** under the label source a pod's resolved owner is `{kind:"Job", name:"nightly-28901"}`, no `kube_job_labels` series matches that Job, `kube_job_owner{cluster="cluster-alpha", namespace="batch", job_name="nightly-28901", owner_kind="CronJob", owner_name="nightly", owner_is_controller="true"}` is present, and `kube_cronjob_labels{cluster="cluster-alpha", namespace="batch", cronjob="nightly", label_app_kubernetes_io_instance="reports"}` is present
- **THEN** the emitted pod entity has `application="reports"` and its `owner` attribute remains `{kind:"Job", name:"nightly-28901"}` — the hop does not rewrite the owner

#### Scenario: Pod owned by a CronJob-created Job under the annotation source

- **WHEN** under the annotation source the same pod's Job has no `kube_job_annotations` series, the same `kube_job_owner` series is present, and `kube_cronjob_annotations{cluster="cluster-alpha", namespace="batch", cronjob="nightly", annotation_argocd_argoproj_io_tracking_id="reports:batch/CronJob:batch/nightly"}` is present
- **THEN** the emitted pod entity has `application="reports"` and its `owner` attribute remains `{kind:"Job", name:"nightly-28901"}`

#### Scenario: Directly managed Job resolves before the hop

- **WHEN** under the label source a pod's resolved owner is `{kind:"Job", name:"migrate-1"}` and `kube_job_labels{cluster="cluster-alpha", namespace="shop", job_name="migrate-1", label_app_kubernetes_io_instance="migrations"}` is present alongside a `kube_job_owner` series naming a CronJob with a different instance label
- **THEN** the emitted pod entity has `application="migrations"` (the Job's own label wins, whether ArgoCD applied the Job or the label was copied from the job template; the CronJob hop is not attempted)

#### Scenario: A Job's own annotation resolves before the hop under the annotation source

- **WHEN** under the annotation source a pod's resolved owner is `{kind:"Job", name:"migrate-1"}` and `kube_job_annotations{cluster="cluster-alpha", namespace="shop", job_name="migrate-1", annotation_argocd_argoproj_io_tracking_id="migrations:batch/Job:shop/migrate-1"}` is present alongside a `kube_job_owner` series naming a CronJob with a different tracking-id
- **THEN** the emitted pod entity has `application="migrations"` (the Job's own annotation wins; the CronJob hop is not attempted)

### Requirement: Pod Application name parsed from the tracking-id

Under the annotation source a controller's Application SHALL be the part of its tracking-id **before the first `:`**; a value with no `:` SHALL be used verbatim, and an empty leading segment SHALL resolve to **no** Application, never an empty string. Among several distinct non-empty tracking-ids for one controller, the reader SHALL pick the **lexically-smallest** raw value whose derived Application is non-empty. A label value SHALL NOT be parsed.

#### Scenario: One grammar for workloads, services and claims

- **WHEN** under the annotation source a tracking-id in ArgoCD's annotation-based form `<app>:<group>/<kind>:<namespace>/<name>` is parsed
- **THEN** the parse is byte-for-byte the one the service and PVC resolvers use, so a workload, its Service and its PVC derive their Application from one grammar
- **AND** an empty leading segment such as `:apps/Deployment:ns/x` resolves the controller to no Application

#### Scenario: Duplicate tracking-ids pick order-free

- **WHEN** under the annotation source more than one distinct non-empty tracking-id is observed for a single `(cluster, namespace, kind, name)`
- **THEN** the lexically-smallest raw value with a non-empty derived Application is picked, so the emitted entity is stable and order-free across rebuilds, mirroring the service and PVC resolvers

#### Scenario: Pod with a bare Application name (no colon)

- **WHEN** under the annotation source a pod's controller has annotation value `checkout` (no `:`)
- **THEN** the emitted pod entity has `application="checkout"`

#### Scenario: Empty leading segment yields no Application

- **WHEN** under the annotation source a pod's controller has annotation value `:apps/Deployment:shop/checkout`
- **THEN** the emitted pod entity has a nil `application` (`data.application` omitted entirely)

#### Scenario: Deterministic pick on duplicate controller annotation series

- **WHEN** under the annotation source two `kube_deployment_annotations` series for the same `(cluster, namespace, deployment)` report tracking-ids `zeta:apps/Deployment:shop/x` and `alpha:apps/Deployment:shop/x`
- **THEN** every pod owned by that Deployment resolves `application="alpha"` (the lexically-smallest raw value) and the choice is identical across rebuilds

### Requirement: Unsupported owner kinds resolve no pod Application

A pod whose resolved controller owner is of a kind other than Deployment, StatefulSet, DaemonSet, ReplicaSet, Job and CronJob SHALL resolve no Application. The reader SHALL NOT fail the build, SHALL keep the pod's `owner` attribute, and SHALL NOT emit an empty string.

#### Scenario: Kinds without an annotation family

- **WHEN** a pod's resolved owner is a `ReplicationController` (no `kube_replicationcontroller_labels` or `kube_replicationcontroller_annotations` exists), a `Node` (static / mirror pods), or any third-party CRD controller such as argo-rollouts `Rollout` or OpenKruise `CloneSet`
- **THEN** the pod resolves no Application under either source

#### Scenario: Owner kind with no annotation family

- **WHEN** a pod's resolved owner is `{kind:"Rollout", name:"canary"}` or `{kind:"ReplicationController", name:"legacy"}`
- **THEN** the emitted pod entity keeps that `owner`, has a nil `application`, and the build does not fail

### Requirement: Service and PVC ArgoCD Application resolution

The topology reader SHALL resolve an ArgoCD Application name for service and PVC entities from the selected source alone: the instance label of `kube_service_labels` and `kube_persistentvolumeclaim_labels`, used verbatim, or the tracking-id of `kube_service_annotations` and `kube_persistentvolumeclaim_annotations`. It SHALL surface the name on the node's typed `application` attribute and drive its `application` compound-group nesting. It SHALL NOT be added to the entity's `labels` map.

#### Scenario: Label join keys

- **WHEN** the reader resolves a service or PVC Application under the label source
- **THEN** `kube_service_labels` is joined on `(cluster, namespace, service)` and `kube_persistentvolumeclaim_labels` on `(cluster, namespace, persistentvolumeclaim)`, by the same rules as "Annotation join keys"

#### Scenario: Annotation join keys

- **WHEN** the reader resolves a service or PVC Application under the annotation source
- **THEN** `kube_service_annotations` is joined on `(cluster, namespace, service)` to the service entity and `kube_persistentvolumeclaim_annotations` on `(cluster, namespace, persistentvolumeclaim)` to the PVC entity, whose claim name derives from the `claim_name` label of `kube_pod_spec_volumes_persistentvolumeclaims_info`
- **AND** a series missing the `cluster` label is bucketed under `cluster="unknown"` (the same rule as every other topology series)
- **AND** the attribute is the one of graph-api "Pod `application` and `containers` attributes", and the nesting the one of graph-api "Cytoscape compound node grouping"

#### Scenario: Same grammar as the pod Application

- **WHEN** under the annotation source a service or PVC tracking-id is parsed
- **THEN** the Application is derived **identically to the pod ArgoCD Application** (graph-api "Pod `application` and `containers` attributes"): the segment **before the first `:`** of the ArgoCD `<app>:<group>/<kind>:<ns>/<name>` form, or the whole value when it has no `:`
- **AND** a value whose leading segment is empty resolves to **no** Application — the entity is absent from the application index, never present-but-empty

#### Scenario: Label families optional and deterministic

- **WHEN** under the label source `kube_service_labels` or `kube_persistentvolumeclaim_labels` is absent, no series matches a given entity, or the matched series has an empty `label_app_kubernetes_io_instance` label
- **THEN** that entity carries no Application name from this path and the build does not fail
- **AND** when more than one non-empty label value is reported for a single entity, the reader picks the lexically smallest

#### Scenario: Annotation families optional and deterministic

- **WHEN** under the annotation source `kube_service_annotations` or `kube_persistentvolumeclaim_annotations` is absent, no series matches a given entity, or the matched series has an empty `annotation_argocd_argoproj_io_tracking_id` label
- **THEN** that entity carries no Application name from this path and the build does not fail
- **AND** when more than one non-empty tracking-id is reported for a single entity, the reader picks the lexically smallest raw tracking-id value, mirroring the pod resolver, so the resolved Application is byte-stable across rebuilds

#### Scenario: PVC fallback by inheritance

- **WHEN** this path resolves no Application for a **PVC** (the selected source's series is absent, unmatched or empty, or the leading segment of its tracking-id is empty)
- **THEN** a fallback MAY still resolve one by inheritance from a mounting pod — see "PVC ArgoCD Application inheritance from mounting pod"
- **AND** that fallback never applies to service entities

#### Scenario: Service Application resolved from the instance label

- **WHEN** under the label source the upstream provides `kube_service_info{cluster="cluster-alpha", namespace="shop", service="checkout"}` and `kube_service_labels{cluster="cluster-alpha", namespace="shop", service="checkout", label_app_kubernetes_io_instance="checkout"}`
- **THEN** the `cluster-alpha/shop/checkout` service entity resolves Application `checkout`, with no `application` / `label_app_kubernetes_io_instance` key in its `labels`

#### Scenario: PVC Application resolved from the instance label

- **WHEN** under the label source the upstream provides a PVC entity `cluster-alpha/db/data-mongo-0` and `kube_persistentvolumeclaim_labels{cluster="cluster-alpha", namespace="db", persistentvolumeclaim="data-mongo-0", label_app_kubernetes_io_instance="mongo"}`
- **THEN** the `cluster-alpha/db/data-mongo-0` PVC entity resolves Application `mongo`

#### Scenario: Service with only a tracking-id under the label source

- **WHEN** under the label source a service carries tracking-id `checkout:/Service:shop/checkout` and no instance label
- **THEN** the service carries no Application name, nests under its namespace group, and `kube_service_annotations` is not queried

#### Scenario: Service Application resolved from tracking-id annotation

- **WHEN** under the annotation source the upstream provides `kube_service_info{cluster="cluster-alpha", namespace="shop", service="checkout"}` and `kube_service_annotations{cluster="cluster-alpha", namespace="shop", service="checkout", annotation_argocd_argoproj_io_tracking_id="checkout:apps/Deployment:shop/checkout"}`
- **THEN** the `cluster-alpha/shop/checkout` service entity resolves Application `checkout`, with no `application` / `argocd_tracking_id` key in its `labels`

#### Scenario: PVC Application resolved from tracking-id annotation

- **WHEN** under the annotation source the upstream provides a PVC entity `cluster-alpha/db/data-mongo-0` and `kube_persistentvolumeclaim_annotations{cluster="cluster-alpha", namespace="db", persistentvolumeclaim="data-mongo-0", annotation_argocd_argoproj_io_tracking_id="mongo:apps/StatefulSet:db/mongo"}`
- **THEN** the `cluster-alpha/db/data-mongo-0` PVC entity resolves Application `mongo`

#### Scenario: Tracking-id with no colon is verbatim

- **WHEN** under the annotation source a service's `annotation_argocd_argoproj_io_tracking_id` is `web` (no `:`)
- **THEN** the service resolves Application `web`

#### Scenario: Empty leading segment yields no Application

- **WHEN** under the annotation source a PVC's `annotation_argocd_argoproj_io_tracking_id` is `:apps/Deployment:ns/x` (empty leading segment)
- **THEN** the PVC carries no Application name and nests under its namespace group

#### Scenario: Deterministic pick on duplicate tracking-id series

- **WHEN** under the annotation source two `kube_service_annotations` series for `(cluster-alpha, shop, checkout)` carry `annotation_argocd_argoproj_io_tracking_id="b-app:..."` and `="a-app:..."`
- **THEN** the service resolves Application `a-app` (from the lexically smallest raw tracking-id) deterministically across rebuilds

#### Scenario: Deterministic pick on duplicate instance-label series

- **WHEN** under the label source two `kube_service_labels` series for `(cluster-alpha, shop, checkout)` carry `label_app_kubernetes_io_instance="b-app"` and `="a-app"`
- **THEN** the service resolves Application `a-app` deterministically across rebuilds

#### Scenario: Service/PVC without an instance label and no inheritance

- **WHEN** under the label source a service has no matching label series, or a PVC has neither a matching label series **nor** a mounting pod with a resolved Application
- **THEN** that entity carries no Application name, nests under its namespace group, and the build does not fail

#### Scenario: Service/PVC without a tracking-id annotation and no inheritance

- **WHEN** under the annotation source a service has no matching annotation series (or an empty `annotation_argocd_argoproj_io_tracking_id` label), or a PVC has neither a matching/non-empty annotation series **nor** a mounting pod with a resolved Application
- **THEN** that entity carries no Application name, nests under its namespace group, and the build does not fail

### Requirement: PVC ArgoCD Application inheritance from mounting pod

When a PVC entity has **no** ArgoCD Application of its own in the selected source, the topology reader SHALL **inherit** the **lexically-smallest non-empty** Application among the pods that mount it via `pod-mounts-pvc` edges. Inheritance is a strictly-ordered fallback: a PVC's own Application SHALL ALWAYS win and SHALL NEVER be overridden by inheritance.

#### Scenario: Inheritance candidates

- **WHEN** the "Service and PVC ArgoCD Application resolution" path produced no Application for a PVC — the selected source's claim series is absent, unmatched or empty, or, under the annotation source, the leading segment of its tracking-id is empty
- **THEN** for every `pod-mounts-pvc` edge incident to the PVC (source = a pod entity, target = the PVC entity), the mounting pod's own resolved Application (see "Pod ArgoCD Application attribute") is a candidate
- **AND** a mounting pod with no resolved Application contributes no candidate
- **AND** each candidate is the mounting pod's controller-chain Application

#### Scenario: Inherited Application is indistinguishable on the wire

- **WHEN** a PVC inherits an Application
- **THEN** it is baked onto the PVC node's typed `application` attribute (graph-api "Pod `application` and `containers` attributes") and drives the PVC's `application` compound-group nesting (graph-api "Cytoscape compound node grouping") **identically** to one resolved from the claim itself, so the wire output is **indistinguishable** from a natively-resolved PVC Application
- **AND** the inherited value is not added to the PVC's `labels` map

#### Scenario: Inheritance never crosses cluster or namespace

- **WHEN** a PVC inherits an Application
- **THEN** the source pod is in the PVC's own cluster and namespace, because `pod-mounts-pvc` is always intra-cluster and a pod mounts a PVC in its own namespace
- **AND** the inherited Application's compound group (`<cluster>/namespace/<ns>/application/<app>`) nests under the PVC's own namespace

#### Scenario: Inheritance is computed once over the full graph

- **WHEN** a request carries a `?cluster=` / `?namespace=` / `?name=` filter that would drop the mounting pod from the response
- **THEN** the PVC's resolved Application is unchanged, because inheritance is resolved at build time over the fully-assembled graph (all pod entities and all `pod-mounts-pvc` edges present), **before** any projection/filter, and never recomputed per request — consistent with "build once, project many"
- **AND** the result depends only on the **set** of mounting pods and their resolved Applications, independent of edge iteration order, so it is byte-stable across rebuilds

#### Scenario: PVC with no mounting pod

- **WHEN** a PVC has no incident `pod-mounts-pvc` edge, or every mounting pod has no resolved Application
- **THEN** the PVC carries no Application, nests under its namespace group, and the build does not fail

#### Scenario: PVC inherits the mounting pod's Application

- **WHEN** a PVC `cluster-alpha/shop/checkout-data` has no Application of its own in the selected source and a pod `cluster-alpha/<uid>` resolving Application `checkout` mounts it via a `pod-mounts-pvc` edge
- **THEN** the `cluster-alpha/shop/checkout-data` PVC entity resolves Application `checkout`, surfaced on its `application` attribute (no `application` / `argocd_tracking_id` key in `labels`), and nesting it under the `cluster-alpha/namespace/shop/application/checkout` compound group

#### Scenario: Own label wins over inheritance

- **WHEN** under the label source a PVC resolves Application `mongo` from its own instance label — set by ArgoCD or copied by the StatefulSet controller — AND is mounted by a pod resolving Application `checkout`
- **THEN** the PVC keeps Application `mongo` and never inherits `checkout`

#### Scenario: Own annotation wins over inheritance

- **WHEN** under the annotation source a PVC resolves Application `mongo` from its own `annotation_argocd_argoproj_io_tracking_id` AND is mounted by a pod resolving Application `checkout`
- **THEN** the PVC keeps Application `mongo` (its own annotation) and never inherits `checkout`

#### Scenario: Claim with only a tracking-id inherits under the label source

- **WHEN** under the label source a PVC carries tracking-id `mongo:/PersistentVolumeClaim:db/data` and no instance label, and is mounted by a pod resolving Application `checkout`
- **THEN** the PVC inherits `checkout`

#### Scenario: Deterministic lexically-smallest pick across multiple mounting pods

- **WHEN** a PVC with no Application of its own is mounted by two pods resolving Applications `b-app` and `a-app`
- **THEN** the PVC inherits `a-app` (the lexically smallest non-empty candidate) deterministically across rebuilds, independent of edge iteration order

#### Scenario: Mounting pod with no Application yields no inheritance

- **WHEN** a PVC with no Application of its own is mounted only by pods that have no resolved Application
- **THEN** the PVC carries no Application, nests under its namespace group, and the build does not fail

#### Scenario: Inheritance is resolved before projection

- **WHEN** a PVC inherits Application `checkout` from its mounting pod at build time
- **THEN** the PVC node's `application` attribute is `checkout` in the response under any filter projection, because inheritance is resolved over the full graph before projection and is not recomputed per request

### Requirement: Request-scoped upstream selectors

The build SHALL accept four request-scoped selector dimensions — `az`, `env`, `cluster`, `namespace` — each a set of values, and SHALL render them into the upstream PromQL queries as label matchers composed **with** (never replacing) each query's fixed, request-invariant selectors. Which dimensions reach which series SHALL be a hardcoded contract with no configuration surface.

#### Scenario: Fixed selectors the request matchers compose with

- **WHEN** a query is rendered under a request-scoped selector
- **THEN** its fixed selectors are kept: `type=~"ExternalIP|InternalIP"`, `condition="Ready"`, `owner_kind="CronJob",owner_is_controller="true"` on `kube_job_owner`, `label_app_kubernetes_io_instance!=""` on each of the eight label families of the label source, `annotation_argocd_argoproj_io_tracking_id!=""` on each of the six controller-annotation families of the annotation source, and the service-graph sentinel and `edge_relation!="link"` matchers
- **AND** `kube_service_annotations` and `kube_persistentvolumeclaim_annotations` carry no fixed selector

#### Scenario: Zone, environment and cluster reach

- **WHEN** `az`, `env` or `cluster` is non-empty
- **THEN** it renders on every kube-state-metrics and kubelet series and never on a service-graph series
- **AND** `az` and `env` **never** render on a NetApp Harvest series — the `harvest` store is the zone boundary for the `az` it is routed by (see "Backend routing composes with request-scoped selectors"), and a Harvest series is not required to carry either label
- **AND** `cluster` **never** renders on a Harvest series, because Harvest's `cluster` label names the ONTAP cluster, not a Kubernetes cluster

#### Scenario: Namespace reach

- **WHEN** `namespace` is non-empty
- **THEN** it renders on every kube-state-metrics and kubelet series that carries a `namespace` label — the pod-, claim-, Service-, EndpointSlice-, and **controller**-scoped series, the Application families of the selected source and `kube_job_owner` being namespaced like every other workload family
- **AND** it never renders on a node series, a Harvest series, or a service-graph series

#### Scenario: Series that take no request matcher

- **WHEN** any request runs
- **THEN** the three `traces_service_graph_*` series, the `up{}` probe and every NetApp Harvest series carry **no** request-scoped matcher, and the `qos_*` families carry no `lun` matcher either, because the reader is what leaves LUN rows out of the sums

#### Scenario: Unmatched families are narrowed by reference

- **WHEN** a series family carries no request-scoped matcher for a dimension
- **THEN** it is narrowed by **reference** instead — a node is emitted only when a loaded pod is scheduled on it, an aggregate only when a loaded claim's `volumename` joins to it — as specified by the `graph-api` retention requirements
- **AND** zero rows under a non-empty dimension is a valid, empty topology — not a failure and not a retention miss

#### Scenario: Fixed selector composed with request matchers

- **WHEN** a build runs with `az={zone-a}` and `cluster={cluster-alpha}`
- **THEN** the node-address query is issued as `last_over_time(kube_node_status_addresses{type=~"ExternalIP|InternalIP",az="zone-a",cluster="cluster-alpha"}[<window>])` and the node-condition query keeps `condition="Ready"` ahead of the request matchers

#### Scenario: Label families receive all four dimensions

- **WHEN** a build runs under the label source with `az={zone-a}`, `env={prod}`, `cluster={cluster-alpha}` and `namespace={shop}`
- **THEN** each of the eight label queries and the `kube_job_owner` query is issued with exactly `az="zone-a",env="prod",cluster="cluster-alpha",namespace="shop"` added, in that fixed order, following that query's own fixed selector

#### Scenario: Controller-annotation families receive all four dimensions

- **WHEN** a build runs under the annotation source with `az={zone-a}`, `env={prod}`, `cluster={cluster-alpha}` and `namespace={shop}`
- **THEN** each of the six controller-annotation queries and the `kube_job_owner` query is issued with exactly `az="zone-a",env="prod",cluster="cluster-alpha",namespace="shop"` added, in that fixed order, following that query's own fixed selector

#### Scenario: Label fixed selectors precede the request matchers

- **WHEN** a build runs under the label source with `namespace={shop}`
- **THEN** the Deployment label query is issued as `last_over_time(kube_deployment_labels{label_app_kubernetes_io_instance!="",namespace="shop"}[<window>])`

#### Scenario: Controller-annotation fixed selectors precede the request matchers

- **WHEN** a build runs under the annotation source with `namespace={shop}`
- **THEN** the Deployment annotation query is issued as `last_over_time(kube_deployment_annotations{annotation_argocd_argoproj_io_tracking_id!="",namespace="shop"}[<window>])` and the Job-owner query as `last_over_time(kube_job_owner{owner_kind="CronJob",owner_is_controller="true",namespace="shop"}[<window>])` — the fixed selector first, the request matcher composed after it and never replacing it

#### Scenario: Harvest receives no request-scoped matcher

- **WHEN** a build runs with `cluster={cluster-alpha}` and `namespace={shop}` and no `az` / `env` value
- **THEN** every Harvest query is issued exactly as in an unfiltered build, with no `cluster` or `namespace` matcher

#### Scenario: Harvest receives the zone and environment only

- **WHEN** a build runs with `az={zone-a}`, `env={prod}`, `cluster={cluster-alpha}`, `namespace={shop}`
- **THEN** no Harvest query (`volume_labels`, the `qos_*` families, `qos_policy_fixed_max_throughput_*`, `aggr_*`, the `node_*` families) carries any of the four as a matcher — the `aggr_new_status` query is `last_over_time(aggr_new_status[<window>])`, exactly as in an unfiltered build — and of the four only `az` acts on Harvest directly, by selecting which `harvest` backends are asked; `env`, `cluster` and `namespace` reach it solely through the claims they load

#### Scenario: Service-graph series are never narrowed

- **WHEN** a build runs with any non-empty combination of the four dimensions
- **THEN** the three `traces_service_graph_*` queries are issued exactly as for an unfiltered build (sentinel and link matchers only), and the readiness / retention probe query is `count(up)`, with no request matcher

### Requirement: Application-rooted recovery reads of the owner and Application families

Under a `/v1/storage-graph` request carrying an `application=` root, the topology reader SHALL issue — beside its by-reference reads — a recovery of the Application's pods and claims over the same families, each restricted by a stage-specific key. `/v1/graph`, and a `/v1/storage-graph` request without an `application=` root, SHALL issue none of these reads.

#### Scenario: Recovery stages are defined by the storage graph

- **WHEN** the recovery runs
- **THEN** its stages, their gating, error classes and bound are those of the `storage-graph-api` capability's "Application roots are tracked through their controllers and claims"
- **AND** on that endpoint every recovery query error fails the build, per its "Storage build fails closed on upstream query errors"

#### Scenario: Recovery restriction per family

- **WHEN** the recovery reads the owner families and the Application families of the selected source
- **THEN** under the label source the six controller-label families and `kube_persistentvolumeclaim_labels` are restricted on `label_app_kubernetes_io_instance` to the root Applications, beside their fixed `label_app_kubernetes_io_instance!=""` matcher
- **AND** under the annotation source the six controller-annotation families are restricted on `annotation_argocd_argoproj_io_tracking_id` to the values whose segment before the first `:` is a root Application, beside their fixed `annotation_argocd_argoproj_io_tracking_id!=""` matcher
- **AND** `kube_replicaset_owner` is restricted to `owner_kind="Deployment"` and `owner_name` in the recovered Deployment names
- **AND** `kube_job_owner` is restricted on `owner_name` to the recovered CronJob names, beside its fixed `owner_kind="CronJob",owner_is_controller="true"` matcher
- **AND** `kube_pod_owner` is restricted to `owner_is_controller="true"`, one query per `owner_kind`, with `owner_name` in that kind's recovered names
- **AND** under the annotation source `kube_persistentvolumeclaim_annotations` is restricted on `annotation_argocd_argoproj_io_tracking_id` to the same values as the six controller-annotation families
- **AND** the claim query of either source yields the claims carrying a root Application of their own, and no family of the other source is read

#### Scenario: Recovery query shape and tally

- **WHEN** a recovery query is issued
- **THEN** it carries the family's request-scoped matchers (**[AECN]**) exactly as its by-reference read does and is issued at the family's bare name
- **AND** its returned series are counted under the family's name in the build's per-family tally, added to what the by-reference read of the same family contributes

#### Scenario: Recovery yields names only

- **WHEN** the recovery returns series
- **THEN** it does not write into the vectors the by-reference reads parse; it yields pod and claim names only
- **AND** every attribute of a recovered pod — `owner`, `application`, `status` — is resolved from the by-reference reads exactly as for a claim-binding pod

#### Scenario: Recovery queries compose the fixed selector, the request matchers and the recovery key

- **WHEN** a `/v1/storage-graph` build for `?az=zone-a&env=prod&cluster=c1&application=checkout` runs under the label source
- **THEN** every recovery query on `kube_deployment_labels` carries `label_app_kubernetes_io_instance!=""`, `<az-key>="zone-a",<env-key>="prod",cluster="c1"` and the instance-label restriction; the `kube_job_owner` recovery query carries `owner_kind="CronJob",owner_is_controller="true"`, the same request matchers and an `owner_name` restriction; and the `kube_pod_owner` recovery queries carry `owner_is_controller="true"`, one `owner_kind` equality each, the request matchers and an `owner_name` restriction
- **AND** under the annotation source the `kube_deployment_annotations` recovery queries carry `annotation_argocd_argoproj_io_tracking_id!=""`, the same request matchers and the tracking-id restriction

#### Scenario: A recovered pod's attributes come from the by-reference reads

- **WHEN** the recovery returns pod `web-7d9f-abc` and the by-reference `kube_pod_owner` read for that name returns its ReplicaSet owner
- **THEN** the pod's `data.owner` and `data.application` are resolved from the by-reference `kube_pod_owner`, `kube_replicaset_owner` and selected source's Deployment (`kube_deployment_labels` or `kube_deployment_annotations`) reads, byte-identical to the attributes the same pod carries when loaded through a claim binding

#### Scenario: Recovery series are tallied under the family name

- **WHEN** under the label source a `/v1/storage-graph` build's recovery returns two `kube_deployment_labels` series and its by-reference controller read returns three
- **THEN** the per-family tally carries `kube_deployment_labels` with `5`

#### Scenario: Claims carrying the Application are recovered by instance label

- **WHEN** a `/v1/storage-graph` build for `?az=zone-a&env=prod&application=billing` runs under the label source and claim `shop/ledger-data` carries the instance label `billing`
- **THEN** a `kube_persistentvolumeclaim_labels` query restricted to `label_app_kubernetes_io_instance` value `billing` is issued beside its fixed selector and the request-scoped matchers, it returns the `shop/ledger-data` series, and the claim's `data.application` is still resolved by the ordinary claim rules

#### Scenario: Claims carrying the Application are recovered by tracking-id

- **WHEN** a `/v1/storage-graph` build for `?az=zone-a&env=prod&application=billing` runs under the annotation source and claim `shop/ledger-data` carries tracking-id `billing:/PersistentVolumeClaim:shop/ledger-data`
- **THEN** a `kube_persistentvolumeclaim_annotations` query restricted to the tracking-id values whose segment before the first `:` is `billing` is issued beside the request-scoped matchers, it returns the `shop/ledger-data` series, and the claim's `data.application` is still resolved by the ordinary claim rules

### Requirement: The selected source alone decides a controller's Application

The Application of one controller SHALL come from the selected source alone: its `label_app_kubernetes_io_instance` label, used verbatim, or the one its tracking-id gives. A controller without a non-empty value there SHALL have no Application of its own, and the other source SHALL NOT be queried. Among several label values the lexically-smallest SHALL win. The choice SHALL NOT affect the pod's `owner`.

#### Scenario: Label and annotation disagree

- **WHEN** Deployment `shop/web` carries label value `web-prod` and tracking-id `alpha:apps/Deployment:shop/web`
- **THEN** its pods have `application="web-prod"` under the label source and `application="alpha"` under the annotation source

#### Scenario: Controller without the label

- **WHEN** under the label source Deployment `shop/web` has no series carrying the label and tracking-id `storefront:apps/Deployment:shop/web`
- **THEN** its pods have no `application`, and the same holds for a StatefulSet, DaemonSet, bare ReplicaSet, Job or CronJob with only a tracking-id

#### Scenario: Label only

- **WHEN** under the annotation source StatefulSet `db/mongo` carries label value `mongo` and no tracking-id
- **THEN** its pods have no `application`, while under the label source they have `application="mongo"`

#### Scenario: DaemonSet resolves from its label

- **WHEN** under the label source a pod is owned by a DaemonSet
- **THEN** its Application comes from `kube_daemonset_labels` alone, and without the instance label there it has none

#### Scenario: DaemonSet resolves from its annotation

- **WHEN** under the annotation source a pod is owned by a DaemonSet
- **THEN** its Application comes from `kube_daemonset_annotations` alone, and without a tracking-id there it has none

#### Scenario: Label changed inside the window

- **WHEN** under the label source the window holds label values `zeta` and `beta` for one Deployment
- **THEN** its pods have `application="beta"` on every rebuild

#### Scenario: CronJob label reached through the Job

- **WHEN** under the label source a pod's Job carries no instance label and is controlled by CronJob `batch/nightly`, which carries label value `reports`
- **THEN** the pod has `application="reports"` and its `owner` stays the Job

#### Scenario: Job annotation is ignored under the label source

- **WHEN** under the label source a pod's Job carries tracking-id `migrations:batch/Job:shop/migrate-1` and no instance label, and its CronJob carries label value `reports`
- **THEN** the pod has `application="reports"`

#### Scenario: Job annotation decides before the CronJob's label

- **WHEN** a pod's Job carries tracking-id `migrations:batch/Job:shop/migrate-1` and its CronJob carries label value `reports`
- **THEN** under the annotation source the pod has `application="migrations"`, and the CronJob's label is not read

### Requirement: The Application source is a setting

The server SHALL accept `--application-source` / `KSG_APPLICATION_SOURCE` with the values `label` (the default: the `app.kubernetes.io/instance` label only) and `annotation` (the `argocd.argoproj.io/tracking-id` annotation only); any other value SHALL be a startup error. The setting SHALL hold for every endpoint. Go consumers SHALL be able to set the same choice on the engine and on each Application lookup, with `label` as the zero value, and an unknown value SHALL be an error before any query.

#### Scenario: Label source issues no annotation query

- **WHEN** the source is `label` or is not set
- **THEN** no endpoint and no lookup issues a `kube_*_annotations` query, and no `application` in any body comes from a tracking-id

#### Scenario: Annotation source is the earlier behaviour

- **WHEN** the source is `annotation`
- **THEN** no endpoint and no lookup issues a `kube_*_labels` query for an Application, and every graph body and query set is the one produced before the label source existed

#### Scenario: Unknown value

- **WHEN** the server starts with `--application-source=both`
- **THEN** it exits with an error naming the flag and the two accepted values

#### Scenario: Unknown value from a Go caller

- **WHEN** a Go caller builds a graph or runs a lookup with an unknown source
- **THEN** the call returns an error and the querier receives no query, the service-graph queries of an unfiltered build included

## REMOVED Requirements

### Requirement: Controller-label families queried with a fixed instance-label matcher

**Reason**: Replaced by "Label families queried with a fixed instance-label matcher": the label source reads eight families, Services and claims included, and nothing resolves from an annotation when they are empty.

**Migration**: Name all eight resources in `--metric-labels-allowlist`, or set the `annotation` source.

### Requirement: A failed label read falls back to the annotation on the graph

**Reason**: The label source reads labels only, so no annotation can answer for a failed label query. A failed label query has the error class of its annotation counterpart: "Query errors degrade only the high-cardinality topology legs".

**Migration**: A `/v1/graph` build now fails when a Deployment, StatefulSet, DaemonSet, CronJob, Service or PersistentVolumeClaim label query fails; retry the request as for any other failed topology query. No setting restores the fallback.
