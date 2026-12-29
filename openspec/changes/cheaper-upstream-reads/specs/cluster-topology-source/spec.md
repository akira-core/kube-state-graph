## ADDED Requirements

### Requirement: The largest topology families return only the labels their readers use

A `/v1/graph` build SHALL read its largest kube-state-metrics families as an aggregation over `cluster`, the configured zone and environment label keys, and exactly the labels it reads from that family. The operator SHALL be `group` over `last_over_time`, and `max` over `tlast_over_time` for `kube_pod_container_info`, whose value is read.

#### Scenario: Families read as an aggregation

- **WHEN** a `/v1/graph` build runs
- **THEN** the aggregated families are `kube_pod_info`, `kube_pod_owner`, `kube_replicaset_owner`, `kube_job_owner`, `kube_endpointslice_endpoints`, `kube_pod_container_info`, and the ReplicaSet and Job families of the selected Application source
- **AND** every other topology family is read without one

#### Scenario: Pod info query

- **WHEN** an unfiltered `/v1/graph` build runs with the default label keys
- **THEN** the pod query is `group by (cluster,az,env,namespace,pod,uid,node,pod_ip) (last_over_time(kube_pod_info[<window>]))`

#### Scenario: Container query keeps the time an image was last seen

- **WHEN** a `/v1/graph` build reads `kube_pod_container_info`
- **THEN** the query is `max by (cluster,az,env,namespace,pod,container,image) (tlast_over_time(kube_pod_container_info[<window>]))`

#### Scenario: Reads restricted to named objects

- **WHEN** a `/v1/storage-graph` or `/v1/k8s-graph` build reads one of these families restricted to names it already holds
- **THEN** the query carries no aggregation

### Requirement: Reading fewer labels does not change the graph

A build that reads a family as an aggregation SHALL produce the graph it would produce from the whole series. The aggregation SHALL NOT change the selector inside it.

#### Scenario: Request matchers stay on the series

- **WHEN** a build runs with `az={zone-a}` and `namespace={shop}`
- **THEN** the pod query is `group by (cluster,az,env,namespace,pod,uid,node,pod_ip) (last_over_time(kube_pod_info{az="zone-a",namespace="shop"}[<window>]))`

#### Scenario: Configured label keys are kept

- **WHEN** the zone label key is configured as `topology_zone`
- **THEN** each of these queries lists `topology_zone` in place of `az`, and a pod's cluster identity is the one its series spells out

#### Scenario: Configured key names a label the build reads

- **WHEN** a configured label key equals a label already listed for a family
- **THEN** the query lists that label once and the graph is the one built from the whole series

#### Scenario: Series without a label

- **WHEN** some series of these families carry no `cluster`, zone or environment label, or none of a label the build reads
- **THEN** the graph is the one built from the whole series, because an aggregation leaves an empty label out and the reader treats an absent label as empty

## MODIFIED Requirements

### Requirement: Time-window evaluation

Each topology query SHALL be evaluated at the caller-supplied `end` timestamp using `last_over_time(<series>[<window>]) @ <end>` (`tlast_over_time` for `kube_pod_container_info` and `ALERTS`), alone or under the aggregation of "The largest topology families return only the labels their readers use", so the result reflects the most recent value of each series within the requested window. The reader SHALL NOT fall back to instant evaluation at `now`.

#### Scenario: last_over_time used for kube_pod_info

- **WHEN** the reader runs a query for `kube_pod_info`
- **THEN** the issued PromQL string contains `last_over_time(kube_pod_info[<window>])`, evaluated at `<end>`, where `<window>` equals `end - start` and `<end>` equals the caller-supplied `end`

#### Scenario: Windowed result mid-restart

- **WHEN** a pod was running at `start` and replaced before `end`
- **THEN** the reader emits both pod-info entries for the window (the prior and the current UID); see the "Pod restart handling within window" requirement

### Requirement: Canonical entity fields

Every emitted topology entity SHALL carry the canonical fields consumed by the graph API: `id`, `name`, `type`, `labels`, and `ipaddress` (for pods and K8s nodes). The reader SHALL derive them per entity kind as this requirement's scenarios state.

#### Scenario: Pod field sources

