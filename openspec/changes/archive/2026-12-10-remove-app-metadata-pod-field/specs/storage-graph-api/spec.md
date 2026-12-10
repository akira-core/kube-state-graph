# Spec Delta

## MODIFIED Requirements

### Requirement: Application roots are tracked through their controllers and claims

When a `/v1/storage-graph` request's root kind is `application`, the build SHALL track two sets: the pods a three-stage recovery attributes to the root Applications, and the claims carrying a root Application of their own. The recovery SHALL be a **candidate generator, never a judge**.

#### Scenario: A Deployment-managed stateless pod is recovered and drawn

- **WHEN** a client sends `?az=zone-a&env=prod&application=checkout`, Deployment `shop/web` carries tracking-id `checkout:apps/Deployment:shop/web`, `kube_replicaset_owner` names ReplicaSet `web-7d9f` as owned by Deployment `web`, `kube_pod_owner` names pod `web-7d9f-abc` as controlled by that ReplicaSet, and the pod mounts no claim
- **THEN** stage 1 issues the six annotation families each with a matcher on `annotation_argocd_argoproj_io_tracking_id` admitting exactly the values whose segment before the first `:` is `checkout`, alongside `annotation_argocd_argoproj_io_tracking_id!=""` and `<az-key>="zone-a",<env-key>="prod"`; stage 2 issues `kube_replicaset_owner` restricted to `owner_kind="Deployment"` and `owner_name` in `{web}` and no `kube_job_owner`; stage 3 issues `kube_pod_owner` restricted to `owner_is_controller="true"`, `owner_kind="ReplicaSet"` and `owner_name` in `{web-7d9f}`; the pod read restricts `pod` to `{web-7d9f-abc}` plus every mounter of a tracked claim; and the body contains `web-7d9f-abc` with `data.application="checkout"`, its compound parents, and no edge

#### Scenario: A CronJob-managed pod is recovered through the reverse Job hop

- **WHEN** a client sends `?application=reports`, CronJob `batch/nightly` carries tracking-id `reports:batch/CronJob:batch/nightly`, `kube_job_owner` names Job `nightly-28901` as controlled by it, and `kube_pod_owner` names pod `nightly-28901-x` as controlled by that Job
- **THEN** stage 2 issues `kube_job_owner` with `owner_kind="CronJob",owner_is_controller="true"` and `owner_name` in `{nightly}`, stage 3 issues `kube_pod_owner` for kind `Job` with `owner_name` in `{nightly-28901}`, and the body contains `nightly-28901-x` with `data.application="reports"` and `data.owner={kind:"Job", name:"nightly-28901"}`

#### Scenario: An over-admitted pod is loaded and dropped

- **WHEN** a client sends `?application=beta`, and StatefulSet `shop/db` carries two tracking-ids in the window, `alpha:apps/StatefulSet:shop/db` and `beta:apps/StatefulSet:shop/db`
- **THEN** stage 1 admits `db`, its pods are read, each resolves `data.application="alpha"` (the lexically-smallest tracking-id), none is a root, and the body is byte-identical to the body of the same request against an estate where `db` carries only the `alpha` tracking-id

#### Scenario: No controller or claim carries the Application

- **WHEN** a client sends `?application=typo`, and no controller-annotation or claim-annotation series in the selected estate carries a tracking-id naming `typo`
- **THEN** stage 1 and the claim-annotation read issue their queries, no stage-2, stage-3, claim-binding, pod or application-metadata query is issued, and the body is empty

#### Scenario: Only the recovered pods' bindings are read

- **WHEN** a client sends `?application=checkout`, the recovery returns `orders-0`, and the estate also holds pods `catalog-0` (claim `catalog-data`, unannotated, mounted by nobody else) and `ledger-0` (claim `ledger-data`, own-annotated `billing:…`)
- **THEN** the claim-binding query by pod is restricted to `namespace="shop",pod="orders-0"`, `catalog-0` and `ledger-0` are never read, and the body is byte-identical to the body an unrestricted read produces

#### Scenario: A same-named pod in another namespace contributes no claim

- **WHEN** a client sends `?application=checkout`, the recovery returns `shop/web-0`, and `platform/web-0`, owned by a controller carrying no root Application, mounts claim `platform/platform-data`
- **THEN** the claim-binding query by pod carries `namespace="shop",pod="web-0"`, `platform-data` is never tracked, and no claim-side, pod, node or Harvest query is issued on its account

