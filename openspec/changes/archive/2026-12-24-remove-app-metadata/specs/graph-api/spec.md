# Spec Delta

## MODIFIED Requirements

### Requirement: Pod `application` and `containers` attributes

Every `data` object for a `type="pod"`, `type="service"`, or `type="pvc"` node SHALL be able to expose an `application` attribute, and every `type="pod"` node SHALL additionally be able to expose a `containers` attribute, all with `omitempty` semantics and all **outside `labels`** (which stays a strict `map[string]string`). The attributes SHALL NOT be encoded as numbers or booleans.

#### Scenario: Application is the resolved ArgoCD Application name

- **WHEN** a node carries `application`
- **THEN** it is a `string`, the node's ArgoCD Application name as resolved by the `cluster-topology-source` capability from the `annotation_argocd_argoproj_io_tracking_id` label that kube-state-metrics derives from the `argocd.argoproj.io/tracking-id` annotation
- **AND** wherever the annotation is the source, all three node types derive the value from the same `<app>:<group>/<kind>:<ns>/<name>` parse

#### Scenario: Pod application source order

- **WHEN** a `type="pod"` node's Application is resolved
- **THEN** it comes only from the annotation series of the pod's **controller** (`kube_deployment_annotations`, `kube_statefulset_annotations`, `kube_daemonset_annotations`, `kube_replicaset_annotations`, `kube_job_annotations`, `kube_cronjob_annotations` — see "Pod ArgoCD Application attribute")
- **AND** no other series is a source of a pod's Application, on any endpoint

#### Scenario: Service and PVC application source

- **WHEN** a `type="service"` / `type="pvc"` node's Application is resolved
- **THEN** it comes from `kube_service_annotations` / `kube_persistentvolumeclaim_annotations` (see "Service and PVC ArgoCD Application resolution")

#### Scenario: Application emitted only when resolved

- **WHEN** a node has no resolved Application
- **THEN** `application` is omitted entirely (never an empty string)

#### Scenario: Application attribute complements the group node

- **WHEN** a pod carries `data.application`
- **THEN** the attribute is **complementary** to the synthesised `type="application"` group node, which is derived from this same value (see "Cytoscape compound node grouping")
- **AND** an existing consumer reading `data.application` on a pod is unaffected in shape, though a pod whose Application previously came from a non-standard pod-level `argocd_tracking_id` label now resolves it from the controller instead

#### Scenario: Containers shape

- **WHEN** a `type="pod"` node has at least one resolved container
- **THEN** `containers` is an array of objects `[{ name: string, image: string }]`, one per container, as resolved by the `cluster-topology-source` capability and ordered deterministically by `(name, image)`
- **AND** a pod with no resolved container omits the field entirely (never an empty array)

#### Scenario: Attributes restricted to their node types

- **WHEN** the body carries other node types
- **THEN** `application` appears only on `type="pod"`, `type="service"`, and `type="pvc"` nodes, and `containers` only on `type="pod"` nodes
- **AND** `type="node"`, `type="external"`, `type="netapp-aggr"`, `type="netapp-node"`, and the synthesised `type="cluster"` / `type="storage-cluster"` / `type="namespace"` / `type="application"` / `type="controller"` group nodes emit neither `application` nor `containers`

#### Scenario: Unresolved node keeps its pre-change shape

- **WHEN** a node has neither a resolved Application nor container info
- **THEN** because both attributes are `omitempty`, its `data` object is byte-identical to the pre-change shape

#### Scenario: Pod node carries application when resolved

- **WHEN** the response contains a pod node whose resolved controller is a Deployment carrying `annotation_argocd_argoproj_io_tracking_id` resolving to Application `checkout`
- **THEN** the corresponding `type="pod"` node carries `data.application: "checkout"` and `data.labels` contains no `annotation_argocd_argoproj_io_tracking_id` / `argocd_tracking_id` / `application` key

#### Scenario: Pod node omits application when its controller has no annotation

