# Spec Delta

## MODIFIED Requirements

### Requirement: Pod controller-owner attribute with ReplicaSet skip

The topology reader SHALL resolve each pod's **controller owner** — the `kube_pod_owner` owner whose `owner_is_controller="true"` — and surface it as a typed, nullable `owner` attribute (`{kind, name}`), serialised as `data.owner` (`omitempty`) and **never inside `labels`**. An owner of `kind="ReplicaSet"` SHALL be resolved one level up via `kube_replicaset_owner`.

#### Scenario: Multiple controller owners pick deterministically

- **WHEN** multiple controller owners are reported for a single `(cluster, namespace, pod)`
- **THEN** every `kind="ReplicaSet"` controller owner is first resolved to its owning Deployment (see "ReplicaSet skip"), and the reader then picks the lexically-smallest `(kind, name)` among the resolved owners, so the emitted entity is stable across rebuilds
- **AND** a pod reported as owned by ReplicaSet `web-7d9` (owned by Deployment `web`) and by Job `own-job` emits `{kind:"Deployment", name:"web"}`

#### Scenario: ReplicaSet skip

- **WHEN** a controller owner has `kind="ReplicaSet"`
- **THEN** the reader transparently skips the ReplicaSet and looks up `kube_replicaset_owner` keyed by `(cluster, namespace, replicaset=owner_name)`
- **AND** if a series with `owner_kind="Deployment"` exists for that ReplicaSet, the emitted `owner` is `{kind:"Deployment", name:<deployment>}`; when several such series exist, the lexically-smallest non-empty `owner_name` wins, independent of series order
- **AND** if no `kube_replicaset_owner` series exists for it (a bare ReplicaSet with no owning Deployment), the emitted `owner` remains `{kind:"ReplicaSet", name:<replicaset>}`

#### Scenario: ReplicaSet with several Deployment owners picks deterministically

- **WHEN** `kube_replicaset_owner` reports two series with `owner_kind="Deployment"` for one `(cluster, namespace, replicaset)`, naming `web-b` and `web-a`
- **THEN** the emitted `owner` is `{kind:"Deployment", name:"web-a"}` whatever order the two series arrive in
- **AND** the pod's Application is resolved through Deployment `web-a`

#### Scenario: Other owner kinds are surfaced verbatim

- **WHEN** the controller owner is of any other kind (`DaemonSet`, `StatefulSet`, `Job`, `Node` for static pods reported as a controller, etc.)
- **THEN** it is surfaced verbatim with no further resolution

#### Scenario: Missing owner emits nothing

- **WHEN** a pod has no controller owner (`kube_pod_owner` absent for the pod, or no series with `owner_is_controller="true"`)
- **THEN** the reader emits a nil `owner` so `data.owner` is omitted entirely, and emits no empty object, no empty-string fields, and no owner key in `labels`
- **AND** `kube_pod_owner` and `kube_replicaset_owner` are OPTIONAL: when absent the reader builds a valid topology with no `owner` on any pod and does not fail the build

#### Scenario: Owner adds no node or edge type

- **WHEN** a pod carries an `owner`
- **THEN** no new node or edge type is introduced — the owner is a typed attribute on the existing `type="pod"` node (the same precedent as the `ipaddress` attribute), keeping `labels` a strict `map[string]string` of typological metadata

#### Scenario: Pod owned by a Deployment via ReplicaSet

- **WHEN** `kube_pod_owner{cluster="cluster-alpha", namespace="shop", pod="checkout-1", owner_kind="ReplicaSet", owner_name="checkout-7f9c", owner_is_controller="true"}` and `kube_replicaset_owner{cluster="cluster-alpha", namespace="shop", replicaset="checkout-7f9c", owner_kind="Deployment", owner_name="checkout"}` are present
- **THEN** the emitted pod entity has `owner={kind:"Deployment", name:"checkout"}` (the intermediate ReplicaSet does not appear), and no `owner_kind` / `owner_name` key in `labels`

#### Scenario: Bare ReplicaSet with no owning Deployment

- **WHEN** `kube_pod_owner{..., pod="adhoc-1", owner_kind="ReplicaSet", owner_name="adhoc-rs", owner_is_controller="true"}` is present but no `kube_replicaset_owner` series exists for `adhoc-rs`
- **THEN** the emitted pod entity has `owner={kind:"ReplicaSet", name:"adhoc-rs"}`

#### Scenario: Pod owned directly by a non-ReplicaSet controller

- **WHEN** `kube_pod_owner{..., pod="logs-x9", owner_kind="DaemonSet", owner_name="fluentd", owner_is_controller="true"}` is present
- **THEN** the emitted pod entity has `owner={kind:"DaemonSet", name:"fluentd"}` with no `kube_replicaset_owner` lookup

#### Scenario: Pod with no controller owner

- **WHEN** no `kube_pod_owner` series with `owner_is_controller="true"` exists for a pod (e.g. a static or bare pod)
- **THEN** the emitted pod entity has a nil `owner` (`data.owner` omitted entirely) and carries no owner key in `labels`

#### Scenario: Owner metrics absent entirely

- **WHEN** the upstream contains `kube_pod_info` but no `kube_pod_owner` or `kube_replicaset_owner` series for the window
- **THEN** the reader produces a valid topology with no `owner` on any pod and does not fail the build