#### Scenario: Every mounter of a tracked claim is read

- **WHEN** a client sends `?application=checkout`, the recovery returns `orders-0`, and the RWX claim `shared-data` is mounted by `orders-0` and by `report-0`, whose controller resolves `alpha`
- **THEN** the pod scope is `{orders-0, report-0}`, the claim inherits `alpha` (the lexically-smallest mounter Application) so `report-0`'s path is not retained, and the `pvc-pod` edge to `orders-0` carries half the claim's figures with `labels.attribution="split"` — exactly as when every binding pod is read

#### Scenario: A co-mounter that sorts after the root is drawn through inheritance

- **WHEN** the same claim is instead mounted by `orders-0` (`checkout`) and `zeta-0` (`zeta`)
- **THEN** the claim inherits `checkout`, both `pvc-pod` paths are retained, and `zeta-0` is present as part of the claim's path with a split edge of its own

#### Scenario: A claim annotated with the Application is tracked without its pods

- **WHEN** a client sends `?application=billing`, claim `shop/ledger-data` carries tracking-id `billing:…`, and its only mounter `shop/ledger-0` resolves `ledger`
- **THEN** the claim-annotation read tracks `shop/ledger-data`, mounter completion loads `shop/ledger-0`, and the claim's complete path is retained

#### Scenario: A required stage failure fails the build

- **WHEN** a stage-3 `kube_pod_owner` chunk fails with an upstream error
- **THEN** the build returns an error and the request is mapped as an upstream failure, exactly as an unrestricted `kube_pod_owner` failure is

#### Scenario: An over-large Application set is rejected

- **WHEN** a client sends thousands of `application=` values, enough that a stage-1 family's restriction would take more queries than the maximum
- **THEN** the server returns 400 with `reason: "invalid_scope"`, no upstream query is issued, and no family is read across the zone in its place

#### Scenario: The namespace filter narrows the recovery

- **WHEN** a client sends `?application=checkout&namespace=shop` and `checkout` owns controllers in `shop` and `platform`
- **THEN** every stage-1, stage-2 and stage-3 query and the claim-annotation query carry `namespace="shop"`, only the `shop` pods and claims are tracked, and the body holds no `platform` pod

#### Scenario: A request with another root kind issues no recovery

- **WHEN** a client sends `?az=zone-a&env=prod&aggr=aggr1`
- **THEN** no query restricted on `annotation_argocd_argoproj_io_tracking_id` or on `owner_name` is issued

#### Scenario: The recovery is tallied under the family name

- **WHEN** a client sends `?application=checkout`, stage 1 returns two `kube_deployment_annotations` series, and the by-reference controller read later returns three for the loaded pods' Deployments
- **THEN** the per-family tally carries `kube_deployment_annotations` with `5`, and a family only the recovery issued is present with the count of series its restriction matched

#### Scenario: A stage-1 annotation chunk failure fails the build

- **WHEN** a stage-1 `kube_job_annotations` chunk fails with an upstream error while every other query succeeds
- **THEN** the build returns an error, the request is mapped as an upstream failure naming `kube_job_annotations`, and no body is returned

#### Scenario: A pod named only by the metric is seeded and drawn

- **WHEN** the metric is configured and served, a client sends `?application=canary-app`, no controller or claim carries a tracking-id naming `canary-app`, and an application-metadata row carries `app="canary-app"` with a `pod` label value equal to pod `shop/canary-0` (owned by a `Rollout`), which mounts claim `shop/canary-data`
- **THEN** no application-metadata query restricted on the configured `app` label is issued, `canary-0` and `canary-data` are not tracked, no claim-binding or pod query is issued, and the body is empty

#### Scenario: A seeded pod whose resolved Application differs is dropped

- **WHEN** the metric is configured and served, a client sends `?application=x`, pod `shop/web-0` is controlled by a StatefulSet carrying tracking-id `x:apps/StatefulSet:shop/web`, and an application-metadata row in namespace `shop` carries `app="w"` with a `pod` label value equal to `web-0`
- **THEN** the recovery loads `web-0`, it resolves `data.application="x"` through its controller, it is a root, and the body's nodes, edges, `data.application` and `data.parent` values equal those of the same request with the metric unset

#### Scenario: Unserved metric issues no seed

