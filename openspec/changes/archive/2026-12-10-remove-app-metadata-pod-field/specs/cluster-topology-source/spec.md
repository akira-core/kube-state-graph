# Spec Delta

## MODIFIED Requirements

### Requirement: Pod ArgoCD Application attribute

The topology reader SHALL resolve each pod's **ArgoCD Application** from the `annotation_argocd_argoproj_io_tracking_id` label of its **controller**'s annotation series and surface it as a typed, nullable `application` attribute (a string), serialised as `data.application` (`omitempty`) and **never inside `labels`**. It SHALL NOT read any `argocd_tracking_id` label from `kube_pod_owner`. The controller chain SHALL be its only source.

#### Scenario: The controller is the only annotation source

- **WHEN** ArgoCD applies a workload
- **THEN** it stamps `argocd.argoproj.io/tracking-id` on the workload objects it applies, never on the pods a controller spawns, so the controller is the only place the annotation exists

#### Scenario: Controller lookup key

- **WHEN** the reader resolves a pod's Application through its controller
- **THEN** the lookup key is the pod's own resolved controller owner from "Pod controller-owner attribute with ReplicaSet skip" — `(cluster, namespace, owner_kind, owner_name)` — so a pod owned through a ReplicaSet is looked up against its already-resolved **Deployment** and no additional owner hop is needed for that case
- **AND** a pod with no controller owner resolves no Application

#### Scenario: Controller-annotation index

- **WHEN** the reader builds the controller-annotation index
- **THEN** it builds one index keyed `(cluster, namespace, kind, name)` from the six controller-annotation families, each contributing its own owner kind and identity label
- **AND** owner kind `Deployment` reads `kube_deployment_annotations` by `deployment`, `StatefulSet` reads `kube_statefulset_annotations` by `statefulset`, and `DaemonSet` reads `kube_daemonset_annotations` by `daemonset`
- **AND** owner kind `ReplicaSet` reads `kube_replicaset_annotations` by `replicaset`, `Job` reads `kube_job_annotations` by `job_name`, and `CronJob` reads `kube_cronjob_annotations` by `cronjob`
- **AND** a series whose identity label is empty is skipped, and a series missing the `cluster` label is bucketed under `cluster="unknown"` (the same rule as every other topology series)

#### Scenario: Unconfigured allowlist and missing label emit no Application

- **WHEN** the annotation allowlist is not configured (the common state under stock kube-state-metrics), so the six controller-annotation families and `kube_job_owner` return empty vectors
- **THEN** no pod resolves an Application from the controller chain and the build does not fail
- **AND** when the label is absent, empty, or unmatched for a pod, the reader emits a nil `application` so `data.application` is omitted entirely, never an empty string or any application key in `labels`

#### Scenario: Application adds no node or edge type

- **WHEN** a pod carries an `application`
- **THEN** no new node or edge type is introduced — the Application is a typed attribute on the existing `type="pod"` node (the same precedent as the `owner` attribute), keeping `labels` a strict `map[string]string` of typological metadata

#### Scenario: Pod with a full ArgoCD tracking-id

- **WHEN** `kube_pod_owner{cluster="cluster-alpha", namespace="shop", pod="checkout-1", owner_kind="ReplicaSet", owner_name="checkout-7f9c", owner_is_controller="true"}`, `kube_replicaset_owner{cluster="cluster-alpha", namespace="shop", replicaset="checkout-7f9c", owner_kind="Deployment", owner_name="checkout"}` and `kube_deployment_annotations{cluster="cluster-alpha", namespace="shop", deployment="checkout", annotation_argocd_argoproj_io_tracking_id="storefront:apps/Deployment:shop/checkout"}` are present
- **THEN** the emitted pod entity has `application="storefront"` (the segment before the first `:`), `owner={kind:"Deployment", name:"checkout"}`, and no tracking-id key in `labels`

#### Scenario: Pod owned directly by a StatefulSet

- **WHEN** a pod's resolved owner is `{kind:"StatefulSet", name:"mongo"}` and `kube_statefulset_annotations{cluster="cluster-alpha", namespace="db", statefulset="mongo", annotation_argocd_argoproj_io_tracking_id="mongo:apps/StatefulSet:db/mongo"}` is present
- **THEN** the emitted pod entity has `application="mongo"`

