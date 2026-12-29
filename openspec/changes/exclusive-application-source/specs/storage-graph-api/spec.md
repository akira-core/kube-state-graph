## MODIFIED Requirements

### Requirement: One root kind per request

A `/v1/storage-graph` request SHALL carry exactly ONE root kind with at least one non-empty value: none SHALL be rejected 400 with `reason: "missing_root"`, and two or more root kinds 400 with `reason: "invalid_scope"` and a message naming the parameters. The values of the one kind SHALL be OR-combined and matched exactly and case-sensitively.

#### Scenario: Storage root finds its consumers

- **WHEN** a client sends `?az=zone-a&env=prod&aggr=aggr1` and two claims on `aggr1` are mounted by pods `shop/orders-0` and `shop/catalog-0`
- **THEN** the body contains the controller owning `aggr1`, `aggr1`, the SVMs of both claims, both PVCs, both pods and their Kubernetes nodes, and no other pod

#### Scenario: Workload root finds its storage

- **WHEN** a client sends `?az=zone-a&env=prod&pod=shop/orders-0` and that pod mounts one NetApp-backed claim on `(ontap-prod, ontap-prod-01, aggr1, svm_shop)`
- **THEN** the body contains exactly the chain `netapp/ontap-prod/ontap-prod-01 → netapp/ontap-prod/aggr/aggr1 → netapp/ontap-prod/svm/svm_shop → <pvc> → <pod> → <node>`

#### Scenario: ONTAP controller root finds the claims on the aggregates it owns

- **WHEN** a client sends `?az=zone-a&env=prod&ontap_node=ontap-prod-01`, `ontap-prod-01` owns `aggr1`, `ontap-prod-02` owns `aggr2`, and `svm_shop` holds mounted claims on both aggregates
- **THEN** the body contains `ontap-prod-01`, `aggr1`, `svm_shop`, the `aggr1` claims and their pods and Kubernetes nodes, and neither `aggr2` nor any claim on it

#### Scenario: Kubernetes node root finds the storage of its pods

- **WHEN** a client sends `?az=zone-a&env=prod&node=worker-1`, `worker-1` hosts `shop/orders-0`, which mounts a claim on `aggr1`, and `worker-2` hosts `shop/catalog-0`, which mounts a claim on `aggr2`
- **THEN** the body contains `worker-1`, `shop/orders-0`, its claim, SVM, `aggr1` and the controller owning it, and neither `shop/catalog-0` nor `aggr2`

#### Scenario: A Kubernetes node root never matches an ONTAP controller

- **WHEN** a client sends `?az=zone-a&env=prod&node=ontap-prod-01` and `ontap-prod-01` names only an ONTAP controller
- **THEN** the server returns 200 with empty `nodes` and `edges` and an empty `clusters` array

#### Scenario: A bare aggregate name roots every filer

- **WHEN** a client sends `?az=zone-a&env=prod&aggr=aggr1` and both `ontap-prod` and `ontap-lab` hold an aggregate `aggr1` with mounted claims
- **THEN** the body contains `netapp/ontap-prod/aggr/aggr1` and `netapp/ontap-lab/aggr/aggr1` with each one's complete paths

#### Scenario: Application root finds its storage across namespaces

- **WHEN** a client sends `?az=zone-a&env=prod&application=checkout`, pods `shop/orders-0` and `platform/queue-0` resolve `data.application="checkout"` and mount claims on `aggr1` and `aggr2` respectively, and pod `shop/ledger-0` resolves `data.application="ledger"` and mounts a claim on `aggr1`
- **THEN** the body contains the complete paths of the two `checkout` claims — both controllers, both aggregates, both SVMs, both PVCs, both pods and their nodes — and neither `shop/ledger-0` nor its claim

#### Scenario: Application root matches a claim's own Application

- **WHEN** a client sends `?az=zone-a&env=prod&application=billing`, claim `shop/ledger-data` carries its own instance label `billing` and is mounted by pod `shop/ledger-0`, which resolves `data.application="ledger"`
- **THEN** the claim's complete path, `shop/ledger-0` included, is retained; `shop/ledger-0` is present as part of that path and would not be drawn on its own

#### Scenario: Two root kinds are rejected

- **WHEN** a client sends `?az=zone-a&env=prod&aggr=aggr1&pod=shop/orders-0`
- **THEN** the server returns 400 with `reason: "invalid_scope"` and a message naming `aggr` and `pod`, and issues no upstream query

#### Scenario: An ONTAP cluster no longer qualifies an aggregate

- **WHEN** a client sends `?az=zone-a&env=prod&ontap_cluster=ontap-prod&aggr=aggr1`
- **THEN** the server returns 400 with `reason: "invalid_scope"`, because `ontap_cluster` and `aggr` are two root kinds

#### Scenario: A qualified aggregate roots one filer

- **WHEN** a client sends `?az=zone-a&env=prod&aggr=ontap-prod/aggr1` and both `ontap-prod` and `ontap-lab` hold an aggregate `aggr1` with mounted claims
- **THEN** the body contains `netapp/ontap-prod/aggr/aggr1` with its complete paths and does not contain `netapp/ontap-lab/aggr/aggr1` or any claim reachable only through it

#### Scenario: Bare and qualified values combine

- **WHEN** a client sends `?az=zone-a&env=prod&svm=ontap-prod/svm0&svm=svm_shop`, `svm0` exists on `ontap-prod` and `ontap-lab`, and `svm_shop` on `ontap-lab` only
- **THEN** the roots are `netapp/ontap-prod/svm/svm0` and `netapp/ontap-lab/svm/svm_shop`; `netapp/ontap-lab/svm/svm0` is not a root

#### Scenario: Malformed qualified value

- **WHEN** a client sends `?aggr=ontap-prod/` or `?aggr=/aggr1` or `?svm=a/b/c`
- **THEN** the server returns 400 with `reason: "invalid_scope"`

#### Scenario: A request with no root is rejected

- **WHEN** a client sends `?start=...&end=...&az=zone-a&env=prod` with no root parameter, or only empty root values such as `?aggr=`
- **THEN** the server returns 400 with `reason: "missing_root"` and issues no upstream query

#### Scenario: Filters combine with any root kind

- **WHEN** a client sends `?az=zone-a&env=prod&aggr=aggr1&namespace=shop&cluster=c1`
- **THEN** the request is accepted with `aggr` as its one root kind, and `namespace` and `cluster` narrow the Kubernetes side as they do for every root kind

#### Scenario: Malformed pod root

- **WHEN** a client sends `?pod=orders-0`
- **THEN** the server returns 400 with `reason: "invalid_scope"`

#### Scenario: Application root value is validated like every selector value

- **WHEN** a client sends `?application=` followed by a value of 300 bytes, or a value carrying a control character
- **THEN** the server returns 400 with `reason: "invalid_scope"`; a bare `?application=` is a no-op

#### Scenario: Claim root finds its storage and its consumers