- **WHEN** the metric is configured but no backend serves `appmeta`, and a client sends `?application=checkout`
- **THEN** no application-metadata query is issued and the body equals that of a deployment with the metric unset

#### Scenario: The two tracked sets and their sources

- **WHEN** the root kind is `application`
- **THEN** the first set is fed by one candidate source: the pods owned by a controller whose ArgoCD tracking-id names one of the root Applications, recovered in three stages; no application-metadata row adds a pod to it
- **AND** the second set is the claims carrying a root Application of their own, read from `kube_persistentvolumeclaim_annotations` restricted on `annotation_argocd_argoproj_io_tracking_id` exactly as stage 1 restricts the controller families

#### Scenario: Recovered pods' bindings name the tracked claims

- **WHEN** the recovered pods are known
- **THEN** the claim-binding family is read restricted to their `(namespace, pod)` pairs — the namespace the recovering `kube_pod_owner` row carries, grouped across namespaces as every read of known pods is — keeping only rows whose `(cluster, namespace, pod)` is a recovered pod, so a same-named pod elsewhere contributes no claim
- **AND** the claims those rows bind, together with the own-annotated claims, form the tracked claim set of "Every root kind is tracked from its own tier to its claims", and every mounter of a tracked claim is then loaded by the mounter completion of "The tracked claims expand to both ends of the chain"

#### Scenario: The forward resolution alone decides a root

- **WHEN** a pod is recovered
- **THEN** it is read exactly like any other scoped pod, its Application is resolved by the same controller-annotation rules every pod's is, and whether it is a root is decided solely by the projection over that resolved value
- **AND** a recovered pod whose resolved Application is not a root value — a controller whose lexically-smallest tracking-id in the window names a different Application — is loaded and then dropped, so the body is a pure function of the forward resolution and never of the recovery

#### Scenario: The stages are gated in order

- **WHEN** the recovery runs
- **THEN** it runs in three stages, each waiting on the previous alone, and stage 1 is derived from the request, so nothing precedes it

#### Scenario: Stage 1 reads controllers by tracking-id

- **WHEN** stage 1 runs
- **THEN** each of the six controller-annotation families (`kube_deployment_annotations`, `kube_statefulset_annotations`, `kube_daemonset_annotations`, `kube_replicaset_annotations`, `kube_job_annotations`, `kube_cronjob_annotations`) is issued restricted on `annotation_argocd_argoproj_io_tracking_id` to exactly the values whose segment before the first `:` is one of the root values (a value with no `:` matches when it equals a root value verbatim), composed with the family's fixed selector and the request-scoped matchers — never replacing either
- **AND** root values are sorted, de-duplicated and escaped so a value carrying a regex metacharacter matches itself and nothing else
- **AND** the stage yields one name set per kind from each family's identity label (`deployment`, `statefulset`, `daemonset`, `replicaset`, `job_name`, `cronjob`)

#### Scenario: Stage 2 takes the reverse hops

- **WHEN** stage 2 runs
- **THEN** `kube_replicaset_owner` is issued restricted to `owner_kind="Deployment"` and `owner_name` in the stage-1 Deployment names, yielding ReplicaSet names, and `kube_job_owner` is issued restricted on `owner_name` to the stage-1 CronJob names beside its fixed selector, yielding Job names
- **AND** a stage-1 name set that is empty issues no query for its hop

#### Scenario: Stage 3 reads pods by owner

- **WHEN** stage 3 runs
- **THEN** `kube_pod_owner` is issued restricted to `owner_is_controller="true"`, one query per owner kind whose name set is non-empty: `ReplicaSet` for stage-1 ∪ stage-2 ReplicaSet names; `Job` for stage-1 ∪ stage-2 Job names; `StatefulSet` and `DaemonSet` for their stage-1 names; `Deployment` and `CronJob` for their stage-1 names, for a pod directly owned by either
- **AND** the recovered `pod` labels are the recovered pods

#### Scenario: Recovery reads are chunked and fail closed

- **WHEN** a recovery restriction is issued
- **THEN** it is chunked deterministically under the shared byte budget, one query per chunk, results merged in chunk order, each chunk issued under the bare family name
- **AND** a chunk error on any recovery family — the six controller-annotation families, `kube_persistentvolumeclaim_annotations`, `kube_replicaset_owner`, `kube_job_owner` and `kube_pod_owner` — fails the build, as "Storage build fails closed on upstream query errors" requires, and caller-originated cancellation fails the request whatever the family