- **WHEN** the reader emits a pod entity
- **THEN** `name` = the `pod` label of `kube_pod_info` and `type` = `"pod"`
- **AND** `labels` includes `cluster`, `namespace`, `node` (the cluster-scoped node ID), and any K8s pod labels available from `kube_pod_labels` for that pod, under their original keys
- **AND** `ipaddress` = `[pod_ip]` from `kube_pod_info.pod_ip` when surfaced, otherwise empty / omitted; the `host_ip` series label is intentionally not surfaced on the pod entity, because the node's IP is exposed only via the K8s node entity
- **AND** when `kube_pod_owner` is available, the pod carries a typed nullable `owner` attribute (`{kind, name}`, serialised as `data.owner`, NOT a label) for its controller owner with the ReplicaSet skipped to the owning Deployment (see "Pod controller-owner attribute with ReplicaSet skip"), and `owner` is omitted entirely when the pod has no controller owner

#### Scenario: Same-UID pod samples are merged

- **WHEN** kube-state-metrics emits multiple `kube_pod_info` series for the same pod-UID with evolving label sets (e.g. earlier scrapes that lack `node` or `pod_ip`)
- **THEN** the reader merges labels across the same-UID samples and picks the newest non-empty `pod_ip` of the canonical UID, the lexically smallest where several carry the same timestamp, so the emitted entity reflects the most informative observation

#### Scenario: K8s node field sources

- **WHEN** the reader emits a K8s node entity
- **THEN** `name` = the `node` label of `kube_node_info` and `type` = `"node"`
- **AND** `labels` includes `cluster` and any node labels from `kube_node_labels` for that node, the `label_*=` series translating to entries under their original key with the `label_` prefix removed
- **AND** `ipaddress` = `[external_ip]` from `kube_node_status_addresses{type="ExternalIP"}` when surfaced, falling back to `[internal_ip]` from `kube_node_status_addresses{type="InternalIP"}` when the node has no ExternalIP row, and is omitted only when neither address type is surfaced
- **AND** IPs are NOT carried inside `labels`

#### Scenario: K8s node address pick is deterministic

- **WHEN** a node has several `kube_node_status_addresses` rows
- **THEN** an ExternalIP row always wins over an InternalIP row regardless of upstream vector order
- **AND** within each address type, duplicate `(cluster, node)` samples resolve to the lexically-smallest address, so the emitted IP is a pure function of the data
- **AND** address types other than `ExternalIP` / `InternalIP` are ignored

#### Scenario: PVC field sources

- **WHEN** the reader emits a PVC entity
- **THEN** `name` = the `claim_name` label of `kube_pod_spec_volumes_persistentvolumeclaims_info` and `type` = `"pvc"`
- **AND** `labels` includes `cluster`, `namespace`, and `volume`
- **AND** `ipaddress` is not emitted

#### Scenario: Pod entity canonical fields

- **WHEN** `kube_pod_info{cluster="cluster-alpha", namespace="shop", pod="checkout-1", uid="abc", node="worker-0"}` is present
- **THEN** the emitted pod entity has `id="cluster-alpha/abc"`, `name="checkout-1"`, `type="pod"`, `labels.cluster="cluster-alpha"`, `labels.namespace="shop"`, and `labels.node="cluster-alpha/worker-0"`

#### Scenario: Pod IP surfaced on the ipaddress attribute

- **WHEN** `kube_pod_info{cluster="cluster-alpha", namespace="shop", pod="checkout-1", uid="abc", node="worker-0", pod_ip="10.244.0.42", host_ip="10.0.0.7"}` is present
- **THEN** the emitted pod entity has `ipaddress=["10.244.0.42"]`; neither `labels.pod_ip` nor `labels.host_ip` is present, and `host_ip` is dropped because the node's IP lives on the K8s node entity

#### Scenario: Pod ipaddress merged across same-UID samples

- **WHEN** kube-state-metrics emits two `kube_pod_info` series with the same `uid` — one without `pod_ip`/`node` (early scrape during scheduling) and a later one with both populated
- **THEN** the emitted pod entity carries the populated `node` label and `ipaddress=[<pod_ip>]` regardless of the order returned by the upstream

#### Scenario: Pod whose address changed inside the window

- **WHEN** the window holds two `kube_pod_info` series of one pod UID, with `pod_ip="10.244.0.9"` and `pod_ip="10.244.0.10"`, both stamped with the evaluation time
- **THEN** the emitted pod entity has `ipaddress=["10.244.0.10"]`, whatever order the upstream returned them in

#### Scenario: K8s node ExternalIP surfaced on the ipaddress attribute

- **WHEN** `kube_node_status_addresses{cluster="cluster-alpha", node="worker-0", type="ExternalIP", address="203.0.113.10"}` is present
- **THEN** the emitted K8s node entity has `ipaddress=["203.0.113.10"]` and `labels.external_ip` is not present