- **WHEN** a client sends `?az=zone-a&env=prod&pvc=shop/orders-data`, the claim joins `(ontap-prod, ontap-prod-01, aggr1, svm_shop)` and is mounted by `shop/orders-0` on `worker-1`
- **THEN** the body contains exactly the chain `netapp/ontap-prod/ontap-prod-01 → netapp/ontap-prod/aggr/aggr1 → netapp/ontap-prod/svm/svm_shop → <shop/orders-data> → <shop/orders-0> → <worker-1>`, and no other claim sharing `aggr1` or `svm_shop`

#### Scenario: Volume root resolves to its claim

- **WHEN** a client sends `?az=zone-a&env=prod&pv=pvc-ab12-cd34` and claim `shop/orders-data` is bound to PersistentVolume `pvc-ab12-cd34`
- **THEN** the body is identical to the body of `?az=zone-a&env=prod&pvc=shop/orders-data`

#### Scenario: A claim root matches the claim in every cluster

- **WHEN** a client sends `?az=zone-a&env=prod&pvc=shop/data` and clusters `c1` and `c2` both hold a claim `shop/data`
- **THEN** both claims are roots and the body contains each one's path; adding `&cluster=c1` narrows it to the `c1` claim

#### Scenario: Malformed claim root

- **WHEN** a client sends `?pvc=orders-data` or `?pvc=shop/orders/data`
- **THEN** the server returns 400 with `reason: "invalid_scope"`

#### Scenario: Claim roots combine with no other root kind

- **WHEN** a client sends `?az=zone-a&env=prod&pvc=shop/orders-data&pv=pvc-ab12-cd34`
- **THEN** the server returns 400 with `reason: "invalid_scope"` and a message naming `pvc` and `pv`, and issues no upstream query

#### Scenario: Missing root

- **WHEN** a client sends `GET /v1/storage-graph?start=...&end=...&az=zone-a&env=prod`
- **THEN** the server returns 400 with `reason: "missing_root"`

#### Scenario: The accepted root kinds

- **WHEN** a request names a root
- **THEN** the endpoint accepts exactly these root kinds, each a repeatable parameter: `ontap_cluster=<name>`, `ontap_node=<name>`, `aggr=<name>` or `aggr=<ontap_cluster>/<name>`, `svm=<name>` or `svm=<ontap_cluster>/<name>`, `node=<name>`, `pod=<namespace>/<pod-name>`, `pvc=<namespace>/<claim-name>`, `pv=<name>` and `application=<name>`
- **AND** `cluster` and `namespace` are narrowing filters, not root kinds, and combine with any root kind

#### Scenario: Root values are validated like selector values

- **WHEN** a root value exceeds 253 bytes, is not valid UTF-8, or carries a control character
- **THEN** the server returns 400 with `reason: "invalid_scope"`, exactly as for a `/v1/graph` selector value

#### Scenario: Empty root values are dropped

- **WHEN** a request carries an empty root value such as a bare `?aggr=`
- **THEN** the value is dropped, is a no-op, and does not count as a root

#### Scenario: Root values are OR-combined and matched exactly

- **WHEN** a client sends `?az=zone-a&env=prod&aggr=aggr1&aggr=aggr2` and the estate also holds `AGGR1`
- **THEN** a path is retained when it touches `aggr1` or `aggr2`, and `AGGR1` is not a root

#### Scenario: An ONTAP cluster root

- **WHEN** a client roots at `ontap_cluster=<name>`
- **THEN** every controller, aggregate and SVM in that ONTAP cluster is a root

#### Scenario: An ONTAP controller root follows aggregate ownership

- **WHEN** a client roots at `ontap_node=<name>`
- **THEN** a path is retained by it when the path's aggregate is owned by that controller — the owner the `netapp-storage-graph` capability's owning-controller vote resolves — so the root reaches the aggregates the controller owns, the SVMs and claims on those aggregates, and the pods, Kubernetes nodes, Applications and namespaces below them
- **AND** it never reaches a claim on an aggregate another controller owns, even when both aggregates serve one SVM

#### Scenario: Bare and qualified aggregate and SVM roots

- **WHEN** a client roots at `aggr` or `svm`
- **THEN** a bare value is matched on EVERY ONTAP cluster the selected zones' Harvest backends return, so a name present on two filers roots both, and a qualified value roots exactly the aggregate or SVM of that name on that ONTAP cluster
- **AND** a value containing `/` is the qualified form and SHALL split on exactly one `/` into two non-empty segments, the ONTAP cluster then the name; any other value containing `/` is rejected 400 `invalid_scope`

#### Scenario: A qualified value whose name is also given bare adds nothing

- **WHEN** a client sends `?az=zone-a&env=prod&aggr=aggr1&aggr=ontap-prod/aggr1`
- **THEN** bare and qualified values are OR-combined within the one root kind, and the body equals that of `?az=zone-a&env=prod&aggr=aggr1`

#### Scenario: A Kubernetes node root matches every cluster

- **WHEN** a client roots at `node=worker-1` and clusters `c1` and `c2` of the selected estate both hold a node `worker-1`
- **THEN** both Kubernetes nodes are roots, and an ONTAP controller named `worker-1` is not

#### Scenario: Pod and claim roots name a namespace and an object

- **WHEN** a client roots at `pod=<namespace>/<pod-name>` or `pvc=<namespace>/<claim-name>`
- **THEN** a `pod` value names one pod, and a `pvc` value names one PersistentVolumeClaim, matched in every Kubernetes cluster of the selected estate
- **AND** a value without exactly one `/` separating two non-empty segments is rejected 400 `invalid_scope`

#### Scenario: A volume root roots the claims bound to it

- **WHEN** a client roots at `pv=<name>`
- **THEN** the value is the PersistentVolume's bare (cluster-scoped) name, matched in every Kubernetes cluster of the selected estate, and roots the claim(s) whose `kube_persistentvolumeclaim_info` series names it as `volumename`
- **AND** a PersistentVolume bound to no claim roots nothing

#### Scenario: An Application root matches pods and claims