#### Scenario: The application-metadata seed runs beside stage 1

- **WHEN** the metric is configured and served, and a client sends `?application=checkout`
- **THEN** no application-metadata query restricted on the configured `app` label is issued, no application-metadata query runs beside stage 1 or before pods and claims are loaded, and the only application-metadata read is the namespace-restricted read of "Storage build reads the application-metadata metric by namespace"
- **AND** the body's nodes, edges, `data.application` and `data.parent` values equal those of the same request with the metric unset, since the metric feeds neither tracked set

#### Scenario: Only request-derived reads are bounded

- **WHEN** stage 1 or the claim-annotation read would take more than the fixed maximum number of queries
- **THEN** the request is rejected 400 with `reason: "invalid_scope"` before any upstream query is issued, as "Every root kind is tracked from its own tier to its claims" requires of every root set
- **AND** stages 2 and 3, derived from upstream data, are not bounded
- **AND** no other bound applies to an `application=` root set: a root set within the maximum for stage 1 and the claim-annotation read is admitted whether or not the application-metadata metric is configured

#### Scenario: Recovery series are tallied with the by-reference read

- **WHEN** a recovery stage returns series
- **THEN** they are counted under the family's name in the build's per-family tally, added to what the by-reference read of the same family contributes

#### Scenario: The tracked set is output-preserving

- **WHEN** the projection retains a path for an `application` root
- **THEN** a pod can be a root only if it resolves a root Application, and every such pod is recovered
- **AND** a path is retained only through a pod hit, whose pod is recovered and whose claims are therefore tracked, or through a claim hit, where the claim is own-annotated (read by tracking-id) or inherits the Application from a mounter that is recovered

#### Scenario: An empty stage yields nothing downstream

- **WHEN** a stage returns no series
- **THEN** nothing downstream of it is issued on its account, and when no controller and no claim carries a root Application, no binding, pod or later query is issued

### Requirement: Storage build fails closed on upstream query errors

A `/v1/storage-graph` build SHALL fail when ANY upstream query it issues returns an error — whatever the family, and whichever chunk, phase, stage or backend of that family failed — with two exceptions, `ALERTS` and the application-metadata read (`app_metadata`), and apart from them the endpoint SHALL NOT return a body with a silently missing family. `GET /v1/graph` SHALL keep every existing error class unchanged.

#### Scenario: A volume-label failure fails the storage request

- **WHEN** a client sends `GET /v1/storage-graph?...&az=zone-a&env=prod&aggr=aggr00` and the `volume_labels` query fails with an upstream error
- **THEN** the server returns 502 with `reason: "upstream"` and `message: "upstream query failed: volume_labels"`, and returns no graph body

#### Scenario: A QoS chunk failure fails the storage request

- **WHEN** the scoped QoS read is split into three chunks and the second `qos_read_ops` chunk fails
- **THEN** the server returns 502 with `reason: "upstream"` naming `qos_read_ops`

#### Scenario: A kubelet failure fails the storage request

- **WHEN** the `kubelet_volume_stats_used_bytes` query fails with an upstream error
- **THEN** the server returns 502 with `reason: "upstream"` naming `kubelet_volume_stats_used_bytes`

#### Scenario: One backend failing a Harvest query fails the storage request

- **WHEN** two backends serve `harvest` for the request's zone and one of them fails the `aggr_space_used` query
- **THEN** the server returns 502 with `reason: "upstream"` naming `aggr_space_used`, and the message names no backend URL or host

#### Scenario: An ALERTS failure does not fail the storage request

- **WHEN** the `ALERTS` query fails with an upstream error and every other query succeeds
- **THEN** the server returns 200, no node carries an alert, every node's `status` is folded from its remaining signals, and the failure is counted on `kube_state_graph_upstream_query_failures_total{query="ALERTS"}`

#### Scenario: An empty family is not a failure

- **WHEN** `kube_job_annotations` returns an empty vector because the deployment does not allowlist Job annotations
- **THEN** the server returns 200 and the Job-owned pods resolve their Application through the CronJob hop exactly as on `/v1/graph`

#### Scenario: A zone with no backend is not a failure