#### Scenario: Pod owned directly by a DaemonSet

- **WHEN** a pod's resolved owner is `{kind:"DaemonSet", name:"fluentd"}` and `kube_daemonset_annotations{cluster="cluster-alpha", namespace="platform", daemonset="fluentd", annotation_argocd_argoproj_io_tracking_id="logging:apps/DaemonSet:platform/fluentd"}` is present
- **THEN** the emitted pod entity has `application="logging"`

#### Scenario: Pod owned by a bare ReplicaSet

- **WHEN** a pod's resolved owner is `{kind:"ReplicaSet", name:"adhoc-rs"}` (no owning Deployment) and `kube_replicaset_annotations{cluster="cluster-alpha", namespace="shop", replicaset="adhoc-rs", annotation_argocd_argoproj_io_tracking_id="adhoc:apps/ReplicaSet:shop/adhoc-rs"}` is present
- **THEN** the emitted pod entity has `application="adhoc"`

#### Scenario: Pod with no ArgoCD label

- **WHEN** a pod's resolved owner is `{kind:"Deployment", name:"checkout"}` and the matching `kube_deployment_annotations` series carries an empty `annotation_argocd_argoproj_io_tracking_id` (or no series matches)
- **THEN** the emitted pod entity has a nil `application` (`data.application` omitted entirely) and carries no application key in `labels`

#### Scenario: Pod with no controller owner

- **WHEN** no `kube_pod_owner` series with `owner_is_controller="true"` exists for a pod
- **THEN** the emitted pod entity has a nil `application` and no controller-annotation lookup is attempted

#### Scenario: ArgoCD label absent entirely

- **WHEN** the upstream contains `kube_pod_owner` series but none of the six controller-annotation families for the window
- **THEN** the reader produces a valid topology with no `application` on any pod and does not fail the build

#### Scenario: Application-metadata metric never names a pod Application

- **WHEN** the application-metadata metric is configured and carries a row whose `pod` label equals pod `checkout-1`'s name and whose `app` field is `shop-v2`, and the pod's Deployment carries tracking-id `storefront:apps/Deployment:shop/checkout`
- **THEN** the emitted pod entity has `application="storefront"` and its `owner` is `{kind:"Deployment", name:"checkout"}`
- **AND** every pod's Application is the same whether the metric is unset, configured, unserved, or its query failed

#### Scenario: Ownerless pod named by a metric row resolves no Application

- **WHEN** no `kube_pod_owner` series with `owner_is_controller="true"` exists for a pod and an application-metadata row's `pod` label equals that pod's name and its `app` field is `shop-v2`
- **THEN** the emitted pod entity has a nil `application` (`data.application` omitted entirely)

### Requirement: Unsupported owner kinds resolve no pod Application

A pod whose resolved controller owner is of a kind with no kube-state-metrics annotation family SHALL resolve no Application from the controller chain, and so no Application at all, because the application-metadata metric SHALL NOT supply one. The reader SHALL NOT fail the build, SHALL keep the pod's `owner` attribute, and SHALL NOT emit an empty string.

#### Scenario: Kinds without an annotation family

- **WHEN** a pod's resolved owner is a `ReplicationController` (no `kube_replicationcontroller_annotations` exists), a `Node` (static / mirror pods), or any third-party CRD controller such as argo-rollouts `Rollout` or OpenKruise `CloneSet`
- **THEN** the pod resolves no Application from the controller chain

#### Scenario: Owner kind with no annotation family

- **WHEN** a pod's resolved owner is `{kind:"Rollout", name:"canary"}` or `{kind:"ReplicationController", name:"legacy"}`
- **THEN** the emitted pod entity keeps that `owner`, has a nil `application`, and the build does not fail

#### Scenario: Metric row does not rescue an unsupported owner kind

- **WHEN** a pod's resolved owner is `{kind:"Rollout", name:"canary"}` and the application-metadata metric carries a row whose `pod` label equals the pod's name and whose `app` field is `canary-app`
- **THEN** the emitted pod entity keeps that `owner`, has a nil `application`, and the build does not fail

### Requirement: PVC ArgoCD Application inheritance from mounting pod