- **WHEN** a client roots at `application=<name>`
- **THEN** the value is matched in the form `data.application` carries it (under the label source the instance label's value, under the annotation source the segment of the tracking-id before the first `:`), and a path is retained when its **pod or its claim** carries that Application — the claim's own value in the selected source or the Application it inherited from a mounting pod, exactly as the body reports it
- **AND** a value containing `:` can name no Application and matches nothing

### Requirement: The tracked claims expand to both ends of the chain

From the tracked claim set, the build SHALL read everything the body draws for those claims, restricted by reference, with four **completions** that keep each reader's whole-population rules intact. The body SHALL be **byte-identical** to the body an unrestricted read of the same zone produces under the same projection, for every root kind.

#### Scenario: A clone on a lexically-smaller aggregate keeps its pick

- **WHEN** a claim's derived token matches FlexVol `trident_pvc_x` on `aggr09` and a clone `snap_trident_pvc_x` on `aggr00`, and the request roots at `aggr=aggr09`
- **THEN** candidate completion loads both series, the aggregate pick resolves to `aggr00` exactly as an unrestricted read resolves it, the claim is not retained by the `aggr09` root, and the body is byte-identical to the unrestricted body

#### Scenario: A cross-filer FlexVol-name collision keeps its pick

- **WHEN** one FlexVol name exists on `ontap-prod` and on `ontap-lab`, the claim's token matches both, and the request is `?pod=` on a pod mounting that claim
- **THEN** candidate completion loads both series, the pick resolves to the lexically-smallest `(ontap-cluster, aggr)` exactly as an unrestricted read resolves it, and the body is byte-identical to the unrestricted body

#### Scenario: Takeover ownership survives a tracked read

- **WHEN** a request reaches a claim on `aggr09`, whose volume-label series disagree on the owning `node` because a takeover happened inside the window
- **THEN** owner completion loads every `aggr09` series, the vote resolves to the lexically-smallest non-empty `node` exactly as an unrestricted read resolves it, and the `node-aggr` tier names that controller

#### Scenario: Owner completion under an SVM root

- **WHEN** a client roots at `svm=svm_shop`, the `svm_shop` volumes on `aggr09` all name controller `ontap-prod-02`, and another SVM's volume on `aggr09` names `ontap-prod-01`
- **THEN** owner completion loads every `aggr09` series, the vote resolves to `ontap-prod-01`, and the `node-aggr` tier names that controller

#### Scenario: A shared claim keeps its split across nodes

- **WHEN** a client sends `?az=zone-a&env=prod&node=worker-1` and the RWX claim `shop/shared-data` is mounted by `orders-0` on `worker-1` and by `report-0` and `report-1` on `worker-2`
- **THEN** the claim-binding read by `(namespace, claim)` loads all three mounters, the body retains only the `orders-0` path, its `pvc-pod` edge carries one third of the claim's figures with `labels.attribution="split"`, and the body is byte-identical to the unrestricted body

#### Scenario: The QoS scope follows the tracked claims

- **WHEN** a build's tracked claims match 60 FlexVols, against 1200 an unrestricted build would match
- **THEN** the QoS workload queries restrict `volume` to those 60 names, and every I/O measurement on a retained path is identical to the unrestricted build's

#### Scenario: A large tracked set is chunked, never read across the zone

- **WHEN** a client roots at `ontap_cluster=` on a filer whose candidates would take many more claim-info queries than the concurrency bound
- **THEN** `kube_persistentvolumeclaim_info` is issued in as many chunks as the byte budget requires, merged in chunk order, and no query without a `volumename` restriction is issued

#### Scenario: An empty tracked set issues no expansion

- **WHEN** a client sends `?az=zone-a&env=prod&aggr=aggr1` and no candidate names a claim
- **THEN** no claim-binding, pod, Kubernetes-node, controller, QoS or fixed-policy query is issued, and the body contains `aggr1` and its owning controller only

#### Scenario: A failed chunk of any read fails the build

- **WHEN** one chunk of a root, candidate-completion, owner-completion or claim-side read fails with an upstream error while every other query succeeds
- **THEN** the build returns an error, the request is mapped as an upstream failure naming that family, the failure is counted on `kube_state_graph_upstream_query_failures_total`, and no body is returned

#### Scenario: The claim side is read by namespace and claim

- **WHEN** the tracked claim set is non-empty
- **THEN** `kube_persistentvolumeclaim_info` (when the root's reads did not already return the claim), the claim's Application family of the selected source (`kube_persistentvolumeclaim_labels` under the label source, `kube_persistentvolumeclaim_annotations` under the annotation source), the two kubelet volume-stats families and the claim-binding family are each restricted to the tracked `(namespace, claim)` pairs — grouped across namespaces, one query per chunk carrying the chunk's namespaces as an alternation on `namespace` and its tracked claim names as an alternation on `persistentvolumeclaim` — so a claim name is never read outside the namespaces that track it
- **AND** rows are kept only when their `(az, env, cluster, namespace, claim)` names a tracked claim, so a cross pair the two alternations admit — a tracked name in a namespace that tracks another claim — and a same-named claim of another cluster are discarded before any later read's restriction is computed from them, and still counted in the family's tally

#### Scenario: Claims in many namespaces share one query

- **WHEN** the tracked claims are `shop/orders-data` and `platform/redis-data`
- **THEN** each claim-keyed family is issued as one query restricted to `namespace=~"platform|shop"` and `persistentvolumeclaim=~"orders-data|redis-data"` beside the request matchers, not one query per namespace
- **AND** a node root whose 40 mounting pods live in 40 namespaces issues each claim-keyed family once, where a per-namespace read issued it 40 times, and the body is byte-identical

#### Scenario: Mounter completion loads every mounting pod

- **WHEN** the claim-binding read by `(namespace, claim)` names the pods mounting a tracked claim
- **THEN** EVERY such pod is loaded, because a shared claim's `pvc-pod` weight is split over the mounters present in the built graph and a claim with no Application of its own inherits the Application of its mounters, so a mounter left unloaded would change both

#### Scenario: The workload side follows the mounters

- **WHEN** the mounters are known
- **THEN** their pods, their Kubernetes nodes and their controllers are read as "Storage build reads every family by reference" defines

#### Scenario: Candidate completion reads every FlexVol a claim can match

- **WHEN** the tracked claims are known
- **THEN** `volume_labels` is read restricted on `volume` to the derived tokens of every tracked claim, rendered as the suffix comparison `.*<token>`, so each claim's aggregate and SVM picks run over its WHOLE candidate set — a clone or a same-named FlexVol on another filer included
- **AND** its rows do not add claims to the tracked set

#### Scenario: Owner completion reads every touched aggregate whole

- **WHEN** any volume-label row of the build names an `(ONTAP cluster, aggregate)` pair
- **THEN** that aggregate is read whole, except an aggregate a read of the build already covered whole, so the owning-controller vote runs over every row of every aggregate the body can draw
- **AND** under an `svm` root this includes the aggregates candidate completion alone named, because the aggregate and SVM picks are separate and a claim retained through its SVM can land on such an aggregate
- **AND** its rows do not add claims

#### Scenario: The storage side is read last

- **WHEN** the volume-label reads are complete
- **THEN** the aggregate and controller gauge families, the QoS workload families and the fixed-policy families are read as "Storage build reads every family by reference" defines

#### Scenario: Volume-label reads are merged before the parse

- **WHEN** a build issued several volume-label reads
- **THEN** they are merged, de-duplicated by label set, before the parse, and every downstream consumer — the aggregate, SVM and owner picks, the inventory and the QoS `volume` scope — runs over the merged result

#### Scenario: The one permitted divergence from an unrestricted read

- **WHEN** an aggregate or controller is named by the volume-label family alone, with no gauge series of its own, outside what the build reached
- **THEN** that entity is not materialised, which can change whether an alert without a `cluster` label matches a unique entity; this is the only permitted divergence from the unrestricted body, and the stock Harvest templates name every one

#### Scenario: Data-derived scopes are chunked, never widened

- **WHEN** a scope derived from upstream data — tracked claims, mounters, touched aggregates, controllers, tokens — is read
- **THEN** it is chunked under the shared byte budget, issued with bounded concurrency and merged in chunk order however large it is, and it is NEVER replaced by a read across the zone
- **AND** an empty tracked set issues no claim-side, workload-side or storage-side query beyond the root's own reads

#### Scenario: Join coverage counts over the tracked claims

- **WHEN** the build reports the join-coverage signal of the `netapp-storage-graph` capability
- **THEN** it counts over the tracked claims exactly as `/v1/graph` counts over its loaded claims

### Requirement: Storage build reads every family by reference

The storage build SHALL NOT issue `kube_pod_container_info`, `kube_service_info`, `kube_endpointslice_endpoints`, `kube_endpointslice_labels`, `kube_service_labels` or `kube_service_annotations`. Of the controller and claim Application families it SHALL issue those of the selected source alone. It SHALL read `ALERTS` under the request-scoped matchers alone, and every other family **by reference**: restricted to the object names the request's root or the reads before it actually carry.

#### Scenario: Skipped families never reach the upstream

- **WHEN** the upstream rejects every `kube_pod_container_info` query with a series-limit error and a client sends any valid `/v1/storage-graph` request
- **THEN** the storage build issues no `kube_pod_container_info`, `kube_service_info`, `kube_endpointslice_endpoints`, `kube_endpointslice_labels`, `kube_service_labels` or `kube_service_annotations` query, `kube_state_graph_upstream_query_failures_total` does not move, and the request returns 200

#### Scenario: Only the selected source is queried

- **WHEN** a client sends the same `/v1/storage-graph` request, of any root kind, to a server under the label source and to one under the annotation source
- **THEN** the first issues no `kube_*_annotations` query, and the second issues no `kube_*_labels` query for an Application

#### Scenario: Only ALERTS is read across the zone

- **WHEN** a client sends `?az=zone-a&env=prod&pod=shop/orders-0`
- **THEN** every issued query except `ALERTS` carries a restriction on its family's identity label beyond the request-scoped matchers its family carries (`<az-key>="zone-a",<env-key>="prod"` on a kube-state-metrics or kubelet family, none on a Harvest family), and `ALERTS` carries the request-scoped matchers alone

#### Scenario: Harvest gauges are read for the reached components only

- **WHEN** a client sends `?az=zone-a&env=prod&pod=shop/orders-0`, the pod's claim resolves to `aggr1` on `ontap-prod`, owned by `ontap-prod-01`, in SVM `svm_shop`, and the filer holds 200 aggregates
- **THEN** the aggregate gauge queries carry `cluster="ontap-prod"` and `aggr=~"aggr1"`, the controller queries carry `cluster="ontap-prod"` and `node=~"ontap-prod-01"`, the fixed-policy queries carry `cluster="ontap-prod"` and `svm=~"svm_shop"`, and no other aggregate's or controller's series is fetched

#### Scenario: A rooted aggregate with no claim is still drawn

- **WHEN** a client sends `?az=zone-a&env=prod&aggr=aggr00`, no volume on `aggr00` matches any claim, and the aggregate and controller families name `aggr00` and its owner
- **THEN** the aggregate gauges are read for `aggr00` by name, the controller families for its owner, and the body contains `aggr00` with its health and usage attributes and its owning controller, and no path through them

#### Scenario: Cross-namespace name collision is harmless

- **WHEN** claim-binding series name `shop/web-0` and the estate also holds a claimless `platform/web-0`
- **THEN** the pod read carries `namespace="shop",pod="web-0"`, `platform/web-0` is never fetched, and the body is byte-identical to the body an unrestricted pod read would produce

#### Scenario: Pods are read in one grouped query, not one per namespace

- **WHEN** the pods to read are `shop/orders-0`, `shop/web-0` and `platform/orders-0`
- **THEN** `kube_pod_info` and `kube_pod_owner` are each issued as one query `{namespace=~"platform|shop",pod=~"orders-0|web-0"}` beside the request matchers, not one query per namespace
- **AND** a returned `platform/web-0` row — a cross pair the two independent alternations admit — is discarded before the node, controller or claim reads are scoped from the result, and is still counted in the family's tally

#### Scenario: A same-named pod in another namespace never widens the node or controller read

- **WHEN** a client sends `?az=zone-a&env=prod&pod=shop/postgres-0` and `platform/postgres-0`, owned by StatefulSet `pg-other`, runs on `worker-9`
- **THEN** no `kube_pod_info` or `kube_pod_owner` query admits `platform/postgres-0`, no Kubernetes-node query names `worker-9`, and no controller query names `pg-other`

#### Scenario: A pod chunk failure fails the build

- **WHEN** the pod restriction is split into three chunks and the second `kube_pod_info` chunk fails with an upstream error
- **THEN** the build returns an error and the request is mapped as an upstream failure, exactly as an unrestricted `kube_pod_info` failure is

#### Scenario: Controller read is restricted to the loaded pods' owners

- **WHEN** the loaded pods are owned by StatefulSet `orders` and by ReplicaSet `web-7d9f` (whose `kube_replicaset_owner` series names Deployment `web`), while the estate holds thousands of other controllers
- **THEN** under the label source `kube_statefulset_labels` restricts `statefulset` to `{orders}`, `kube_replicaset_owner` and `kube_replicaset_labels` restrict `replicaset` to `{web-7d9f}`, `kube_deployment_labels` restricts `deployment` to `{web}` and is issued only after the ReplicaSet read returned, every one of those queries also carries its fixed selector and the request's matchers, no `kube_job_owner`, `kube_job_labels`, `kube_daemonset_labels` or `kube_cronjob_labels` query is issued, and the body is byte-identical to the body an unrestricted read would produce
- **AND** under the annotation source the same restrictions apply to the annotation family of each of those kinds, in the place of its label family

#### Scenario: Accumulated Job history does not reach the storage build

- **WHEN** the upstream's index for the day holds 300000 `kube_job_owner{owner_kind="CronJob",owner_is_controller="true"}` series, more than its series limit, and the loaded pods are owned by Jobs `backup-28901` and `backup-28902`
- **THEN** `kube_job_owner` is issued restricted to `job_name=~"backup-28901|backup-28902"` alongside its fixed selector, returns two series, and the request returns 200 with each pod's Application resolved through its CronJob exactly as `/v1/graph` resolves it

#### Scenario: Job-owned mounting pod resolves its CronJob Application through two stages

- **WHEN** a loaded pod is owned by Job `nightly-28901`, that Job carries no instance label of its own, `kube_job_owner` names CronJob `nightly` as its controller, and `kube_cronjob_labels{cronjob="nightly"}` carries the instance label `reports`
- **THEN** the first stage issues `kube_job_owner` and `kube_job_labels` restricted to `{nightly-28901}`, the second stage issues `kube_cronjob_labels` restricted to `{nightly}` only after the first returned, and the pod carries `data.application="reports"` with `data.owner={kind:"Job", name:"nightly-28901"}` unchanged

#### Scenario: A kind no loaded pod is owned by issues no query

- **WHEN** every loaded pod is owned by a StatefulSet
- **THEN** no `kube_replicaset_owner` or `kube_job_owner` query and no Deployment, DaemonSet, ReplicaSet, Job or CronJob Application query of the selected source is issued and the per-family tally carries none of them

#### Scenario: A required controller chunk failure fails the build

- **WHEN** the ReplicaSet restriction is split into two chunks and the second `kube_replicaset_owner` chunk fails with an upstream error
- **THEN** the build returns an error and the request is mapped as an upstream failure, exactly as an unrestricted `kube_replicaset_owner` failure is

#### Scenario: Node read is restricted to the loaded pods' nodes and node roots

- **WHEN** a client sends `?az=zone-a&env=prod&node=n9`, the pods on `n9` mount a claim also mounted by a pod on `n1`, and the estate holds 5000 nodes
- **THEN** every issued `kube_node_info`, `kube_node_status_addresses`, `kube_node_labels` and `kube_node_status_condition` query restricts `node` to exactly `{n1, n9}` alongside its fixed selector and the request's matchers, no series for any other node is fetched, and the body is byte-identical to the body an unrestricted node read would produce

#### Scenario: Kubernetes node root with no mounting pod is still drawn

- **WHEN** a client sends `?az=zone-a&env=prod&node=n9`, no pod on `n9` mounts a claim, and `kube_node_info` names Kubernetes node `n9`
- **THEN** the four node families are issued restricted to `{n9}`, no claim-side or controller query is issued, and the body contains the node `n9` with its ordinary attributes and no edges

#### Scenario: Controller scope cross-namespace collision is harmless

- **WHEN** a loaded pod in `shop` is owned by StatefulSet `db` and the estate also holds StatefulSet `platform/db` carrying a different instance label
- **THEN** `kube_statefulset_labels{statefulset="db"}` may return both series, the pod resolves the `shop/db` Application only, and the body is byte-identical to the body an unrestricted read would produce

#### Scenario: A label chunk failure of the by-reference read fails the build

- **WHEN** under the label source one `kube_job_labels` or `kube_replicaset_labels` chunk fails with an upstream error while every other query succeeds
- **THEN** the build returns an error, the request is mapped as an upstream failure naming that family, and no body is returned

#### Scenario: An annotation chunk failure fails the build

- **WHEN** under the annotation source one `kube_job_annotations` or `kube_replicaset_annotations` chunk fails with an upstream error while every other query succeeds
- **THEN** the build returns an error, the request is mapped as an upstream failure naming that family, and no body is returned

#### Scenario: The body carries nothing the skipped families feed

- **WHEN** any storage-graph body is inspected
- **THEN** it carries no `service` or `external` node, no `service-selects-pod` edge and no `containers` attribute
- **AND** `ALERTS` is the only family the build reads across the requested zone

#### Scenario: A by-reference restriction composes with the existing selectors

- **WHEN** a family is read by reference
- **THEN** the restriction is a sorted, de-duplicated, anchored alternation on the family's own identity label, **composed with** the family's fixed, request-invariant selector where it has one and with the request-scoped matchers the family already carries — never replacing either

#### Scenario: Pair-keyed families are read one query per ONTAP cluster

- **WHEN** a family is keyed by an `(ONTAP cluster, name)` pair
- **THEN** it is issued one query per ONTAP cluster, with that cluster as an equality and its names as the alternation, so no row outside the key set is read

#### Scenario: Restrictions are chunked under one shared byte budget

- **WHEN** a restriction is rendered
- **THEN** it is chunked deterministically under one byte budget shared by every data-derived alternation, one query per chunk per family, results merged in chunk order, each chunk issued under the bare family name for self-metrics and span dimensions
- **AND** a single value is always issued, even when it alone exceeds the budget

#### Scenario: A literal alternation holds at most 100 values

- **WHEN** a restriction renders its values as a literal alternation — every by-reference read, both alternations of the grouped pod and claim reads (each counted on its own distinct values), the pair-keyed Harvest reads and the root-derived reads on their identity label
- **THEN** no chunk carries more than 100 values in that alternation, whatever the byte budget admits, so the upstream resolves it by exact value lookup rather than by evaluating a regex against every value of the label
- **AND** the bound holds when the byte budget is unset or non-positive, and the split stays a pure function of the value set, so the body is byte-identical to the one an unbounded split produces
- **AND** a `pod` root's seed is split by `(namespace, name)` pair, so both alternations of every seed chunk are split by value count and hold at most 100 distinct values

#### Scenario: A pod root's namespace side is bounded by the root cap

- **WHEN** a `pod` root set's `(namespace, name)` pairs, chunked under the seed's byte budget (less the request matchers) and the alternation value bound counted separately for namespaces and names, take more chunks than the root cap
- **THEN** the request is rejected 400 with `reason: "invalid_scope"` before any upstream query, even when the pod NAMES alone fit the cap — one name paired with more than the cap's chunk count times 100 namespaces is such a set
- **AND** the chunks counted are the chunks issued: the seed renders one query per pair chunk, so a root set the cap accepts never renders an alternation past 100 values or the byte budget

#### Scenario: A pod root set is bounded by its pair count

- **WHEN** a `pod` root set holds more than 1600 distinct `(namespace, name)` pairs (the root chunk cap times 100), even when its pairs fit the chunk cap because they form a cross product of few namespaces and few names
- **THEN** the request is rejected 400 with `reason: "invalid_scope"` before any upstream query, on both `/v1/storage-graph` and `/v1/k8s-graph`
- **AND** a 40 x 40 cross product (1600 pairs) is accepted and seeded as one chunk

#### Scenario: A suffix-token alternation is chunked by bytes alone

- **WHEN** the restricted `volume_labels` read renders FlexVol tokens as suffix branches (`.*<token>`)
- **THEN** it is chunked under the byte budget alone and is NOT split by value count, because the upstream resolves a `.*`-prefixed alternation by regex at any count and a further split would only multiply that evaluation

#### Scenario: An empty scope is neither issued nor tallied

- **WHEN** a by-reference family's scope is empty
- **THEN** it is not issued and is absent from the build's per-family series tally
- **AND** an issued family's tally entry is the total count of series its restrictions matched across every read of the build, except the end-minus-start reads of an `io_delta=true` build ("QoS workload delta" of the `netapp-storage-graph` capability), which are never tallied: a QoS workload family's entry counts its measurement read alone and does not move with `io_delta`

#### Scenario: Chunk errors and cancellation

- **WHEN** a chunk of a by-reference family fails, or the caller cancels the request
- **THEN** the chunk error fails the build, as "Storage build fails closed on upstream query errors" requires, and caller-originated cancellation fails the request whatever the family

#### Scenario: Pods are read by namespace and name

- **WHEN** the build reads pods
- **THEN** `kube_pod_info` and `kube_pod_owner` are restricted to the `(namespace, pod)` pairs of the mounters of the tracked claims, the `pod` roots, the pods a `node` root placed on a root node, and the pods an `application` root recovered — grouped across namespaces, one query per chunk carrying the chunk's namespaces as one alternation and its pod names as another, chunked under the shared byte budget so that neither alternation holds more than 100 distinct values — because a pod is identified by its namespace and name, never by its name alone
- **AND** a row whose `(namespace, pod)` is outside the set — a cross pair the independent alternations admit — is discarded before the next waves are scoped from what this read returns, so a same-named pod in another namespace never reaches the node, controller or claim reads and never reaches the body

#### Scenario: Every read of known pods is pair-keyed

- **WHEN** the build reads a family for pods it already knows
- **THEN** the same `(namespace, pod)` keying applies: to the `node` root's incarnation completion and claim-binding read, and to the `application` root's claim-binding read

#### Scenario: Claimless root pods are still materialised

- **WHEN** a `pod` root mounts no claim, or a recovered pod resolves a root Application
- **THEN** the pod is still materialised

#### Scenario: Kubernetes nodes are read for the loaded pods and node roots

- **WHEN** the build reads Kubernetes nodes
- **THEN** `kube_node_info`, `kube_node_status_addresses`, `kube_node_labels` and `kube_node_status_condition` are restricted on `node` to the nodes of the loaded pods and the `node` roots
- **AND** an unscheduled pod contributes no name

#### Scenario: First controller stage reads the pods' direct owners

- **WHEN** the build reads the controller families for the loaded pods
- **THEN** the controller families (two owner and the six controller Application families of the selected source) are read in two stages, each restricted to the owner names the loaded pods carry
- **AND** the first stage groups, from every loaded `kube_pod_owner` series with `owner_is_controller="true"` and a non-empty `owner_name`, the names by `owner_kind`, and issues, under the label source, `kube_replicaset_owner` and `kube_replicaset_labels` on `replicaset` for the `ReplicaSet` names, `kube_job_owner` and `kube_job_labels` on `job_name` for the `Job` names, `kube_statefulset_labels` on `statefulset` for the `StatefulSet` names, and `kube_daemonset_labels` on `daemonset` for the `DaemonSet` names
- **AND** under the annotation source each kind's `kube_*_annotations` family is issued in the place of its label family, with the same restriction

#### Scenario: Second controller stage reads the owners' owners

- **WHEN** the first controller stage has returned
- **THEN** the second stage, waiting on the first alone, issues `kube_deployment_labels` (`kube_deployment_annotations` under the annotation source) on `deployment` for the union of the pods' direct `Deployment` owner names and the `owner_name` of every loaded `kube_replicaset_owner` series naming a `Deployment` owner
- **AND** `kube_cronjob_labels` (`kube_cronjob_annotations` under the annotation source) on `cronjob` for the union of the pods' direct `CronJob` owner names and the `owner_name` of every loaded `kube_job_owner` series

#### Scenario: Unpopulated controller scopes issue nothing

- **WHEN** no loaded pod is owned by a kind, a second-stage name set no first-stage series populated is empty, or an owner kind is one the reader resolves no Application for
- **THEN** the kind and the empty second-stage set issue no query, and the unresolved owner kind contributes no name

#### Scenario: Harvest aggregate gauges are read for the reached aggregates

- **WHEN** the build reads `aggr_new_status`, `aggr_space_used` and `aggr_space_total`
- **THEN** they are restricted to the `(ONTAP cluster, aggregate)` pairs the build's volume-label rows name, plus the aggregates an `aggr` root names (by name for a bare value, by `(ONTAP cluster, aggregate)` pair — one query per ONTAP cluster — for a qualified one) or an `ontap_cluster` root holds (by cluster)

#### Scenario: Harvest controller families are read for the reached controllers

- **WHEN** the build reads `node_new_status`, `node_labels`, `node_cpu_busy`, `node_total_ops`, `node_total_latency` and `node_total_data`
- **THEN** they are restricted to the `(ONTAP cluster, controller)` pairs the build's volume-label rows and aggregate gauge rows name, plus an `ontap_node` root (by name) or an `ontap_cluster` root (by cluster)

#### Scenario: Fixed-policy families are keyed on the tracked claims' SVMs

- **WHEN** the build reads the two `qos_policy_fixed_max_throughput_*` families
- **THEN** they are restricted to the `(ONTAP cluster, SVM)` pairs of the tracked claims, which — unlike keying on the policy group — lets them run beside the QoS workload read instead of after it

#### Scenario: QoS workload families follow the scoped read

- **WHEN** the build reads the six QoS workload families
- **THEN** they are restricted as the `netapp-storage-graph` capability's "Scoped and batched QoS workload read" defines

#### Scenario: Readers consult families only inside their restriction

- **WHEN** a reader consults a by-reference family
- **THEN** it does so only at keys inside that family's restriction — a node family at the node of a loaded pod or a root; an owner or controller Application family at a loaded pod's owner chain; an aggregate gauge at an aggregate the volume-label rows or a root name; a controller family at an aggregate's owner or a root; a fixed-policy series at a tracked claim's SVM — so the body is byte-identical to the body an unrestricted read would produce

#### Scenario: A same-named object admitted elsewhere leaves the body unchanged

- **WHEN** a restriction admits a same-named object elsewhere inside the request's selectors, since names are unique within a namespace, a cluster or an ONTAP cluster only
- **THEN** that series is keyed under its own cluster, is consulted by no loaded object, and leaves the body unchanged

### Requirement: Application roots are tracked through their controllers and claims

When a `/v1/storage-graph` request's root kind is `application`, the build SHALL track two sets: the pods a three-stage recovery attributes to the root Applications, and the claims carrying a root Application of their own. It SHALL read the controller and claim Application families of the selected source alone. The recovery SHALL be a **candidate generator, never a judge**.

#### Scenario: A Deployment-managed stateless pod is recovered and drawn

- **WHEN** a client sends `?az=zone-a&env=prod&application=checkout`, Deployment `shop/web` carries the instance label `checkout`, `kube_replicaset_owner` names ReplicaSet `web-7d9f` as owned by Deployment `web`, `kube_pod_owner` names pod `web-7d9f-abc` as controlled by that ReplicaSet, and the pod mounts no claim
- **THEN** stage 1 issues the six controller-label families each with a matcher on `label_app_kubernetes_io_instance` admitting exactly `checkout`, alongside `label_app_kubernetes_io_instance!=""` and `<az-key>="zone-a",<env-key>="prod"`; stage 2 issues `kube_replicaset_owner` restricted to `owner_kind="Deployment"` and `owner_name` in `{web}` and no `kube_job_owner`; stage 3 issues `kube_pod_owner` restricted to `owner_is_controller="true"`, `owner_kind="ReplicaSet"` and `owner_name` in `{web-7d9f}`; the pod read restricts `pod` to `{web-7d9f-abc}` plus every mounter of a tracked claim; and the body contains `web-7d9f-abc` with `data.application="checkout"`, its compound parents, and no edge

#### Scenario: A CronJob-managed pod is recovered through the reverse Job hop

- **WHEN** a client sends `?application=reports`, CronJob `batch/nightly` carries the instance label `reports`, `kube_job_owner` names Job `nightly-28901` as controlled by it, and `kube_pod_owner` names pod `nightly-28901-x` as controlled by that Job
- **THEN** stage 2 issues `kube_job_owner` with `owner_kind="CronJob",owner_is_controller="true"` and `owner_name` in `{nightly}`, stage 3 issues `kube_pod_owner` for kind `Job` with `owner_name` in `{nightly-28901}`, and the body contains `nightly-28901-x` with `data.application="reports"` and `data.owner={kind:"Job", name:"nightly-28901"}`

#### Scenario: An over-admitted pod is loaded and dropped

- **WHEN** a client sends `?application=beta`, and StatefulSet `shop/db` carries two instance labels in the window, `alpha` and `beta`
- **THEN** stage 1 admits `db`, its pods are read, each resolves `data.application="alpha"` (the lexically-smallest value), none is a root, and the body is byte-identical to the body of the same request against an estate where `db` carries only `alpha`
- **AND** under the annotation source the same holds of two tracking-ids `alpha:apps/StatefulSet:shop/db` and `beta:apps/StatefulSet:shop/db`

#### Scenario: An over-admitted claim is tracked and dropped

- **WHEN** a client sends `?application=beta`, claim `shop/data` carries two instance labels in the window, `alpha` and `beta`, and its only mounter resolves `ledger`
- **THEN** the claim is tracked, resolves `data.application="alpha"`, retains no path, and the body is byte-identical to the body of the same request against an estate where `shop/data` carries only `alpha`

#### Scenario: No controller or claim carries the Application

- **WHEN** a client sends `?application=typo`, and no controller or claim series of the selected source in the selected estate names `typo`
- **THEN** stage 1 and the recovery's claim read issue their queries, no stage-2, stage-3, claim-binding or pod query is issued, and the body is empty

#### Scenario: Only the recovered pods' bindings are read

- **WHEN** a client sends `?application=checkout`, the recovery returns `orders-0`, and the estate also holds pods `catalog-0` (claim `catalog-data`, with no Application of its own, mounted by nobody else) and `ledger-0` (claim `ledger-data`, with its own instance label `billing`)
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

#### Scenario: A claim labelled with the Application is tracked without its pods

- **WHEN** a client sends `?application=billing`, claim `shop/ledger-data` carries the instance label `billing`, and its only mounter `shop/ledger-0` resolves `ledger`
- **THEN** the recovery's `kube_persistentvolumeclaim_labels` read tracks `shop/ledger-data`, mounter completion loads `shop/ledger-0`, and the claim's complete path is retained

#### Scenario: A claim annotated with the Application is tracked without its pods

- **WHEN** under the annotation source a client sends `?application=billing`, claim `shop/ledger-data` carries tracking-id `billing:…`, and its only mounter `shop/ledger-0` resolves `ledger`
- **THEN** the recovery's `kube_persistentvolumeclaim_annotations` read tracks `shop/ledger-data`, mounter completion loads `shop/ledger-0`, and the claim's complete path is retained

#### Scenario: A required stage failure fails the build

- **WHEN** a stage-3 `kube_pod_owner` chunk fails with an upstream error
- **THEN** the build returns an error and the request is mapped as an upstream failure, exactly as an unrestricted `kube_pod_owner` failure is

#### Scenario: An over-large Application set is rejected

- **WHEN** a client sends thousands of `application=` values, enough that a stage-1 family's restriction would take more queries than the maximum
- **THEN** the server returns 400 with `reason: "invalid_scope"`, no upstream query is issued, and no family is read across the zone in its place

#### Scenario: The namespace filter narrows the recovery

- **WHEN** a client sends `?application=checkout&namespace=shop` and `checkout` owns controllers in `shop` and `platform`
- **THEN** every stage-1, stage-2 and stage-3 query and the recovery's claim query carry `namespace="shop"`, only the `shop` pods and claims are tracked, and the body holds no `platform` pod

#### Scenario: A request with another root kind issues no recovery

- **WHEN** a client sends `?az=zone-a&env=prod&aggr=aggr1`
- **THEN** no query restricted to an Application, by `label_app_kubernetes_io_instance` or `annotation_argocd_argoproj_io_tracking_id`, or on `owner_name` is issued

#### Scenario: The recovery is tallied under the family name

- **WHEN** a client sends `?application=checkout`, stage 1 returns two `kube_deployment_labels` series, and the by-reference controller read later returns three for the loaded pods' Deployments
- **THEN** the per-family tally carries `kube_deployment_labels` with `5`, and a family only the recovery issued is present with the count of series its restriction matched

#### Scenario: A stage-1 annotation chunk failure fails the build

- **WHEN** under the annotation source a stage-1 `kube_job_annotations` chunk fails with an upstream error while every other query succeeds
- **THEN** the build returns an error, the request is mapped as an upstream failure naming `kube_job_annotations`, and no body is returned

#### Scenario: The two tracked sets and their sources

- **WHEN** the root kind is `application`
- **THEN** the first set is fed by one candidate source: the pods owned by a controller for which a series of the selected source names one of the root Applications, recovered in three stages
- **AND** the second set is the claims carrying a root Application of their own, read from `kube_persistentvolumeclaim_labels` (`kube_persistentvolumeclaim_annotations` under the annotation source) restricted to the root values exactly as stage 1 restricts the controller families

#### Scenario: Recovered pods' bindings name the tracked claims

- **WHEN** the recovered pods are known
- **THEN** the claim-binding family is read restricted to their `(namespace, pod)` pairs — the namespace the recovering `kube_pod_owner` row carries, grouped across namespaces as every read of known pods is — keeping only rows whose `(cluster, namespace, pod)` is a recovered pod, so a same-named pod elsewhere contributes no claim
- **AND** the claims those rows bind, together with the claims carrying a root Application of their own, form the tracked claim set of "Every root kind is tracked from its own tier to its claims", and every mounter of a tracked claim is then loaded by the mounter completion of "The tracked claims expand to both ends of the chain"

#### Scenario: The forward resolution alone decides a root

- **WHEN** a pod is recovered
- **THEN** it is read exactly like any other scoped pod, its Application is resolved by the same controller rules every pod's is, and whether it is a root is decided solely by the projection over that resolved value
- **AND** a recovered pod whose resolved Application is not a root value — a controller whose lexically-smallest value in the window names a different Application, or a Job that carries a different Application than its CronJob — is loaded and then dropped, so the body is a pure function of the forward resolution and never of the recovery

#### Scenario: The stages are gated in order

- **WHEN** the recovery runs
- **THEN** it runs in three stages, each waiting on the previous alone, and stage 1 is derived from the request, so nothing precedes it

#### Scenario: Stage 1 reads controllers by instance label

- **WHEN** stage 1 runs under the label source
- **THEN** each of the six controller-label families (`kube_deployment_labels`, `kube_statefulset_labels`, `kube_daemonset_labels`, `kube_replicaset_labels`, `kube_job_labels`, `kube_cronjob_labels`) is issued restricted on `label_app_kubernetes_io_instance` to exactly the root values, composed with the family's fixed selector and the request-scoped matchers — never replacing either
- **AND** root values are sorted, de-duplicated and escaped, so a value carrying a regex metacharacter matches itself and nothing else
- **AND** the stage yields one name set per kind from each family's identity label (`deployment`, `statefulset`, `daemonset`, `replicaset`, `job_name`, `cronjob`)

#### Scenario: Stage 1 reads controllers by tracking-id

- **WHEN** stage 1 runs under the annotation source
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
- **AND** a chunk error on any recovery family — the six controller families and the claim family of the selected source, `kube_replicaset_owner`, `kube_job_owner` and `kube_pod_owner` — fails the build, as "Storage build fails closed on upstream query errors" requires, and caller-originated cancellation fails the request whatever the family

#### Scenario: Only request-derived reads are bounded

- **WHEN** stage 1 or the recovery's claim read, counted by the split of the tracking-id restriction under either source, would take more than the fixed maximum number of queries
- **THEN** the request is rejected 400 with `reason: "invalid_scope"` before any upstream query is issued, as "Every root kind is tracked from its own tier to its claims" requires of every root set
- **AND** stages 2 and 3, derived from upstream data, are not bounded
- **AND** no other bound applies to an `application=` root set: a root set whose count is within the maximum is admitted
- **AND** which root sets are rejected does not depend on the selected source, and a label restriction never takes more queries than were counted

#### Scenario: Recovery series are tallied with the by-reference read

- **WHEN** a recovery stage returns series
- **THEN** they are counted under the family's name in the build's per-family tally, added to what the by-reference read of the same family contributes

#### Scenario: The tracked set is output-preserving

- **WHEN** the projection retains a path for an `application` root
- **THEN** a pod can be a root only if it resolves a root Application, and every such pod is recovered
- **AND** a path is retained only through a pod hit, whose pod is recovered and whose claims are therefore tracked, or through a claim hit, where the claim carries the Application itself (and the recovery's claim read names it) or inherits the Application from a mounter that is recovered

#### Scenario: An empty stage yields nothing downstream

- **WHEN** a stage returns no series
- **THEN** nothing downstream of it is issued on its account, and when no controller and no claim carries a root Application, no binding, pod or later query is issued

#### Scenario: Label and annotation name different Applications

- **WHEN** under the label source Deployment `shop/web` carries the instance label `web-prod` and tracking-id `storefront:apps/Deployment:shop/web`, and one client sends `?application=web-prod` and another `?application=storefront`
- **THEN** the first body holds the pods of `web`, each with `data.application="web-prod"`
- **AND** for the second, stage 1 does not admit `web`, and the body is byte-identical to one from an estate where `web` carries no tracking-id
- **AND** under the annotation source the second body holds the pods of `web`, each with `data.application="storefront"`, and the first body holds none of them

#### Scenario: A label chunk failure fails the build

- **WHEN** a stage-1 `kube_statefulset_labels` chunk fails with an upstream error while every other query succeeds
- **THEN** the request fails with an upstream error naming `kube_statefulset_labels`, so a pod is never silently missing

### Requirement: Storage build fails closed on upstream query errors

A `/v1/storage-graph` build SHALL fail when ANY upstream query it issues returns an error — whatever the family, and whichever chunk, phase, stage or backend of that family failed — with one exception, `ALERTS`, and apart from it the endpoint SHALL NOT return a body with a silently missing family. `GET /v1/graph` SHALL keep every existing error class unchanged.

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

- **WHEN** `kube_job_labels` returns an empty vector because the deployment does not allowlist the instance label of Jobs (under the annotation source, `kube_job_annotations` because it does not allowlist the tracking-id annotation of Jobs)
- **THEN** the server returns 200 and the Job-owned pods resolve their Application through the CronJob hop exactly as on `/v1/graph`

#### Scenario: A zone with no backend is not a failure

- **WHEN** a client sends `?az=zone-c&env=prod&aggr=aggr1` and no backend serving `harvest` declares `zone-c`
- **THEN** the Harvest legs return empty vectors, the existing warning is logged, and the server returns 200

#### Scenario: The graph endpoint keeps degrading

- **WHEN** a client sends `GET /v1/graph` and the `volume_labels` query fails with an upstream error
- **THEN** the server returns 200, with its error classes unchanged and no `pvc-to-netapp-aggr` edge

#### Scenario: Cancellation and deadline on the ALERTS read are not degraded

- **WHEN** the caller cancels a storage build, or its `--build-timeout` expires, while the `ALERTS` query is in flight
- **THEN** the request maps to the existing `canceled` mapping (499) or to 504 `timeout` respectively, exactly as for any other query, and no degraded body is returned

#### Scenario: Families that degrade on the graph endpoint fail closed here

- **WHEN** a storage build's query of a family `/v1/graph` reads as OPTIONAL or degrading fails — `volume_labels` (every read), the six `qos_*` workload families (every chunk), the two `qos_policy_fixed_max_throughput_*` families, `aggr_new_status`, `aggr_space_used`, `aggr_space_total`, `node_new_status`, `node_labels`, `node_cpu_busy`, `node_total_ops`, `node_total_latency`, `node_total_data`, `kubelet_volume_stats_used_bytes`, `kubelet_volume_stats_capacity_bytes`, and the ReplicaSet and Job Application families of the selected source, `kube_replicaset_labels` and `kube_job_labels` or `kube_replicaset_annotations` and `kube_job_annotations` (by-reference read and application recovery alike)
- **THEN** the build fails, because a storage body with a silently missing family is indistinguishable from a smaller estate — a filer with no flow, an aggregate with no I/O
- **AND** the per-family log-and-continue, per-chunk degrade and degraded-family hop-suppression rules of the `netapp-storage-graph` and `cluster-topology-source` capabilities do not apply to a storage build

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

- **WHEN** a query returns an empty vector (a family the deployment does not export, a label or annotation family that is not allowlisted, a scope that matched nothing), a requested zone is declared by no backend serving the family (the existing empty-vector-and-warning rule), or the build does not issue a query
- **THEN** the build does not fail, because no query failed

#### Scenario: ALERTS stays optional

- **WHEN** an `ALERTS` query fails
- **THEN** it is logged and counted, the build continues with no alert attached to any node, and every node's `status` is folded from its remaining signals