- **WHEN** a client sends `?az=zone-c&env=prod&aggr=aggr1` and no backend serving `harvest` declares `zone-c`
- **THEN** the Harvest legs return empty vectors, the existing warning is logged, and the server returns 200

#### Scenario: The graph endpoint keeps degrading

- **WHEN** a client sends `GET /v1/graph` and the `volume_labels` query fails with an upstream error
- **THEN** the server returns 200, with its error classes unchanged and no `pvc-to-netapp-aggr` edge

#### Scenario: An application-metadata failure fails the storage request

- **WHEN** the metric is configured and served, one chunk, cluster scope or backend of the namespace-restricted application-metadata read fails with an upstream error, and every other query succeeds
- **THEN** the server returns 200 with the body of the same build with the metric unset: no namespace group carries `data.namespace_owner`, `data.namespace_group`, `data.namespace_group_owner` or `data.namespace_alias`, no application group carries `data.deployed_by` or `data.deployed_at`, and every node, edge, `data.application` and `data.parent` is unchanged
- **AND** the rows of the chunks, cluster scopes and backends that succeeded are discarded with the failed one, never applied in part
- **AND** one Warn naming `query=app_metadata` is logged, naming neither the configured metric nor a backend URL, as the `app-metadata-source` capability's "Graph-build degrade on the metric" defines, and no 502 `upstream query failed: app_metadata` is returned

#### Scenario: Cancellation and deadline on the application-metadata read are not degraded

- **WHEN** the caller cancels a storage build, or its `--build-timeout` expires, while the application-metadata read is in flight
- **THEN** the request maps to the existing `canceled` mapping (499) or to 504 `timeout` respectively, exactly as for any other query, and no degraded body is returned

#### Scenario: Families that degrade on the graph endpoint fail closed here

- **WHEN** a storage build's query of a family `/v1/graph` reads as OPTIONAL or degrading fails — `volume_labels` (every read), the six `qos_*` workload families (every chunk), the two `qos_policy_fixed_max_throughput_*` families, `aggr_new_status`, `aggr_space_used`, `aggr_space_total`, `node_new_status`, `node_labels`, `node_cpu_busy`, `node_total_ops`, `node_total_latency`, `node_total_data`, `kubelet_volume_stats_used_bytes`, `kubelet_volume_stats_capacity_bytes`, `kube_replicaset_annotations` and `kube_job_annotations` (by-reference read and application recovery alike)
- **THEN** the build fails, because a storage body with a silently missing family is indistinguishable from a smaller estate — a filer with no flow, an aggregate with no I/O
- **AND** the per-family log-and-continue, per-chunk degrade and degraded-family hop-suppression rules of the `netapp-storage-graph` and `cluster-topology-source` capabilities apply to `/v1/graph` builds only
- **AND** `app_metadata`, which degrades on `/v1/graph` too, is not in this list: it feeds only the six group metadata fields and can change no node, edge, `data.application`, `data.parent` or root membership, so it degrades here as on `/v1/graph`

#### Scenario: The failure is mapped as a required-leg failure

- **WHEN** a storage build fails on an upstream query error
- **THEN** the server returns HTTP 502 with `reason: "upstream"`, exactly as for a required-leg failure, and a `message` naming the bare family whose query failed (`upstream query failed: <family>`) that carries no upstream URL, host, address or credential
- **AND** the failed query is still logged server-side with its full error and counted on `kube_state_graph_upstream_query_failures_total{query}`

#### Scenario: Timeout and cancellation keep their mappings

- **WHEN** a storage build exceeds `--build-timeout`, or the caller cancels it
- **THEN** the request still maps to 504 `timeout`, or to the existing `canceled` mapping, respectively

#### Scenario: The in-process surface returns the typed upstream error

- **WHEN** a storage build run through the in-process storage-graph engine surface fails on an upstream query error
- **THEN** it returns the same typed upstream error, carrying the family name

#### Scenario: What is not a failure

- **WHEN** a query returns an empty vector (a family the deployment does not export, an annotation family that is not allowlisted, a scope that matched nothing), a requested zone is declared by no backend serving the family (the existing empty-vector-and-warning rule), or the build does not issue a query
- **THEN** the build does not fail, because no query failed

#### Scenario: ALERTS stays optional

- **WHEN** an `ALERTS` query fails
- **THEN** it is logged and counted, the build continues with no alert attached to any node, and every node's `status` is folded from its remaining signals

### Requirement: Storage build reads the application-metadata metric by namespace