- **WHEN** the response contains a pod node whose resolved controller carries no `argocd.argoproj.io/tracking-id` annotation — including a pod whose own `kube_pod_owner` series carried a non-standard `argocd_tracking_id` label
- **THEN** the corresponding `type="pod"` node's `data` object includes no `application` field, and the pod nests under its `controller` group with no `application` group between it and its namespace

#### Scenario: Service node carries application when resolved

- **WHEN** the response contains a service node whose `kube_service_annotations` series carried `annotation_argocd_argoproj_io_tracking_id` resolving to Application `checkout`
- **THEN** the corresponding `type="service"` node carries `data.application: "checkout"` and `data.labels` contains no `annotation_argocd_argoproj_io_tracking_id` / `application` key

#### Scenario: PVC node carries application when resolved

- **WHEN** the response contains a PVC node whose `kube_persistentvolumeclaim_annotations` series carried `annotation_argocd_argoproj_io_tracking_id` resolving to Application `mongo`
- **THEN** the corresponding `type="pvc"` node carries `data.application: "mongo"` and `data.labels` contains no `annotation_argocd_argoproj_io_tracking_id` / `application` key

#### Scenario: PVC node carries inherited application from a mounting pod

- **WHEN** the response contains a PVC node that has no own `annotation_argocd_argoproj_io_tracking_id` annotation but is mounted (via a `pod-mounts-pvc` edge) by a pod whose controller resolves ArgoCD Application `checkout` (see cluster-topology-source "PVC ArgoCD Application inheritance from mounting pod")
- **THEN** the corresponding `type="pvc"` node carries `data.application: "checkout"` — indistinguishable from an annotation-sourced value — `data.labels` contains no `application` / tracking-id key, and the PVC nests under the `<cluster>/namespace/<ns>/application/checkout` compound group

#### Scenario: Pod node carries containers when resolved

- **WHEN** the response contains a pod node whose `kube_pod_container_info` series listed containers `app` (`reg/app:1.2`) and `sidecar` (`reg/proxy:0.9`)
- **THEN** the corresponding `type="pod"` node carries `data.containers: [{"name":"app","image":"reg/app:1.2"},{"name":"sidecar","image":"reg/proxy:0.9"}]` ordered by `(name, image)` and `data.labels` contains no container key

#### Scenario: Pod node omits application and containers when unresolved

- **WHEN** the response contains a pod node with no resolved ArgoCD Application and no container info
- **THEN** the corresponding `type="pod"` node's `data` object includes neither an `application` field nor a `containers` field

#### Scenario: Service and PVC omit application when unresolved

- **WHEN** the response contains a service node and a PVC node with no resolved ArgoCD Application
- **THEN** neither node's `data` object includes an `application` field, and neither includes a `containers` field

#### Scenario: Node, external, and storageclass never carry application or containers

- **WHEN** the response contains nodes of `type="node"`, `type="external"`, `type="netapp-aggr"`, or `type="netapp-node"` (the `storageclass` type this scenario formerly named is removed)
- **THEN** those node `data` objects include neither an `application` field nor a `containers` field

#### Scenario: Deterministic body with new attributes

- **WHEN** the same pod (same Application and container set) is produced by two consecutive builds for the same time bucket
- **THEN** the pod node's `data.application` and `data.containers` are byte-identical between the two builds, with `data.containers` ordered by `(name, image)`

#### Scenario: Pod node carries the metric's application

- **WHEN** a pod's Deployment's tracking-id resolves to `checkout`
- **THEN** the corresponding `type="pod"` node carries `data.application: "checkout"` and nests under the `<cluster>/namespace/<ns>/application/checkout` group
- **AND** that group and its `namespace` group carry `data.labels` `{}` and no ownership or deployment field

## REMOVED Requirements

### Requirement: Namespace and application group metadata

**Reason**: The application-metadata metric was the only source of `data.namespace_owner`, `data.namespace_group`, `data.namespace_group_owner`, `data.namespace_alias`, `data.deployed_by` and `data.deployed_at`, and it is removed.

**Migration**: Stop reading the six fields. They were `omitempty`, so a client that handles their absence needs no change. A client that needs the values joins them itself on the `(cluster, namespace)` or `(cluster, namespace, application)` its groups name. The groups themselves, their ids and their nesting are unchanged.
