# Spec Delta

## MODIFIED Requirements

### Requirement: Pod `application` and `containers` attributes

Every `data` object for a `type="pod"`, `type="service"`, or `type="pvc"` node SHALL be able to expose an `application` attribute, and every `type="pod"` node SHALL additionally be able to expose a `containers` attribute, all with `omitempty` semantics and all **outside `labels`** (which stays a strict `map[string]string`). The attributes SHALL NOT be encoded as numbers or booleans.

#### Scenario: Application is the resolved ArgoCD Application name

- **WHEN** a node carries `application`
- **THEN** it is a `string`, the node's ArgoCD Application name as resolved by the `cluster-topology-source` capability from the selected source: under the label source (the default) the `app.kubernetes.io/instance` label, under the annotation source the `argocd.argoproj.io/tracking-id` annotation, read from a pod's controller, from a service itself, or from a PVC itself
- **AND** no value comes from the source that is not selected
- **AND** under the label source the label value is used verbatim, and under the annotation source all three node types derive the value from the same `<app>:<group>/<kind>:<ns>/<name>` parse

#### Scenario: Pod application source order

- **WHEN** a `type="pod"` node's Application is resolved
- **THEN** it comes only from the pod's **controller**: under the label source from its label series (`kube_deployment_labels`, `kube_statefulset_labels`, `kube_daemonset_labels`, `kube_replicaset_labels`, `kube_job_labels`, `kube_cronjob_labels`), under the annotation source from its annotation series (`kube_deployment_annotations`, `kube_statefulset_annotations`, `kube_daemonset_annotations`, `kube_replicaset_annotations`, `kube_job_annotations`, `kube_cronjob_annotations` — see "Pod ArgoCD Application attribute")
- **AND** the two sources have no order: the one not selected is never consulted
- **AND** no other series is a source of a pod's Application, on any endpoint

#### Scenario: Service and PVC application source

- **WHEN** a `type="service"` / `type="pvc"` node's Application is resolved
- **THEN** it comes from `kube_service_labels` / `kube_persistentvolumeclaim_labels` under the label source, and from `kube_service_annotations` / `kube_persistentvolumeclaim_annotations` under the annotation source (see "Service and PVC ArgoCD Application resolution")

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

- **WHEN** the response contains a pod node whose resolved controller is a Deployment whose `kube_deployment_labels` series carries `label_app_kubernetes_io_instance="checkout"`
- **THEN** the corresponding `type="pod"` node carries `data.application: "checkout"` and `data.labels` contains no `label_app_kubernetes_io_instance` / `annotation_argocd_argoproj_io_tracking_id` / `argocd_tracking_id` / `application` key

#### Scenario: Pod node omits application when its controller has no instance label

- **WHEN** under the label source the response contains a pod node whose resolved controller carries no instance label, with or without a `argocd.argoproj.io/tracking-id` annotation
- **THEN** the corresponding `type="pod"` node's `data` object includes no `application` field

#### Scenario: Pod node omits application when its controller has no annotation

- **WHEN** under the annotation source the response contains a pod node whose resolved controller carries no `argocd.argoproj.io/tracking-id` annotation — including a pod whose own `kube_pod_owner` series carried a non-standard `argocd_tracking_id` label
- **THEN** the corresponding `type="pod"` node's `data` object includes no `application` field, and the pod nests under its `controller` group with no `application` group between it and its namespace

#### Scenario: Service node carries application when resolved

- **WHEN** the response contains a service node whose `kube_service_labels` series carried `label_app_kubernetes_io_instance="checkout"`
- **THEN** the corresponding `type="service"` node carries `data.application: "checkout"` and `data.labels` contains no `label_app_kubernetes_io_instance` / `annotation_argocd_argoproj_io_tracking_id` / `application` key

#### Scenario: PVC node carries application when resolved

- **WHEN** the response contains a PVC node whose `kube_persistentvolumeclaim_labels` series carried `label_app_kubernetes_io_instance="mongo"`
- **THEN** the corresponding `type="pvc"` node carries `data.application: "mongo"` and `data.labels` contains no `label_app_kubernetes_io_instance` / `annotation_argocd_argoproj_io_tracking_id` / `application` key

#### Scenario: Nodes carry application under the annotation source

- **WHEN** under the annotation source a pod's Deployment, a service and a PVC carry `annotation_argocd_argoproj_io_tracking_id` values resolving to Application `checkout`, and instance labels with another value
- **THEN** the `type="pod"`, `type="service"` and `type="pvc"` nodes each carry `data.application: "checkout"` and the same `data.labels` as under the label source

#### Scenario: PVC node carries inherited application from a mounting pod

- **WHEN** the response contains a PVC node that has no Application of its own in the selected source but is mounted (via a `pod-mounts-pvc` edge) by a pod whose controller resolves ArgoCD Application `checkout` (see cluster-topology-source "PVC ArgoCD Application inheritance from mounting pod")
- **THEN** the corresponding `type="pvc"` node carries `data.application: "checkout"` — indistinguishable from a value of the PVC's own — `data.labels` contains no `application`, instance-label or tracking-id key, and the PVC nests under the `<cluster>/namespace/<ns>/application/checkout` compound group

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