When the `app-metadata-source` metric is configured and served, every storage build SHALL read it after pods and claims are loaded, once per loaded cluster: restricted to that cluster and, on the configured `namespace` label, to the namespaces its loaded pods and claims carry, composed with the request matchers. A namespace SHALL NOT be read in a cluster that did not load it.

#### Scenario: Namespaces of pods and claims are read whole

- **WHEN** a storage build loads pods in namespace `shop` and an unmounted root claim in namespace `archive`
- **THEN** one application-metadata read carries that cluster's `cluster` matcher and the configured namespace label restricted to `archive|shop`, and returns every row of those namespaces in that cluster, whatever its `pod` label holds

#### Scenario: A namespace is read only in the cluster that loaded it

- **WHEN** a storage build loads pods in namespace `shop` of cluster `c1` and namespace `pay` of cluster `c2`, and cluster `c2` also has a namespace `shop`
- **THEN** one read carries `cluster="c1"` restricted to `shop`, another carries `cluster="c2"` restricted to `pay`, and no row of `c2`'s `shop` namespace is read

#### Scenario: Pod Application and group metadata come from the read

- **WHEN** the read returns a row of namespace `shop` naming Application `shop-v2`, owner `team-a` and user `alice`, and loaded pod `shop/web-0` resolves `shop-v2` through its controller chain
- **THEN** the `shop` namespace group carries `data.namespace_owner="team-a"` and the `shop-v2` application group carries `data.deployed_by="alice"`, while `web-0`'s `data.application="shop-v2"` comes from its controller chain, never from the row

#### Scenario: A row never sets a pod's Application

- **WHEN** the read returns a row of namespace `shop` naming Application `other` whose `pod` label value equals loaded pod `web-0`, and `web-0`'s controller chain resolves `shop-v2`
- **THEN** `web-0` carries `data.application="shop-v2"`, and a loaded pod whose controller chain resolves no Application carries no `data.application` whatever the rows name

#### Scenario: No loaded namespace issues no read

- **WHEN** a storage build loads no pod and no claim
- **THEN** no application-metadata query is issued

#### Scenario: Unset or unserved metric issues no read

- **WHEN** the metric is unset, or no backend serves `appmeta`
- **THEN** no application-metadata query is issued, no group carries any of the six group metadata fields, and every pod resolves its Application through the controller chain exactly as when the metric is served

#### Scenario: The namespace restriction is data-derived

- **WHEN** the loaded namespaces exceed what one query can carry
- **THEN** the restriction is chunked, never widened, and never rejected

#### Scenario: A failed read degrades

- **WHEN** any chunk, cluster scope or backend of the read fails with an upstream error
- **THEN** the whole application-metadata vector is discarded, including the rows of every chunk, cluster scope and backend that succeeded, one Warn naming `query=app_metadata` is logged, and the build continues as "Storage build fails closed on upstream query errors" allows for `app_metadata`, while a cancelled caller or an expired build deadline still fails the request with 499 or 504

### Requirement: Storage-graph I/O delta reaches only the change fields

`io_delta=true` SHALL add only the six change fields inside `data.metrics` of `storage-flow` edges and the six QoS workload delta reads of "QoS workload delta"; it SHALL NOT change the node and edge sets, any other attribute or field, or any other upstream query. Every delta read SHALL fail the build on error, as every storage-build query except `ALERTS` and the application-metadata read does.

#### Scenario: Topology is independent of the switch

- **WHEN** the same request is sent with `io_delta=false` and `io_delta=true` against the same upstream state
- **THEN** the two bodies hold the same node ids, edge ids, labels, `data.parent` values and attributes, and every `data.metrics` field of the first appears with the same value in the second, which differs only by the added change fields

#### Scenario: The queries it adds

- **WHEN** a request with `io_delta=true` matches at least one FlexVol
- **THEN** it issues every query the same request with `io_delta=false` issues, plus one delta query per QoS workload family per delta chunk of the same `volume` scope, to the same backends; a scope that matched no FlexVol issues no delta query

#### Scenario: A delta query failure fails the storage request

- **WHEN** a client sends `io_delta=true` and one chunk of the `qos_read_ops` delta read fails with an upstream error
- **THEN** the server returns 502 with `reason: "upstream"` and `message: "upstream query failed: qos_read_ops"`, and returns no graph body