When a PVC entity has **no** ArgoCD Application resolved from its own annotation, the topology reader SHALL **inherit** the **lexically-smallest non-empty** Application among the pods that mount it via `pod-mounts-pvc` edges. Inheritance is a strictly-ordered fallback: a PVC's own annotation-resolved Application SHALL ALWAYS win and SHALL NEVER be overridden by inheritance.

#### Scenario: Inheritance candidates

- **WHEN** the "Service and PVC ArgoCD Application resolution" path produced no Application for a PVC — the `kube_persistentvolumeclaim_annotations` series is absent, unmatched, has an empty `annotation_argocd_argoproj_io_tracking_id` label, or that label's leading segment is empty
- **THEN** for every `pod-mounts-pvc` edge incident to the PVC (source = a pod entity, target = the PVC entity), the mounting pod's own resolved Application (see "Pod ArgoCD Application attribute") is a candidate
- **AND** a mounting pod with no resolved Application contributes no candidate
- **AND** each candidate is the mounting pod's controller-chain Application; the application-metadata metric never contributes a candidate, because it never names a pod Application

#### Scenario: Inherited Application is indistinguishable on the wire

- **WHEN** a PVC inherits an Application
- **THEN** it is baked onto the PVC node's typed `application` attribute (graph-api "Pod `application` and `containers` attributes") and drives the PVC's `application` compound-group nesting (graph-api "Cytoscape compound node grouping") **identically** to an annotation-resolved one, so the wire output is **indistinguishable** from a natively-resolved PVC Application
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

- **WHEN** a PVC `cluster-alpha/shop/checkout-data` has no `kube_persistentvolumeclaim_annotations` tracking-id annotation and a pod `cluster-alpha/<uid>` resolving Application `checkout` mounts it via a `pod-mounts-pvc` edge
- **THEN** the `cluster-alpha/shop/checkout-data` PVC entity resolves Application `checkout`, surfaced on its `application` attribute (no `application` / `argocd_tracking_id` key in `labels`), and nesting it under the `cluster-alpha/namespace/shop/application/checkout` compound group

#### Scenario: Own annotation wins over inheritance

- **WHEN** a PVC resolves Application `mongo` from its own `annotation_argocd_argoproj_io_tracking_id` AND is mounted by a pod resolving Application `checkout`
- **THEN** the PVC keeps Application `mongo` (its own annotation) and never inherits `checkout`

#### Scenario: Deterministic lexically-smallest pick across multiple mounting pods

- **WHEN** a PVC with no own annotation is mounted by two pods resolving Applications `b-app` and `a-app`
- **THEN** the PVC inherits `a-app` (the lexically smallest non-empty candidate) deterministically across rebuilds, independent of edge iteration order

#### Scenario: Mounting pod with no Application yields no inheritance

- **WHEN** a PVC with no own annotation is mounted only by pods that have no resolved Application
- **THEN** the PVC carries no Application, nests under its namespace group, and the build does not fail

#### Scenario: Inheritance is resolved before projection

- **WHEN** a PVC inherits Application `checkout` from its mounting pod at build time
- **THEN** the PVC node's `application` attribute is `checkout` in the response under any filter projection, because inheritance is resolved over the full graph before projection and is not recomputed per request

#### Scenario: Inheritance ignores the application-metadata metric

- **WHEN** PVC `data-1` carries no Application of its own and is mounted only by a pod whose controller chain resolves no Application, while an application-metadata row's `pod` label equals that pod's name and its `app` field is `shop-v2`
- **THEN** the PVC carries no Application, nests under its namespace group, and the build does not fail

## REMOVED Requirements

### Requirement: Application-metadata metric takes precedence for the pod Application

**Reason**: The application-metadata metric's `pod` label carries a static value in real deployments, not the pod's name, so the per-pod join either missed every pod or attached an Application to the wrong pod. The `pod` field is removed from the `app-metadata-source` capability and the metric no longer names a pod Application.

**Migration**: A pod's Application now comes only from the controller-annotation chain ("Pod ArgoCD Application attribute"), and an Application-less PVC inherits only controller-chain values. To give a pod an Application, annotate its controller with `argocd.argoproj.io/tracking-id` and allowlist that annotation in kube-state-metrics. A `pod` entry in `--app-metadata-labels` / `KSG_APP_METADATA_LABELS` now fails startup and must be removed. The metric still supplies the namespace and Application group fields.