#### Scenario: K8s node falls back to InternalIP when no ExternalIP exists

- **WHEN** the only `kube_node_status_addresses` rows for `(cluster="cluster-alpha", node="worker-0")` carry `type="InternalIP"` (e.g. `address="10.0.0.7"`)
- **THEN** the emitted K8s node entity has `ipaddress=["10.0.0.7"]` and neither `labels.internal_ip` nor `labels.external_ip` is present

#### Scenario: ExternalIP wins over InternalIP regardless of vector order

- **WHEN** `(cluster="cluster-alpha", node="worker-0")` has both `kube_node_status_addresses{type="InternalIP", address="10.0.0.7"}` and `kube_node_status_addresses{type="ExternalIP", address="203.0.113.10"}` rows, in any upstream order
- **THEN** the emitted K8s node entity has `ipaddress=["203.0.113.10"]`

#### Scenario: K8s node with no address rows omits ipaddress

- **WHEN** `(cluster="cluster-alpha", node="worker-0")` has no `kube_node_status_addresses` row of type `ExternalIP` or `InternalIP`
- **THEN** the emitted K8s node entity carries no `ipaddress`

#### Scenario: K8s node labels flattened

- **WHEN** the upstream provides `kube_node_labels{cluster="cluster-alpha", node="worker-0", label_topology_kubernetes_io_zone="us-east-1a", label_kubernetes_io_arch="amd64"}`
- **THEN** the emitted node entity's `labels` map contains `topology.kubernetes.io/zone="us-east-1a"` and `kubernetes.io/arch="amd64"` under their original keys

### Requirement: Pod container list attribute

The topology reader SHALL resolve each pod's **container list** from `kube_pod_container_info`, queried as the maximum of `tlast_over_time(kube_pod_container_info[w])` per cluster identity, namespace, pod, container and image so each row's value is the timestamp at which that image was last seen, and surface it as a typed, nullable `containers` attribute — an ordered list of `{name, image}` objects — serialised as `data.containers` (`omitempty`) and **never inside `labels`**.

#### Scenario: Container element fields

- **WHEN** a `kube_pod_container_info` series matches a pod by `(cluster, namespace, pod)`
- **THEN** the reader emits one list element with `name` taken from the `container` label and `image` taken from the `image` label
- **AND** the list is ordered deterministically by `(name, image)`, so the emitted entity is byte-identical across rebuilds

#### Scenario: Empty image never masks a populated sibling

- **WHEN** a series' `image` label is empty
- **THEN** the reader skips it, since it carries no information and must not mask a populated sibling

#### Scenario: Latest image wins on a mid-window change

- **WHEN** a single container reports more than one non-empty `image` in the window — a mid-window image change, where each image is a DISTINCT series
- **THEN** the reader picks the image with the **greatest last-sample timestamp** (the current image), breaking exact-timestamp ties by the lexically-smallest `image`

#### Scenario: Latest-image pick is reliable only near the wall clock

- **WHEN** the query window lies far in the past
- **THEN** VictoriaMetrics returns only one image-variant series per container regardless of rollup, and the reader surfaces whatever single variant VM returns — never worse than a fixed deterministic pick
- **AND** for windows near the real wall clock (the dominant case) the latest-image pick is reliable

#### Scenario: No container info emits no list

- **WHEN** `kube_pod_container_info` is absent or no series matches a given pod
- **THEN** the reader emits a nil `containers` so `data.containers` is omitted entirely, and emits no empty array and no container key in `labels`
- **AND** no new node or edge type is introduced — the container list is a typed attribute on the existing `type="pod"` node (the same precedent as the `ipaddress` and `owner` attributes), keeping `labels` a strict `map[string]string` of typological metadata

#### Scenario: Pod with multiple containers

- **WHEN** `kube_pod_container_info{cluster="cluster-alpha", namespace="shop", pod="checkout-1", container="app", image="reg/app:1.2"}` and `kube_pod_container_info{cluster="cluster-alpha", namespace="shop", pod="checkout-1", container="sidecar", image="reg/proxy:0.9"}` are present
- **THEN** the emitted pod entity has `containers=[{name:"app", image:"reg/app:1.2"}, {name:"sidecar", image:"reg/proxy:0.9"}]` (ordered by `(name, image)`) and no container key in `labels`

#### Scenario: Container list ordering is deterministic

- **WHEN** the container series for a pod arrive in any upstream order
- **THEN** the emitted `containers` list is ordered by `(name, image)` and is byte-identical to the list produced by the same series in any other order

#### Scenario: Container changed image in the window — latest wins

- **WHEN** a single container has two `kube_pod_container_info` series for the same `(cluster, namespace, pod, container)` with different `image` values, the older `reg/app:1.0` last seen earlier and the newer `reg/app:2.0` last seen later (its `tlast_over_time` value is greater)
- **THEN** the emitted container carries `reg/app:2.0` (the image seen latest), regardless of upstream order and even though it is lexically larger; on an exact last-seen tie the lexically-smallest image wins deterministically

#### Scenario: Empty image is skipped

- **WHEN** a container has both an empty-`image` series and a populated one (e.g. `image=""` and `image="reg/app:1.4"`), and another container has only an empty-`image` series
- **THEN** the first container carries `image="reg/app:1.4"` (the empty image does not win the slot) and the empty-only container is omitted from `containers` entirely

#### Scenario: Pod with no container info

- **WHEN** no `kube_pod_container_info` series matches a given pod (e.g. a synthesised service-graph pod, or the metric absent for that pod)
- **THEN** the emitted pod entity has a nil `containers` (`data.containers` omitted entirely) and carries no container key in `labels`

#### Scenario: Container metric absent entirely

- **WHEN** the upstream contains `kube_pod_info` but no `kube_pod_container_info` series for the window
- **THEN** the reader produces a valid topology with no `containers` on any pod and does not fail the build

### Requirement: Per-family series tally

A family a build does not issue — including a by-reference family whose scope came out empty — SHALL be absent from that build's per-family series tally, never reported as zero. A by-reference family's count SHALL be the count of series its restriction matched. A family read as an aggregation SHALL be counted by the rows it returned, which is at most the number of series the upstream selected.

#### Scenario: Zero means read and matched nothing

- **WHEN** a build issues a family and the query matches no series
- **THEN** that family's tally entry is zero, meaning "read, matched nothing"
- **AND** a family the build did not issue carries no tally key at all

#### Scenario: Aggregated family counted by its rows

- **WHEN** a `/v1/graph` build reads two `kube_pod_info` series of one pod that differ only in `created_by_name`
- **THEN** the tally carries 1 for `kube_pod_info`

#### Scenario: Storage build tallies a by-reference family by what it matched

- **WHEN** a `/v1/storage-graph` build under the label source loads pods owned by two StatefulSets and no other controller kind
- **THEN** the build's per-family tally carries `kube_statefulset_labels` with the count of series its `statefulset` restriction matched and carries no key at all for `kube_replicaset_owner`, `kube_job_owner`, `kube_deployment_labels`, `kube_daemonset_labels`, `kube_replicaset_labels`, `kube_job_labels`, `kube_cronjob_labels` or any annotation family
- **AND** under the annotation source the same holds with the annotation and label families exchanged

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
- **THEN** the Deployment annotation query is issued as `last_over_time(kube_deployment_annotations{annotation_argocd_argoproj_io_tracking_id!="",namespace="shop"}[<window>])` and the Job-owner query aggregates `last_over_time(kube_job_owner{owner_kind="CronJob",owner_is_controller="true",namespace="shop"}[<window>])` — the fixed selector first, the request matcher composed after it and never replacing it

#### Scenario: Harvest receives no request-scoped matcher

- **WHEN** a build runs with `cluster={cluster-alpha}` and `namespace={shop}` and no `az` / `env` value
- **THEN** every Harvest query is issued exactly as in an unfiltered build, with no `cluster` or `namespace` matcher

#### Scenario: Harvest receives the zone and environment only

- **WHEN** a build runs with `az={zone-a}`, `env={prod}`, `cluster={cluster-alpha}`, `namespace={shop}`
- **THEN** no Harvest query (`volume_labels`, the `qos_*` families, `qos_policy_fixed_max_throughput_*`, `aggr_*`, the `node_*` families) carries any of the four as a matcher — the `aggr_new_status` query is `last_over_time(aggr_new_status[<window>])`, exactly as in an unfiltered build — and of the four only `az` acts on Harvest directly, by selecting which `harvest` backends are asked; `env`, `cluster` and `namespace` reach it solely through the claims they load

#### Scenario: Service-graph series are never narrowed

- **WHEN** a build runs with any non-empty combination of the four dimensions
- **THEN** the three `traces_service_graph_*` queries are issued exactly as for an unfiltered build (sentinel and link matchers only), and the readiness / retention probe query is `count(up)`, with no request matcher
