# Upstream metrics used to build the graph

This is the operator catalog of every PromQL series `kube-state-graph` reads
from VictoriaMetrics when it builds a `/v1/graph` response.

The upstream is **one or more** installations. Each series below belongs to one
query family (`ksm`, `kubelet`, `harvest`, `servicegraph`, `probe`, `alerts`),
and a routing table decides which installation answers it — see
[`upstream-backend-routing.md`](upstream-backend-routing.md). With no routing
table configured every family is served by the single `--prom-url` endpoint and
the queries below are issued exactly as written. `alerts` is optional: a table
that serves it on no backend is valid.

The names are the `Query` constants in `pkg/promql/queries.go`. There is **no
configurable metric-name prefix**: every series is queried at its **bare**
name. A scrape path that publishes `kube_*` (or Harvest) under an organisational
prefix silently yields an empty graph — see [`BREAKING.md`](BREAKING.md).

Two reads are not graph inputs and are listed apart. The node pod usage lookup
(`build.ResolveNodePodUsage`, a Go API whose time series have no HTTP route)
reads cAdvisor, and node_exporter when pressure data is asked for; see
[cAdvisor and node_exporter](#cadvisor-and-node_exporter). The window summary
`GET /v1/node-detail` reads both, plus the kube-state-metrics pod list, node
capacity and controller series; see [Node detail](#node-detail).
With `ResolveApplications` set the usage lookup also reads the controller chain
below (`kube_pod_owner`, `kube_replicaset_owner`, `kube_job_owner` and the six
controller families of the selected Application source) for the pods it
discovered.

Install-side companions:

- kube-state-metrics collectors, RBAC, Helm values, allowlists →
  [`kube-state-metrics-preconditions.md`](kube-state-metrics-preconditions.md)
- NetApp Harvest relabel, hops, templates →
  [`netapp-harvest-preconditions.md`](netapp-harvest-preconditions.md)

## Inventory (55 series)

| Family | Count | Producer |
|---|---|---|
| kube-state-metrics | 30 | KSM |
| NetApp Harvest | 18 | Harvest |
| kubelet | 2 | kubelet `/metrics` |
| traces service-graph | 3 | Tempo / Alloy `servicegraph` connector (or compatible) |
| alerts | 1 | Prometheus / vmalert `ALERTS` |
| probe | 1 | Prometheus `up` |

`up` is a diagnostic, not graph data. The other 54 series are the graph inputs.
One deployment reads 46 of them: the ArgoCD Application comes from eight
`kube_*_labels` or eight `kube_*_annotations` families, as
`--application-source` selects, and the other eight are never queried.
The cAdvisor, node_exporter and capacity series of the node pod usage lookup and
the node detail are not in this inventory: no graph build queries them.

## Fan-out per `/v1/graph` request

```
GET /v1/graph?start=&end=&…
        │
        ├─ ReadTopology — 37 queries in parallel, then up to 6 more
        │     19 kube-state-metrics   abort the build on query error
        │      3 kube-state-metrics legs log-and-continue (empty vector):
        │         the ReplicaSet and Job families of the Application source
        │         (kube_{replicaset,job}_labels, or _annotations under
        │         --application-source=annotation; cardinality accumulates
        │         with history), and
        │         kube_pod_container_info (cardinality multiplies with
        │         containers, image variants and pod churn)
        │     12 Harvest + 2 kubelet + ALERTS  log-and-continue (empty vector)
        │     ── second wave, gated on kube_persistentvolumeclaim_info
        │        and volume_labels ────────────────────────────────────
        │      6 Harvest QoS workload legs, scoped to the FlexVol names
        │        the loaded claims matched; NOT issued when none did.
        │        Chunked by --netapp-qos-scope-batch-bytes; each chunk
        │        log-and-continue (empty vector)
        │
        ├─ count(up)  — only when the request is unfiltered AND pods+nodes are empty
        │           (classifies outside_retention vs a genuine empty graph)
        │
        └─ ReadServiceGraph — 3 queries in parallel
              unfiltered request: issued BESIDE ReadTopology (they depend on
              no topology row; only the parse does) and joined before the
              parse; cancelled when topology fails, given up to one second to
              finish and discarded when the build is outside_retention (a
              cancelled in-flight query would count as an upstream failure on
              a 400).
              filtered request: issued after ReadTopology, and skipped
              entirely when the selector loaded neither pods nor services
              (those three series are never narrowed by ?cluster= /
              ?namespace= / ?az= / ?env=, so a mistyped filter would
              otherwise scan the whole estate)
```

Every query but the `up` probe passes its store's result cache (on by default,
`--query-cache-max-series` / `--query-cache-ttl`), so a repeated query reaches
the store only on a miss. Built graphs are not cached.

### Wrappers

| Family | PromQL wrapper |
|---|---|
| kube-state-metrics, Harvest other than the six QoS workload families below, kubelet | `last_over_time(<metric>[<window>])` evaluated at `end` |
| `kube_pod_info`, `kube_pod_owner`, `kube_replicaset_owner`, `kube_job_owner`, `kube_endpointslice_endpoints`, and the ReplicaSet and Job families of the Application source, on `/v1/graph` | `group by (cluster, <az label>, <env label>, <labels read>) (last_over_time(<metric>[<window>]))`: only the labels the graph reads, listed under [kube-state-metrics](#kube-state-metrics-30); see also [the series limit](#watching-a-leg-approach-an-upstream-series-limit). The other endpoints read these families by name, without the aggregation |
| six `qos_{read,write}_{ops,latency,data}` | `<rollup>_over_time(<metric>{volume=~"…"}[<window>])` on `/v1/storage-graph` (`last_over_time`, `max_over_time` or `avg_over_time`). `/v1/graph` always renders `last_over_time`. See [io_rollup](#io_rollup). With `io_delta=true` each family also gets the end-minus-start form, see [io_delta](#io_delta) |
| `kube_pod_container_info` only | `max by (cluster, <az label>, <env label>, namespace, pod, container, image) (tlast_over_time(...))` so each image carries the timestamp it was last seen at |
| `traces_service_graph_*` | `rate(<metric>[<window>])` evaluated at `end` |
| `up` | `count(up)` (no window) |

## Fan-out per `/v1/storage-graph` request

The storage build reads through the same topology fan-out under a narrower
plan: it issues only what a storage-flow body can carry, and it reads pods,
Kubernetes nodes and controllers BY REFERENCE — restricted to the names the
build's own earlier waves already named, never to the whole estate.

```
GET /v1/storage-graph?start=&end=&az=&env=&…
        │
        └─ ReadTopology (storage plan) — ALERTS in the first wave, then a
           per-kind seed and one shared expansion (claim side, mounter /
           candidate / owner completion, Harvest by the reached components)
              never issued: kube_pod_container_info, kube_service_info,
                kube_endpointslice_endpoints, kube_endpointslice_labels,
                kube_service_labels, kube_service_annotations (the body
                carries no containers and no service node)
              read UNRESTRICTED: ALERTS alone. Every other family is
                restricted to what the root names or reaches, by its seed
                and the expansion: the claim-binding family,
                kube_persistentvolumeclaim_info, the claim family of the
                Application source (kube_persistentvolumeclaim_labels, or
                _annotations), the two kubelet families and the NetApp
                Harvest families (a storage root's own gauges are read by
                its name, so it is drawable with no claim)
              ── recovery, only when the request carries application=;
                 starts with the first wave (request-derived) ─────────────
               three stages, each waiting on the previous. Stage 1: the six
               controller families of the Application source, restricted to the
               root Applications: under `label` on
               label_app_kubernetes_io_instance to exactly those names, under
               `annotation` on annotation_argocd_argoproj_io_tracking_id
               (`(?:app)(?::.*)?`). Each is composed with its fixed `!=""` and
               the same request matchers as the by-reference reads.
               Every family fails the build on a chunk error (the storage
               build fails closed).
               Capped at 16 chunks per family; past that the request is
               rejected as invalid_scope before any query. Stage 2: kube_replicaset_owner
               for the recovered Deployment names and kube_job_owner for the
               recovered CronJob names (required; an empty name set issues
               nothing). Stage 3: kube_pod_owner once per non-empty kind
               (ReplicaSet = stage-1 ∪ stage-2, Job = stage-1 ∪ stage-2,
               StatefulSet, DaemonSet, and the direct Deployment / CronJob
               arms), required. Series are tallied under the family name and
               added to whatever the by-reference read of that family contributes.
               The claim family is read by root beside stage 1. After stage 3
               the claim bindings are read for the recovered pods, then for
               the claims those pods mount and the claims naming a root.
              ── wave 1, gated on kube_pod_spec_volumes_persistentvolumeclaims_info
                 and, under application=, also on the recovery and on
                 the claim family of the Application source ───────────────
               2 pod legs (kube_pod_info, kube_pod_owner), scoped to the pods
                 a claim binding names plus the request's pod=<ns>/<name>
                 roots plus the recovered names. Under application= the binding
                 half narrows to claims whose own Application is a root
                 or mounted by a recovered pod, every mounter of such a
                 claim included, so an unrelated binding pod is not read.
                 NOT issued when the scope is empty. Chunked by
                 --netapp-qos-scope-batch-bytes; a chunk error FAILS the build
              ── wave 2 (nodes), gated on wave 1 ─────────────────────────
               4 kube_node_* legs, scoped to the Kubernetes nodes the loaded
                 pods are scheduled on plus the request's node=<name> roots;
                 NOT issued when that scope is empty. Chunked the same way; a
                 chunk error FAILS the build
              ── wave 3 (controllers), gated on wave 1, itself two stages ──
               stage A: kube_replicaset_owner, kube_job_owner and the
                 ReplicaSet, Job, StatefulSet and DaemonSet families of the
                 Application source — each scoped to the loaded pods'
                 owner names of its OWN kind; a kind no pod is owned by issues
                 nothing for it
               stage B, gated on stage A: the source's Deployment family (scoped
                 to direct Deployment owners plus every Deployment a landed
                 kube_replicaset_owner row resolved a ReplicaSet up to),
                 and its CronJob family (direct CronJob owners plus every
                 owner_name a landed kube_job_owner row carries)
               every family FAILS the build on a chunk error, including
                 the source's ReplicaSet and Job families (which
                 degrade on /v1/graph); the Job → CronJob hop suppression is
                 therefore unreachable on this endpoint
              ── wave 4 (QoS), gated on kube_persistentvolumeclaim_info
                 and volume_labels ────────────────────────────────────────
               6 Harvest QoS workload legs, volume scope exactly as for
                 /v1/graph, range function from io_rollup (/v1/graph is
                 always last_over_time); a chunk error FAILS the build
               io_delta=true: + 6 delta queries per delta chunk (one per QoS
                 family; half-budget chunks), same wave, same scope, same
                 fail-closed rule — see [io_delta](#io_delta)
```

Every storage build is a seed plus an expansion. The claim families are read
FROM the seed (a Harvest seed's volume-label rows, or a workload seed's
bindings), and the waves above hang off that claim set. Every read keyed by a
known claim — the claim side and mounter completion alike, under every root
kind — and every read keyed by a known pod is issued on its `(namespace, name)`
pairs, grouped across namespaces (one query per chunk carrying
`namespace=~"…"` beside the name alternation, as the Kubernetes graph reads
them — see [Grouped restriction](#fan-out-per-v1k8s-graph-request)), so a
common claim or pod name is never read across the estate, and a cross pair the
two alternations admit is dropped in the reader and tallied:

```
 L1  volume_labels phase 1 (one root kind)   aggr_* (aggr=, ontap_cluster=) / node_* (ontap_node=, ontap_cluster=)   ALERTS   app recovery st.1
 L2  kube_persistentvolumeclaim_info{volumename}  owner completion (svm=; ontap_node= runs it before L2)   app recovery st.2
 L3  bindings / pvc application / kubelet ×2 {namespace=~,persistentvolumeclaim=~}   phase 2 {volume=~tok}   st.3
 L4  pods                                          QoS ×6   qos_policy_*   aggr_* then node_* of the reached components
 L5  kube_node_* ×4      controllers stage A
 L6                      controllers stage B
```

Critical path: the seed, then claim expansion, then the pod / node / controller
waves. Every Kubernetes and `ALERTS` query carries the request's
matchers its family accepts; a Harvest query carries none. Every query is routed
by the request's `az` — no query reaches a store declared for another zone only. `ALERTS` is the one
family read across the requested zone.

**The storage build fails closed.** On `/v1/storage-graph` a query error of any
family — every Harvest leg, both kubelet volume-stats legs, every scoped
chunk, every volume-label phase, every application-recovery stage — fails the
build with HTTP 502 `reason: "upstream"` and `message: "upstream query failed:
<family>"`. `ALERTS` is the one exception: it logs, counts and continues. An
empty vector is never a failure. The degrade column of the table below applies
to `/v1/graph` only.

No `up{}` probe and no service-graph read. A node or controller is read by
name alone, so its by-reference scope may admit a same-named object from
another cluster (or, for a controller, another namespace); it is consulted by
no loaded pod and the body is unchanged.

**Fan-out per build**. A storage request's first wave is `ALERTS` alone; everything else is the seed and the expansion. The historical unscoped inventory — 18 legs, plus 2 when the
pod scope is non-empty, plus 4 when any loaded pod is scheduled or a `node=`
root exists, plus 2 (owner + Application family) for each of ReplicaSet / Job that
owns a loaded pod, plus 1 for each of StatefulSet / DaemonSet that owns one,
plus 1 for Deployment when any ReplicaSet resolved to
one (or a pod is directly Deployment-owned), plus 1 for CronJob when any Job
resolved one (or a pod is directly CronJob-owned), plus 6 when a claim matched a
FlexVol. An empty scope with no roots reads 18; every controller kind present
with a matched volume reads 38. The counts are the same under either Application
source. An `application=` root adds the recovery on top of whatever the
bindings still require:

| Request | Recovery queries | Then |
|---|---|---|
| `application=x`, nothing matches | 7 (stage 1 and the claim family) | no pod query when the only bindings are unrelated |
| one Deployment-managed claimless pod | 7 + 1 (`kube_replicaset_owner`) + 2 (`kube_pod_owner` for ReplicaSet and the direct Deployment arm) | bindings 1, pods 2, nodes 4, controllers 3 |
| one CronJob-managed claimless pod | 7 + 1 (`kube_job_owner`) + 2 (`kube_pod_owner` for Job and the direct CronJob arm) | bindings 1, pods 2, nodes 4, controllers 3 |
| every kind present, matched volume | 7 + 2 + 6 | plus the 38-leg forward maximum, a second claim-binding query and a second `volume_labels` query |

**Fan-out per build, storage seed**: the gauge families of a flowless root plus `volume_labels`, not the old 13 first-wave families (the 18 above minus
the five claim families), plus 1 (`kube_persistentvolumeclaim_info`) when the
rooted rows yield a PV candidate, plus 4 (bindings, claim Applications, kubelet
×2) when a candidate names a claim — each of those four once per grouped
chunk of the loaded claims' `(namespace, claim)` pairs, so one query for up to
100 namespaces and 100 claim names within the byte budget, plus the pod / node / controller / QoS
additions above for what those claims lead to. `volume_labels` is issued once
per phase-1 chunk, plus once per owner-completion chunk (only with `svm=` or
`ontap_node=`), plus once per phase-2 chunk
when a claim matched. `TestBuildStorage_FanOutLegCount_Hub` pins:

| Request | Families | `volume_labels` queries |
|---|---|---|
| `aggr=`, no rooted volume embeds `pvc_` | 11 | 1 |
| `aggr=`, a candidate naming no claim | 12 | 1 |
| `aggr=`, one StatefulSet-owned pod on a matched volume | 31 | 2 (phase 1, phase 2) |
| `svm=`, the same path | 31 | 3 (phase 1, owner completion, phase 2) |

**A claim root or a volume root is the cheapest seed.** `pvc=<namespace>/<claim>`
and `pv=<name>` name the claim directly, so the seed IS the claim-side read:
`kube_persistentvolumeclaim_info` restricted on the roots — one query per
namespace for `pvc=` (`{namespace="shop",persistentvolumeclaim=~"cache|orders-data"}`),
one query over the bare names for `pv=` (`{volumename=~"…"}`) — kept only when
the row is a root, with no `volume_labels` read in front of it. Nothing but
`ALERTS` runs beside it. The claims that read returns feed the same expansion a
storage-side root uses: the claim-binding family, claim Applications and the two
kubelet families by claim, on the loaded claims' `(namespace, claim)` pairs
grouped across namespaces (so every mounter is loaded), then the token read that
completes the claim's FlexVol candidates, then the pod / node / controller /
QoS / Harvest waves. Both seeds are request-derived scopes: more than sixteen
queries in total (namespaces summed for `pvc=`) is rejected as `invalid_scope`
before any query. A root naming no claim issues nothing further. A claim bound
to a statically provisioned PV is reached, because the seed does not derive
candidates from a FlexVol name. `TestBuildStorage_FanOutLegCount_Hub` pins:

| Request | Queries | Notes |
|---|---|---|
| `pvc=` / `pv=` naming no claim | 2 | `ALERTS`, `kube_persistentvolumeclaim_info` |
| one claim, mounted by nothing, joining no FlexVol | 7 | + bindings, claim Applications, kubelet ×2, one `volume_labels` token read |
| the same claim on a matched volume | 25 | + owner completion (a second `volume_labels`), QoS ×6, fixed policy ×2, aggregate gauges ×3, controller families ×6 |
| one StatefulSet-owned pod mounting it, on a matched volume | 32 | + pods ×2, nodes ×4, `kube_statefulset_labels` (or `_annotations`) |

**A pod root is keyed by `<namespace>/<pod>`.** The seed reads claim bindings
restricted on those namespaces and pod names and keeps only the root refs. The
parser does not add the roots' namespaces to the request selector. An explicit
`namespace` still narrows every namespaced family.

**Storage-side roots narrow the volume-label read.** `volume_labels` is the
largest leg of a NetApp estate and no request dimension narrows it, so a request
rooted at `?ontap_cluster=`, `?ontap_node=`, `?aggr=` or `?svm=` restricts it to
the rooted components, in phases:

1. **Phase 1 — the roots.** Queries issued beside `ALERTS`, on the one root kind
   the request carries: `volume_labels{aggr=~"…"}` for `aggr=`,
   `volume_labels{svm=~"…"}` for `svm=`, `volume_labels{cluster=~"…"}` for
   `ontap_cluster=` and `volume_labels{node=~"…"}` for `ontap_node=`. The values
   are chunked by the same byte budget, and the chunks' results are merged in
   chunk order. A
   **qualified** `aggr=<ontap_cluster>/<name>` / `svm=<ontap_cluster>/<name>` value
   adds one group per ONTAP cluster after the bare groups —
   `volume_labels{cluster="ontap-prod",aggr=~"aggr1|aggr2"}` — so an aggregate or
   SVM of that name on another filer is never read for the root; the aggregate
   gauges of a qualified aggregate are read the same way, one query per ONTAP
   cluster and family.
   **Capped:** these are repeatable parameters whose count nothing bounds, so a
   restriction that would take more than sixteen queries in total, every bare and
   qualified group counted, is rejected
   as `invalid_scope` before any query, and no body is returned.
2. **Owner completion — SVM and ONTAP node roots.** An aggregate's owning
   controller is a vote over every one of its series, and an SVM or node
   restriction returns only a share of each aggregate it touches. After phase 1
   the family is re-read whole for every `(ONTAP cluster, aggregate)` a phase-1
   row names — `volume_labels{cluster="…",aggr=~"…"}`, one chunked query per
   ONTAP cluster. Under `svm=` its rows feed the owner vote and the inventory,
   never the seed's claim read; under `ontap_node=` the claim read takes the
   rows of every aggregate whose vote lands on a root controller.
   Once phase 2 (below) has returned, the same read runs again for every
   aggregate phase 2 ALONE named: the aggregate and SVM picks are separate, so
   a claim retained through its rooted SVM can land on a clone's aggregate. It
   usually issues nothing.
3. **Phase 2 — candidate recovery.** A claim's aggregate and SVM are picked
   lexically-smallest over its *whole* candidate set, so a Trident clone or a
   same-named FlexVol on a second filer could otherwise move a claim onto or off
   the rooted aggregate. After phase 1, and once `kube_persistentvolumeclaim_info`
   has landed, the family is read again restricted on `volume` to the derived
   tokens of exactly the claims phase 1 matched (`volume=~".*<token>"`). This is the
   *forward* derivation the join already computes. It is **not issued** when
   phase 1 matched no claim; a rooted component with no claim is still drawn
   from its phase-1 rows and the aggregate / controller families read for it. When the
   restriction names ONLY ONTAP clusters, phase 2 additionally carries
   `cluster!~"…"` for them: phase 1 read those filers whole.

The three are merged, de-duplicated by label set, before the QoS wave and the
parse. A request carries one root kind, so `pod=`, `application=` and `node=` never
combine with a storage-side root. Under those roots the family is read on the
tokens of the claims the seed tracked, plus owner completion (a path through a
Kubernetes node is found from its pods, not from the filer). `/v1/graph` carries
no roots and never restricts.

**Storage-side roots read the claim chain from the seed.** Every suffix of a phase-1 `volume` value that
starts with `pvc_` at the start of the name or right after a `_` yields a
candidate PV name (`_` → `-`); `kube_persistentvolumeclaim_info` is read
restricted to `volumename=~"<candidates>"`, and the claim-binding family, the
claim family of the Application source and the two kubelet families
restricted, on the loaded claims' `(namespace, claim)` pairs grouped across
namespaces, to `namespace=~"<namespaces>",persistentvolumeclaim=~"<claims>"`
(a claim name alone would be read in every namespace of the estate), their
rows then kept only when `(zone, environment, cluster, namespace, claim)`
names a loaded claim.
Extraction is a candidate generator, never a judge: a candidate naming no PV
loads nothing, and the forward join still decides every pick. No candidate
issues no claim query; no claim issues no binding, pod, node or controller
query. A claim scope is chunked however large it is, never replaced by an
unrestricted read. Two aggregated
warnings report the whole-hub misses: `storage_root_claim_miss` with
`reason="no_pv_candidate"` (rooted volumes, no `pvc_` in any name) and
`reason="no_claim"` (candidates that named no claim the build can reach); a
Debug line `storage graph volume hub` logs volumes / candidates / claims /
bindings on every hub build. A statically provisioned PV is not reached from a
storage root — see [netapp-harvest-preconditions.md](netapp-harvest-preconditions.md).

## Fan-out per `/v1/k8s-graph` request

The Kubernetes graph is the Kubernetes half of the storage build for a `pod` or
`node` root, with Harvest switched off: the same seeds' first reads, root-set
chunk caps, routing and fail-closed rule, and none of the NetApp reads. What a
pod, a claim, a controller or a node *is* comes from the same helpers the storage
build uses; the **order and grouping** of the reads is its own, because the body
is different. A node root loads every pod whose newest incarnation runs on a
root node — the storage build follows only the ones that mount a claim — so its
owner and controller reads span every namespace those pods live in. Read along the storage build's chain of waits, that costs seven
sequential upstream rounds; the Kubernetes build reads each family as soon as
the reads its restriction depends on have returned. Both builds group their
reads of known pods and claims across namespaces the same way.

**Grouped restriction.** A read of known pods or claims is one query per chunk,
restricted on a namespace alternation and a name alternation together, instead
of one query per namespace:

```
kube_pod_info{az="a",env="p",namespace=~"platform|shop",pod=~"orders-0|redis-0|web-0"}
```

The two alternations are independent, so a chunk can also match a cross pair —
`platform/web-0` above, a pod of that name in a namespace the request did not
name it in. Every such row is discarded in the reader before any later read's
restriction is computed from it, and still counts in the family's series tally.
Pairs are sorted by `(namespace, name)` and packed greedily under
`--netapp-qos-scope-batch-bytes`, each chunk charged for the request matchers it
repeats and for its own two alternations, so a chunk holds a run of neighbouring
namespaces; a single pair larger than the budget is still issued. A chunk also
closes before either alternation passes 100 distinct values (namespaces and
names counted separately), so a node running 150 pods reads them in two queries
of the same round. Node and
controller families are read by name alone, as before.

**Rounds.** Every read of a round is issued together; a round starts when the
reads its restriction depends on have returned. Mounter completion adds no
claim, so only the co-mounters' own reads wait for it.

```
node root
  r1  kube_pod_info{node}                                         [+ ALERTS]
  r2  incarnation completion || claim bindings || kube_pod_owner  — each on the seed's pairs
  r3  mounter completion (bindings by claim)
      || kube_persistentvolumeclaim_info, kube_persistentvolumeclaim_labels
         (or _annotations),
         kubelet_volume_stats_{used,capacity}_bytes               — by (namespace, claim)
      || kube_node_*                     — the root pods' nodes and the node roots
      || controllers, first stage        — the root pods' owners, with the second stage read ahead
  r4  only for mounters no read loaded:
         their kube_pod_info || kube_pod_owner
         || the second controller stage of the roots' owners, if the early read missed
  r5  only for those mounters:
         their controllers, first stage + early second stage || kube_node_* for nodes not yet read
  r6  only if their early read missed: the second controller stage

pod root
  r1  claim bindings || kube_pod_info || kube_pod_owner of the roots   [+ ALERTS]
        the three in the seed's own chunk split
  r2  as node root r3
  r3+ as node root r4..r6
```

| Root | Sequential rounds | When the early controller read misses |
|---|---|---|
| `node`, every tracked claim mounted only by root-node pods | 3 | 4 |
| `node`, a tracked claim with a co-mounter elsewhere | 5 | 5 for the root pods' owners (the read rides r4); 6 for the co-mounter's |
| `pod` mounting claims with no co-mounter, or mounting nothing | 2 | 3 |

The pod root's r1 reads use the chunks `preparePodSeed` capped, so a root set
the cap accepts is never rejected after a query was issued. A co-mounter is read
only if no earlier read loaded it; the node and controller families only for
names no earlier read of the same family covered, so a StatefulSet owning a
root-node pod and a co-mounter is read once. A root node pod is identified by its
full `(zone, environment, cluster, namespace, pod)`; a pod root names its pod in
every selected cluster, so it is identified by `(namespace, pod)` alone.

**The second controller stage is read ahead.** The Deployment and CronJob
families of the Application source are issued with the first stage, on the direct
Deployment / CronJob owner names plus each ReplicaSet / Job name with its final
`-` segment removed (the Deployment controller names a ReplicaSet
`<deployment>-<pod-template-hash>`, the CronJob controller a Job
`<cronjob>-<scheduled-time>`). When the first stage returns, every name it
resolves that the guess did not cover is read in the round after. A wrong guess
costs a query and, at worst, a row no loaded pod's owner chain consults; the
Application index is read only through that chain, so the body is unchanged.
Only a hand-made object misses, for example
`kubectl create job --from=cronjob/x`.

No query joins two families (`and on(…)`). Every query keeps its selector-only
shape, so the endpoint reads the same on any Prometheus-compatible store:
VictoriaMetrics pushes a join's right-hand labels down into the left read only up
to 100 values per label, and Prometheus does not push down at all.

```
GET /v1/k8s-graph?start=&end=&cluster=&az=&env=&(pod|node)=&…
        │
        └─ ReadTopology (k8s plan) — ALERTS in the first wave, then readK8sWorkload
              issued: the seed (kube_pod_info{node} for a node root; the bindings
                of the root pods for a pod root); kube_pod_info and kube_pod_owner
                of the root pods; claim bindings by pod and by claim (mounter
                completion); kube_persistentvolumeclaim_info, the claim family
                of the Application source and the two kubelet
                families on (namespace, persistentvolumeclaim); the four
                kube_node_* families; and the controller-owner
                families and the source's six controller families
              never issued: every NetApp Harvest family (volume_labels, the
                aggr_* / node_* / qos_* legs and the six QoS workload legs),
                kube_pod_container_info, kube_service_info,
                kube_endpointslice_endpoints, kube_endpointslice_labels,
                kube_service_labels, kube_service_annotations,
                traces_service_graph_*, up
```

A request-derived root set that would take more than the chunk cap of queries
is `400 invalid_scope` before any query. **The build fails closed**: a query
error of any family but `ALERTS` fails the request with HTTP 502
`upstream query failed: <family>`; an `ALERTS` error yields an alert-less body;
an empty vector is never a failure. There is no `outside_retention`
classification, no `up{}` probe, and no last-build gauge is written. A family's
series tally counts every series a restriction matched — the cross pairs a
grouped restriction matched included — whether or not it landed in the body.
`/v1/storage-graph` groups its reads of known pods and claims the same way but
keeps its own order of reads (`TestBuildStorage_FanOutUnchanged`); only the seed
of a `pvc=` root is read per namespace.

## Query error vs empty vector

The README **"Required?"** column answers "does an **empty vector** drop this
feature?". Query **errors** (timeout, 5xx, PromQL parse) are a separate axis:

| Legs | Query error | Empty vector |
|---|---|---|
| 19 kube-state-metrics topology queries | **Fails the build** (HTTP 5xx / mapped `build.Reason`) | Feature omitted (no pods, no IPs, no `://` services, …) |
| 2 accumulating-cardinality families of the Application source (`kube_replicaset_labels`, `kube_job_labels`; `_annotations` under the `annotation` source), `/v1/graph` | Log-and-continue; empty vector — **except** a failure caused by the CALLER's own context (build timeout / client disconnect), which still fails the request (`optionalQueryFatal`). Cardinality grows with history (`revisionHistoryLimit` / Job history limits), not live object count. The degrade is silent in the response — alert on the self-metric `kube_state_graph_upstream_query_failures_total{query="kube_replicaset_labels"}` / `{query="kube_job_labels"}` (or the `_annotations` names), which `pkg/promql.Client` increments for every failed query regardless of which fetch helper called it, or on the `optional topology query failed` Warn | No `data.application` for bare-ReplicaSet / Job-owned pods — which also **reshapes the Cytoscape hierarchy** (those pods reparent from `…/application/<app>/controller/…` to `…/controller/…`, an `application` group node with no other member disappears, and a PVC that inherited its Application from such a pod re-inherits from a different mounter). A degraded Job family additionally **suppresses the Job → CronJob hop** for that build (`topologyVectors.Degraded`): the hop is gated on "this Job has no Application of its own", which an unread family cannot establish, so following it would attribute a directly-managed Job's pod to its CronJob's Application — a wrong value, not a missing one. A Job with nothing of its own under a CronJob that has an Application therefore also loses it while the leg is degraded. With the hop suppressed, every degrade in this table is subtractive |
| `kube_pod_container_info` | Log-and-continue; empty vector — **except** a failure caused by the CALLER's own context, which still fails the request (`optionalQueryFatal`). Cardinality **multiplies** with the live object count (containers × image variants, and every pod that existed at any instant of the window), so it is the largest kube-state-metrics family and the first to meet a memory-derived series limit (`the number of matching timeseries exceeds …`). Alert on `kube_state_graph_upstream_query_failures_total{query="kube_pod_container_info"}`, or watch it approach the cap (below) | No `data.containers` on any pod; nothing else moves |
| Scoped `kube_pod_info` / `kube_pod_owner` chunks (`/v1/storage-graph` and `/v1/k8s-graph`) | **Fails the build** — a pod is topology, and a missing chunk would be a smaller, plausible, wrong body | n/a — an empty scope issues no query |
| Scoped `kube_node_info` / `kube_node_status_addresses` / `kube_node_labels` / `kube_node_status_condition` chunks (`/v1/storage-graph` and `/v1/k8s-graph`) | **Fails the build** — a Kubernetes node is topology, same reasoning as a pod chunk | n/a — an empty scope (no scheduled pod, no `node=` root) issues no query |
| Scoped `kube_replicaset_owner` / `kube_job_owner` chunks, and those of the Application source's Deployment, StatefulSet, DaemonSet and CronJob families (`/v1/storage-graph`; `/v1/k8s-graph` too, with the Deployment and CronJob families read ahead) | **Fails the build** — required exactly as their unscoped read is | n/a — an owner kind no loaded pod is owned by (or, on `/v1/storage-graph`, for the two Stage-B families, no first-stage series resolved) issues no query |
| Scoped chunks of the Application source's ReplicaSet and Job families (`/v1/storage-graph` and `/v1/k8s-graph`) | **Fails the build** — both builds fail closed on every family but `ALERTS` | No Application for the ReplicaSets / Jobs concerned |
| `traces_service_graph_request_total` | **Fails the build** | No call edges; topology still returned |
| 18 Harvest + 2 kubelet + `ALERTS` | On `/v1/graph`: log-and-continue; empty vector — **except** a failure caused by the CALLER's own context (build timeout / client disconnect), which still fails the request (`optionalQueryFatal`). On `/v1/storage-graph`: **fails the build** (502 naming the family), `ALERTS` excepted | No NetApp chain / no PVC `usage` / no `data.alerts` |
| `traces_service_graph_request_failed_total` | Log-and-continue | Measured edges omit `error_rate` (never reports `0`) |
| `traces_service_graph_request_server_seconds_bucket` | Log-and-continue | Measured edges omit `p90_server_ms` |
| `up` | Warn; skip `outside_retention` classification | Skip `outside_retention` classification |

An **unfiltered** build with zero parsed pods **and** zero parsed nodes, plus a
non-empty `count(up)`, is classified `outside_retention` (HTTP 400). A **filtered**
build never probes `up{}`: zero rows means "nothing in scope" and returns HTTP
200 with empty `elements`.

### Watching a leg approach an upstream series limit

VictoriaMetrics rejects a query whose matchers SELECT more series than
`-search.maxUniqueTimeseries` (derived from vmselect memory when unset) — the
count is taken before any aggregation, so no `sum by` helps. Every successful
query records its result size in
`kube_state_graph_upstream_query_result_series{query}` (buckets 1024 … 1048576;
one observation per issued query, per chunk of a scoped read, and per backend a
routed query reaches), and every build log line (`graph built`,
`storage graph built`, `k8s graph built`) names the `largest_leg`. A leg whose high quantile sits
one bucket below the cap is the next rejection:

```promql
histogram_quantile(0.99, sum by (query, le) (rate(kube_state_graph_upstream_query_result_series_bucket[1h])))
```

The families a `/v1/graph` build reads as `group by` or `max by` (see
[Wrappers](#wrappers)) return fewer rows than the store selects, because series
that differ only in a label the graph does not read become one row. For them the
metric, `largest_leg` and `raw_series_counts` are a **lower bound** of what the
cap counts, and the gap grows with the window: restarts and scrape-target changes
add series, not rows. Measure the selected series on the store itself, with the
window your clients use:

```promql
count(last_over_time(kube_pod_container_info[6h]))
```

## Which request filter reaches which series

Selector-level parameters (`cluster`, `namespace`, `az`, `env`) are rendered
into the upstream queries. Which dimension is allowed on which series is
hardcoded (`pkg/promql/queryDims`):

| Series | `az` | `env` | `cluster` | `namespace` |
|---|---|---|---|---|
| namespaced KSM (pod / owner / claim / Service / EndpointSlice / ReplicaSet — every `kube_*` series except the `kube_node_*` family) + kubelet volume stats | yes | yes | yes | yes |
| `kube_node_*` | yes | yes | yes | no (nodes have no namespace; they follow **by reference** from scheduled pods) |
| NetApp Harvest | routes only — no matcher | no | **no** (Harvest `cluster` is the **ONTAP** cluster name) | no |
| `ALERTS` | yes (also routes) | yes | **no** — an alert expression does not reliably keep `cluster`; matching uses the label through the identity ladder when present, else unique-in-estate | yes |
| `traces_service_graph_*`, `up` | no | no | no | no |

`az` / `env` match `--az-label` / `--env-label` (defaults `az` / `env`). Every
topology family that a live dimension actually reaches must carry those labels;
a family that does not matches nothing, and the default connectivity prune can
then empty the graph. A `selector_family_empty` warning fires when KSM matched
but a kubelet family that the selector *can* narrow returned nothing. Harvest
is zone-routed and carries no `az` / `env` matcher, so a series is not required
to carry the labels, and it is never named by that warning: an empty Harvest
read is also what a deployment without NetApp storage returns
(see `netapp-harvest-preconditions.md`).

The `cluster` value `unknown` is rendered `cluster=~"unknown|"` (literal plus
the empty alternative) because an absent `cluster` label and a literal
`unknown` land in the same bucket.

The application recovery carries the same request matchers as the by-reference
reads of those families (`az`, `env`, `cluster`, `namespace`), composed with
the fixed selector and the recovery key. It adds no new `queryDims` entry.

## Fixed selectors (request-invariant)

These matchers are metric-selection contracts, identical for every request.
They are **not** caller filters and are always rendered **before** any
`?az=` / `?env=` / `?cluster=` / `?namespace=` matchers.

| Series | Fixed selector | Why |
|---|---|---|
| `kube_node_status_addresses` | `type=~"ExternalIP\|InternalIP"` | ExternalIP wins; InternalIP is the fallback when the node has no ExternalIP |
| `kube_node_status_condition` | `condition="Ready"` | Only the Ready condition is surfaced as `data.ready_status` |
| six `qos_{read,write}_{ops,latency,data}` | a data-derived `volume=~"…"` scope, nothing else | ONTAP also collects a per-LUN workload that carries its FlexVol's `volume`. It IS fetched — on a SAN backend it is the only series naming the QoS policy — and the reader discards non-empty-`lun` rows from every I/O sum, which is stricter than a `lun=""` matcher (that also admits rows omitting the label). The `volume` alternation names the FlexVols the loaded claims matched — derived from upstream data, not from the request |
| `traces_service_graph_request_total` | `client!~"user\|unknown",server!~"user"` | Drops the connector's virtual peers (`client="user"` / `"unknown"`, `server="user"`). Exact, case-sensitive. `server="unknown"` **is** admitted so the unknown-server peer-address ladder can run |
| two RED series | same sentinel **plus** `edge_relation!="link"` | Span-link series still produce an edge from `_total`, but they do not contribute rate / error / latency. An absent `edge_relation` label is retained (`!=` treats missing as `""`) |
| `kube_job_owner` | `owner_kind="CronJob",owner_is_controller="true"` | The reader (`resolveJobCronJobOwners`) keeps exactly those rows — Jobs owned by a CronJob controller. Every other owner kind, a non-controller row, or a missing `owner_is_controller` is discarded before it is keyed or counted |
| eight instance-label families (`kube_{deployment,statefulset,daemonset,replicaset,job,cronjob,service,persistentvolumeclaim}_labels`) | `label_app_kubernetes_io_instance!=""` | The reader discards an empty value before it keys or tallies a series, so only labelled objects come back instead of one series per object. The Service and claim **annotation** families carry no such selector |
| six controller-annotation families (`kube_{deployment,statefulset,daemonset,replicaset,job,cronjob}_annotations`) | `annotation_argocd_argoproj_io_tracking_id!=""` | The reader (`resolveApplications`) skips an empty or absent tracking-id before `keyOf`. PromQL treats a missing label as `""`, so an **allowlisted** family returns only its annotated objects instead of one series per workload object. It saves nothing on the **un-allowlisted** case — KSM short-circuits an un-allowlisted resource to an empty family (see [`kube-state-metrics-preconditions.md`](kube-state-metrics-preconditions.md)) |
| `ALERTS` | `alertstate="firing"` | Only firing alerts are active in the window. `pending` is a threshold crossed for less than its `for:` and is excluded upstream |

## kube-state-metrics (30)

A `/v1/graph` build reads 22 of them: the 14 that do not depend on the
Application source, and the eight `kube_*_labels` families of the default `label`
source or the eight `kube_*_annotations` families of `annotation`. Nothing falls
back from one source to the other. 19 of the 22 abort on error; the source's
ReplicaSet and Job families and `kube_pod_container_info` log-and-continue
(accumulating or multiplying cardinality). Empty vectors
degrade as in the last column.

| Metric | Graph role | Labels read | Empty vector |
|---|---|---|---|
| `kube_pod_info` | `type="pod"` nodes; `pod-to-node` via `node`; `data.ipaddress` from `pod_ip`, the lexically-smallest when one UID reported several in the window (`host_ip` is not exported) | `cluster`, `namespace`, `pod`, `uid`, `node`, `pod_ip`; `host_network` only by the [node pod usage lookup](#cadvisor-and-node_exporter) and the [node detail](#node-detail) | No pods |
| `kube_node_info` | `type="node"` nodes | `cluster`, `node` | No K8s nodes |
| `kube_node_status_addresses{type=~"ExternalIP\|InternalIP"}` | Node `data.ipaddress` — ExternalIP preferred, InternalIP fallback; other address types ignored; duplicate `(cluster, node)` within a type keeps the lexically-smallest address | `cluster`, `node`, `type`, `address` | Node has no `ipaddress` |
| `kube_node_labels` | Node `labels` (KSM `label_*` keys) | `cluster`, `node`, `label_*` | Node `labels` empty of those keys |
| `kube_node_status_condition{condition="Ready"}` | Node `data.ready_status` ∈ {`Ready`, `NotReady`, `Unknown`} from the **active** (`value=1`) Ready row; `status` matched case-insensitively (`true`/`True`). Omitted when no Ready data — **not** the same as `"Unknown"` (kubelet lost contact) | `cluster`, `node`, `condition`, `status` | Attribute omitted |
| `kube_pod_spec_volumes_persistentvolumeclaims_info` | PVC nodes + `pod-mounts-pvc` | `cluster`, `namespace`, `pod`, `persistentvolumeclaim`, `volume` | No PVCs / mount edges |
| `kube_persistentvolumeclaim_info` | PVC `data.storageclass` (policy name, never a node) + `labels.volumename` (bound PV name; Harvest join key) | `cluster`, `namespace`, `persistentvolumeclaim`, `storageclass`, `volumename` | No StorageClass / no Harvest join |
| `kube_service_info` | Service **index** for `://` resolution. A `type="service"` node is materialised only when a connection-string / route-engine / peer-address path needs it — this series is not emitted as nodes on its own. `cluster_ip` → `data.ipaddress`; headless `"None"` omits it | `cluster`, `namespace`, `service`, `cluster_ip` | `://` endpoints fall back to `external` |
| `kube_endpointslice_endpoints` | `service-selects-pod` fan-out | `cluster`, `namespace`, `endpointslice`, `targetref_kind`, `targetref_namespace`, `targetref_name` | No backing-pod edges |
| `kube_endpointslice_labels` | EndpointSlice → Service name. **Requires** `--metric-labels-allowlist=endpointslices=[kubernetes.io/service-name]` (not a KSM default) | `cluster`, `namespace`, `endpointslice`, `label_kubernetes_io_service_name` | Same as above |
| `kube_pod_owner` | Pod `data.owner` = `{kind, name}` (ReplicaSet skipped to its Deployment). The resolved owner is also the **join key** for the pod's `data.application` — the instance label and the tracking-id live on the controller, never on the pod | `cluster`, `namespace`, `pod`, `owner_kind`, `owner_name`, `owner_is_controller` | No `owner`, and no pod Application (it is keyed on the controller) |
| `kube_replicaset_owner` | ReplicaSet → Deployment | `cluster`, `namespace`, `replicaset`, `owner_kind`, `owner_name` | ReplicaSet kept as owner |
| `kube_job_owner{owner_kind="CronJob",owner_is_controller="true"}` | Job → CronJob, **for pod `data.application` only** — the CronJob controller copies only `spec.jobTemplate.metadata` annotations onto the Jobs it creates, so ArgoCD's tracking-id never reaches a Job. An instance label in the Job template does reach it. A Job with an Application of its own in the selected source does not consult its CronJob. Never alters `data.owner` | `cluster`, `namespace`, `job_name`, `owner_kind`, `owner_name`, `owner_is_controller` | CronJob-managed pods carry no Application |
| `kube_deployment_labels{label_app_kubernetes_io_instance!=""}` | Pod `data.application` for Deployment-owned pods under the default `label` source: the label value verbatim, the smallest of several values, joined on `(cluster, namespace, kind, name)` against the pod's resolved controller. **Requires** `--metric-labels-allowlist=deployments=[app.kubernetes.io/instance]` | `cluster`, `namespace`, `deployment`, `label_app_kubernetes_io_instance` | No Application for pods of that kind |
| `kube_statefulset_labels{label_app_kubernetes_io_instance!=""}` | Same, for StatefulSet-owned pods. **Requires** `--metric-labels-allowlist=statefulsets=[…]` | `cluster`, `namespace`, `statefulset`, `label_app_kubernetes_io_instance` | Same |
| `kube_daemonset_labels{label_app_kubernetes_io_instance!=""}` | Same, for DaemonSet-owned pods. **Requires** `--metric-labels-allowlist=daemonsets=[…]` | `cluster`, `namespace`, `daemonset`, `label_app_kubernetes_io_instance` | Same |
| `kube_replicaset_labels{label_app_kubernetes_io_instance!=""}` | Same, for pods whose owner stayed a bare ReplicaSet. **Requires** `--metric-labels-allowlist=replicasets=[…]`. Query error **degrades** (log-and-continue) — cardinality accumulates with `revisionHistoryLimit` | `cluster`, `namespace`, `replicaset`, `label_app_kubernetes_io_instance` | Same |
| `kube_job_labels{label_app_kubernetes_io_instance!=""}` | Same, for Job-owned pods. Identity label is **`job_name`**, not `job`. **Requires** `--metric-labels-allowlist=jobs=[…]`. Query error **degrades** (log-and-continue) — cardinality accumulates with Job history limits | `cluster`, `namespace`, `job_name`, `label_app_kubernetes_io_instance` | Same |
| `kube_cronjob_labels{label_app_kubernetes_io_instance!=""}` | Same, for pods reached through `kube_job_owner`. **Requires** `--metric-labels-allowlist=cronjobs=[…]` | `cluster`, `namespace`, `cronjob`, `label_app_kubernetes_io_instance` | Same |
| `kube_deployment_annotations{annotation_argocd_argoproj_io_tracking_id!=""}` | Pod `data.application` for Deployment-owned pods under the `annotation` source (segment before the first `:` of the tracking-id), joined on `(cluster, namespace, kind, name)` against the pod's resolved controller. **Requires** `--metric-annotations-allowlist=deployments=[argocd.argoproj.io/tracking-id]` | `cluster`, `namespace`, `deployment`, `annotation_argocd_argoproj_io_tracking_id` | No Application for pods of that kind |
| `kube_statefulset_annotations{annotation_argocd_argoproj_io_tracking_id!=""}` | Same, for StatefulSet-owned pods. **Requires** `--metric-annotations-allowlist=statefulsets=[…]` | `cluster`, `namespace`, `statefulset`, `annotation_argocd_argoproj_io_tracking_id` | Same |
| `kube_daemonset_annotations{annotation_argocd_argoproj_io_tracking_id!=""}` | Same, for DaemonSet-owned pods. **Requires** `--metric-annotations-allowlist=daemonsets=[…]` | `cluster`, `namespace`, `daemonset`, `annotation_argocd_argoproj_io_tracking_id` | Same |
| `kube_replicaset_annotations{annotation_argocd_argoproj_io_tracking_id!=""}` | Same, for pods whose owner stayed a bare ReplicaSet. **Requires** `--metric-annotations-allowlist=replicasets=[…]`. Query error **degrades** (log-and-continue) — cardinality accumulates with `revisionHistoryLimit` | `cluster`, `namespace`, `replicaset`, `annotation_argocd_argoproj_io_tracking_id` | Same |
| `kube_job_annotations{annotation_argocd_argoproj_io_tracking_id!=""}` | Same, for Job-owned pods. Identity label is **`job_name`**, not `job`. **Requires** `--metric-annotations-allowlist=jobs=[…]`. Query error **degrades** (log-and-continue) — cardinality accumulates with Job history limits | `cluster`, `namespace`, `job_name`, `annotation_argocd_argoproj_io_tracking_id` | Same |
| `kube_cronjob_annotations{annotation_argocd_argoproj_io_tracking_id!=""}` | Same, for pods reached through `kube_job_owner`. **Requires** `--metric-annotations-allowlist=cronjobs=[…]` | `cluster`, `namespace`, `cronjob`, `annotation_argocd_argoproj_io_tracking_id` | Same |
| `kube_pod_container_info` | Pod `data.containers` = `[{name, image}]`, ordered by `(name, image)`; latest-seen image wins on a mid-window change | `cluster`, `namespace`, `pod`, `container`, `image` | Attribute omitted. A query error **degrades** too. Never read by `/v1/storage-graph` |
| `kube_service_labels{label_app_kubernetes_io_instance!=""}` | Service `data.application` under the `label` source. **Requires** `--metric-labels-allowlist=services=[app.kubernetes.io/instance]` | `cluster`, `namespace`, `service`, `label_app_kubernetes_io_instance` | Attribute omitted |
| `kube_persistentvolumeclaim_labels{label_app_kubernetes_io_instance!=""}` | PVC's **own** `data.application` under the `label` source. **Requires** `--metric-labels-allowlist=persistentvolumeclaims=[app.kubernetes.io/instance]`. An app-less PVC additionally **inherits** the lexically-smallest Application among pods that mount it, under either source | `cluster`, `namespace`, `persistentvolumeclaim`, `label_app_kubernetes_io_instance` | Own value omitted; inheritance may still fill it |
| `kube_service_annotations` | Service `data.application` under the `annotation` source. **Requires** `--metric-annotations-allowlist=services=[argocd.argoproj.io/tracking-id]` | `cluster`, `namespace`, `service`, `annotation_argocd_argoproj_io_tracking_id` | Attribute omitted |
| `kube_persistentvolumeclaim_annotations` | PVC's **own** `data.application` under the `annotation` source (same parse). **Requires** `--metric-annotations-allowlist=persistentvolumeclaims=[argocd.argoproj.io/tracking-id]`. An app-less PVC additionally **inherits** the lexically-smallest Application among pods that mount it | `cluster`, `namespace`, `persistentvolumeclaim`, `annotation_argocd_argoproj_io_tracking_id` | Own annotation omitted; inheritance may still fill it |

The eleven KSM collectors that produce these 30 series, the ClusterRole, and
Helm values are in
[`kube-state-metrics-preconditions.md`](kube-state-metrics-preconditions.md).

## NetApp Harvest (18)

On `/v1/graph` all 18 are OPTIONAL (log-and-continue); `/v1/storage-graph` fails the build on a query error of any of them. Harvest `cluster` is the ONTAP cluster
and is **never** used as a Kubernetes `?cluster=` matcher. No Harvest query
carries an `az` or `env` matcher — the unrestricted legs and every restricted
`volume_labels` / `qos_*` / `aggr_*` / `node_*` read alike. `?az=` still routes
the family to the zone's `harvest` backend. A series is not required to carry
either label.

The storage join is three independently-degrading hops. Hops A and B are keyed
by the STOCK Harvest `volume` label (the ONTAP FlexVol name), matched against a
token derived from the PVC's `volumename` (bound PV name) — ONTAP volume names
admit no `-`, so the two are never compared for equality. The derivation is
operator-configurable and defaults to "replace `-` with `_`, match as a suffix",
which resolves a stock Trident estate without the deployment declaring its
`storagePrefix`. Hop C is keyed on the `(ontap_cluster, svm, policy_group)`
triple, assembled from both topology hops: hop A owns the ONTAP cluster of the
picked aggregate (of the SVM pick itself for a FlexGroup claim, which resolved no
aggregate) and the SVM the `volume_labels` match resolved, and hop B owns the
`policy_group` — the only upstream statement of which policy governs this
FlexVol. An incomplete or unmatched triple is ignored, never widened to an
SVM-wide figure. The resolved ceiling surfaces on the claim's PVC node as
`data.qos` and, only alongside a measurement, on its `pvc-to-netapp-aggr` edge;
either way its policy group is recovered FROM a matched workload series, so a
claim with no in-scope workload series has none. **No relabel rule is required
or read.** The six hop-B legs are issued in a second wave, scoped to the FlexVol
names hop A matched. See
[`netapp-harvest-preconditions.md`](netapp-harvest-preconditions.md).

| Metric | Hop | Graph role | Empty / miss |
|---|---|---|---|
| `volume_labels` | A — topology | Sole source of the storage *shape*: `pvc-to-netapp-aggr`, `netapp-aggr` / `netapp-node`, PVC `labels.svm`. Info series: sample **value discarded**, labels only (`cluster`, `node`, `aggr`, `svm`, `volume`). Read UNFILTERED — the interesting FlexVol names are not known until it has been read — except by `/v1/storage-graph`, which always restricts it: an `ontap_cluster=` / `ontap_node=` / `aggr=` / `svm=` root reads it restricted to those components and then re-reads it for the matched claims' tokens, and every other root reads it by the tracked claims' tokens | No NetApp nodes (except, on `/v1/storage-graph`, the aggregates and controllers an `ontap_cluster=` / `ontap_node=` / `aggr=` root's own `aggr_*` / `node_*` series name), edges, or `svm`, and no QoS query is issued at all |
| `qos_read_ops` | B — I/O | `<rollup>_over_time` per series, then the per-claim sum. `data.metrics.read_ops` (ops/s, verbatim — never `rate()`) | Edge kept, no I/O fields |
| `qos_write_ops` | B | `<rollup>_over_time` per series, then the per-claim sum. `write_ops` | same |
| `qos_read_latency` | B | `<rollup>_over_time` per series, then the per-claim sum. `read_latency_us` (average µs, verbatim) | same |
| `qos_write_latency` | B | `<rollup>_over_time` per series, then the per-claim sum. `write_latency_us` | same |
| `qos_read_data` | B | `<rollup>_over_time` per series, then the per-claim sum. `read_bytes_per_sec` (bytes/s, verbatim) | same |
| `qos_write_data` | B | `<rollup>_over_time` per series, then the per-claim sum. `write_bytes_per_sec` | same |
| `qos_policy_fixed_max_throughput_iops` | C — ceiling | `max_iops` on the edge and `data.qos.max_iops` on the PVC node, joined on the `(ontap_cluster, svm, policy_group)` triple — cluster and svm from hop A, policy group from hop B. Policy identity read as `name` with a `policy_group` fallback; smallest value on a duplicate triple | No ceiling (never `0`). An edge carries a ceiling only alongside a measurement; the PVC node's `data.qos` needs only a resolved policy group. A volume in no policy group gets none — another group's figure is never borrowed |
| `qos_policy_fixed_max_throughput_mbps` | C | `max_bytes_per_sec` (edge) and `data.qos.max_bytes_per_sec` (PVC node) = mbps × 1048576 (the one converted value, so it shares the unit of `read_bytes_per_sec`) | same |
| `aggr_new_status` | — | Aggregate `data.health` (`online` if sample is `1`, else `degraded`; omitted if no series) | Attribute omitted |
| `aggr_space_used` | — | Aggregate `data.usage.used_bytes` | `usage` incomplete / omitted |
| `aggr_space_total` | — | Aggregate `data.usage.capacity_bytes` | same |
| `node_new_status` | — | Controller `data.health` (same mapping as aggregate) | Attribute omitted |
| `node_labels` | — | Controller `data.hardware` `{model, serial, version, vendor, location}` from like-named labels. Info series: sample value discarded | Attribute omitted |
| `node_cpu_busy` | — | Controller `data.perf.cpu_busy_pct` (percent, verbatim) | Field omitted |
| `node_total_ops` | — | `data.perf.total_ops` | Field omitted |
| `node_total_latency` | — | `data.perf.total_latency_us` | Field omitted |
| `node_total_data` | — | `data.perf.total_bytes_per_sec` | Field omitted |

Coverage warnings (each gated on its **own** family having been read):
`netapp_volume_join_miss` (hop A miss or empty `aggr`; under a **storage-rooted**
request it counts only claims that matched at least one series, so a FlexGroup
still reports while a claim off the rooted components — which the request never
asked about — does not), `netapp_qos_join_miss` (edge drawn, no QoS match). No
warning for a missing ceiling — a volume in no policy group is normal.

### io_rollup

`GET /v1/storage-graph` takes an optional `io_rollup` of `last` (the default), `max` or `avg`. It selects the range function of the six hop-B queries and of nothing else. Absent and empty values are `last`. An unrecognised value, or two different values, is 400 `invalid_scope`, validated after the root. `GET /v1/graph` ignores the parameter and always renders `last_over_time` for these six. `GET /v1/k8s-graph` reads no Harvest.

Each series is reduced over the whole window first. The reader then discards non-empty `lun` rows, keeps one zone per workload and sums the reduced values per claim, the same steps it runs under `last`. A tier total is that sum. Under `max` the tier is the sum of the per-claim peaks, which can exceed the peak the tier itself carried at one instant. Latency under `avg` is the unweighted mean of the series, not a mean weighted by ops. A series present for only part of the window is averaged over the samples it has; the rest of the window is not counted as zero.

Ceilings (`qos_policy_fixed_max_throughput_iops`, `qos_policy_fixed_max_throughput_mbps`), aggregate and controller gauges, controller performance counters and kubelet usage stay `last_over_time`.

The scoped query for FlexVols `v_b` and `v_a` over a 5-minute window is what `RenderQoSVolumeScopedRollup` emits. Volumes are sorted, so the matcher is `v_a|v_b`. The other five families keep that matcher and window and substitute the metric name. `<rollup>` is `last`, `max` or `avg`:

```promql
<rollup>_over_time(qos_read_ops{volume=~"v_a|v_b"}[5m])
<rollup>_over_time(qos_write_ops{volume=~"v_a|v_b"}[5m])
<rollup>_over_time(qos_read_latency{volume=~"v_a|v_b"}[5m])
<rollup>_over_time(qos_write_latency{volume=~"v_a|v_b"}[5m])
<rollup>_over_time(qos_read_data{volume=~"v_a|v_b"}[5m])
<rollup>_over_time(qos_write_data{volume=~"v_a|v_b"}[5m])

last_over_time(qos_read_ops{volume=~"v_a|v_b"}[5m])
max_over_time(qos_read_ops{volume=~"v_a|v_b"}[5m])
avg_over_time(qos_read_ops{volume=~"v_a|v_b"}[5m])
```

### io_delta

`GET /v1/storage-graph` takes an optional `io_delta` of `true` or `false` (default `false`; absent and empty values are `false`; a repeated identical value is one value). Any other value, or two different values, is 400 `invalid_scope`, validated after `io_rollup`. `GET /v1/graph` and `GET /v1/k8s-graph` ignore it. Without it (or with `false`) every query and body is byte-identical to before.

With `io_delta=true` the six hop-B families are read a second time as the **end-minus-start** change of each series. For FlexVols `v_b` and `v_a` over a 5-minute window, `RenderQoSVolumeScopedDelta` emits:

```promql
last_over_time(qos_read_ops{volume=~"v_a|v_b"}[5m]) - last_over_time(qos_read_ops{volume=~"v_a|v_b"}[5m] offset 5m)
```

and the same for `qos_write_ops`, `qos_read_latency`, `qos_write_latency`, `qos_read_data` and `qos_write_data`. The left operand is each series' last sample in the window; the right is its last sample in the equally long span ending at `start`, which is what `io_rollup=last` reads for the window ending at `start`. The two operands share every label but `__name__`, which arithmetic matching ignores, so the subtraction is one-to-one. It is standard PromQL (`last_over_time`, `offset`, `-`), so any Prometheus-compatible Harvest store serves it, and it is two rollups of one selector, not a join of two families. It is deliberately not `delta()`, which extrapolates in Prometheus and reads the sample before the window only within the staleness interval in VictoriaMetrics.

The delta is independent of `io_rollup`: it is always the last value at `end` minus the last value at `start`, so under `io_rollup=max` an edge carries the peak beside the end-to-start change. The query form never changes with the rollup.

**Where the change appears.** The reader first keeps a workload's delta rows only when the delta read returned exactly the series the measurement read returned for that workload (its ONTAP cluster, `volume`, `lun` and family, across every `svm` and every zone; label sets compared without `__name__`), and drops the workload's delta otherwise — see **Absence**. It then runs its normal steps over the kept rows: non-empty `lun` rows are discarded, one zone is kept per workload, only rows on the claim's own filer count, and values are summed per claim. The result rides on the claim's measurement as `read_ops_delta`, `write_ops_delta`, `read_bytes_per_sec_delta`, `write_bytes_per_sec_delta` on every `storage-flow` tier (summed and split exactly like the flow weights) and `read_latency_us_delta`, `write_latency_us_delta` on the claim-level `svm-pvc` edge only. Each is signed, in the unit of its base field; `0` means unchanged.

**Absence.** A series with no sample in the span before `start` (created inside the window, a gap, or `start - window` older than retention) has no delta; its field is omitted, never `0`. A series whose labels changed between `start` and `end` (a policy group moved, an `svm` label added or renamed, a poller relabelled or re-zoned) is not dropped by the query: the OLD series has samples on both sides of `start`, so the upstream returns its stale change, while the new series has no start sample. The reader discards it: when any series of a workload appeared inside the window without a start value, the whole workload contributes no delta. That includes a second poller, of any zone, that started scraping the workload mid-window, even when the claim's own zone has a valid change, and a Harvest exporter restart that changes its scrape labels (`instance`, `pod`), which removes the delta of every workload on that poller for any window spanning the restart; the start value of the whole workload is then unknown. The check cannot see every stale change: a FlexVol renamed to another name the claim still matches, an ONTAP cluster or `lun` rename, a label that moved away before `start` and back inside the window, or a measurement served from the 60-second result cache before a relabel landing just before `end` still pass the old series' change. The workload's measurement is still read, and the check is per workload and family, so the claim's other workloads and families keep their deltas. A claim sums only the workloads that have a delta, so a claim with two workloads, one new, carries a partial change. A tier change sums only the claims that carry one, so it is not the tier's end weight minus its start weight when a claim appeared inside the window. A delta never creates a measurement, and the policy pick, the ceiling and the `netapp_*_join_miss` signals read the measurement rows only.

**Cost.** Each delta query scans twice the window (`2w`), and the retention of the Harvest store must cover `start - w`. A delta query renders the `volume` alternation twice, so the delta read chunks the same scope with **half** the byte budget (`--netapp-qos-scope-batch-bytes`), at most 100 values per alternation as always. A scope that fits one measurement chunk can therefore split into two delta chunks. The extra queries are issued in the same wave under the same concurrency limit, merged in chunk order, and fail the build on error like every storage-build query: `+6` queries per delta chunk, none when no FlexVol matched. They reuse the family name, so self-metrics and the `upstream query failed: <family>` message carry the family only; the query text, truncated to 2 KiB, is on the query span and in the `promql query failed` log line. They are not counted in the per-family series tally (`RawSeriesCount` / `largest_leg`), which keeps describing the measurement read.

## kubelet (2)

OPTIONAL (log-and-continue) on `/v1/graph`; `/v1/storage-graph` and `/v1/k8s-graph` fail the build on a query error. Namespaced — `?cluster=` / `?namespace=` /
`?az=` / `?env=` all apply.

| Metric | Graph role | Labels read | Empty vector |
|---|---|---|---|
| `kubelet_volume_stats_used_bytes` | PVC `data.usage.used_bytes` | `cluster`, `namespace`, `persistentvolumeclaim` | `usage` incomplete / omitted |
| `kubelet_volume_stats_capacity_bytes` | PVC `data.usage.capacity_bytes` | same | same |

Per-field independent: a used-only or capacity-only result still populates
what it can.

## cAdvisor and node_exporter

`build.ResolveNodePodUsage` reads one node's pods and their CPU, memory and
network over a time range, plus the node's own whole-machine use. It is a Go
API for embedders, and its time series have no HTTP route. **No graph build
issues any of these queries**: they sit outside the inventory above, every fan-out count and the
store check under [Verifying the store](#verifying-the-store).

The eight usage queries belong to the `kubelet` family, so they are routed by
`az` like the volume stats and need no routing-table edit. They are **range**
queries (`/api/v1/query_range`) evaluated at the request's step. Each takes the
request's `az` / `env` / `cluster` and `node="<node>"` as matchers, rendered
after its fixed selector. The pod set is discovered by one
[label query](upstream-backend-routing.md#label-query) on `kube_pod_info`.

| Logical query | Issued expression (`W` = lookback, `M` = `az`, `env`, `cluster`, `node` matchers) |
|---|---|
| `container_cpu_usage_seconds_total` | `sum by (namespace,pod) (rate(container_cpu_usage_seconds_total{container!="",container!="POD",namespace!="",pod!="",M}[W]))` |
| `container_memory_working_set_bytes` | `sum by (namespace,pod) (max by (namespace,pod,container) (max_over_time(container_memory_working_set_bytes{container!="",container!="POD",namespace!="",pod!="",M}[W])))` |
| `container_network_receive_bytes_total` | `sum by (namespace,pod) (rate(container_network_receive_bytes_total{namespace!="",pod!="",M}[W]))` |
| `container_network_transmit_bytes_total` | the same over `container_network_transmit_bytes_total` |
| `node_root_cpu_usage` | `sum by (node) (rate(container_cpu_usage_seconds_total{id="/",M}[W]))` |
| `node_root_memory_working_set` | `max by (node) (max_over_time(container_memory_working_set_bytes{id="/",M}[W]))` |
| `node_root_network_receive` | `sum by (node,interface) (rate(container_network_receive_bytes_total{id="/",interface!~"lxc.*",M}[W]))` |
| `node_root_network_transmit` | the same over `container_network_transmit_bytes_total` |

The four `node_root_*` names are logical: every self-metric, span and error
carries them, and the issued metric is the cAdvisor series shown. `W` is the
larger of the step and the request's minimum lookback (default 2m). On
VictoriaMetrics `rate` also uses the last sample before the lookback, so a
one-minute cAdvisor scrape leaves no gaps under the default. Prometheus needs
two samples inside it, which a one-minute scrape meets only without jitter or
a missed scrape: scrape every 30 s or less, or raise the minimum lookback.

- **CPU** sums each application container's rate. The pause container
  (`container="POD"`) and the pod-level cgroup (`container=""`) are excluded,
  because the pod cgroup already contains its containers.
- **Memory** is the sum of each application container's **peak** working set
  within the lookback, not an instantaneous value.
- **Network** exists only on the pod sandbox series (`container=""` under
  containerd, `container="POD"` under CRI-O), so the network queries carry no
  container matcher. A host-network pod's sandbox reads the node's interfaces,
  so its network series are withheld: `host_network="true"` on any
  discovered `kube_pod_info` row marks the pod.
- **The node** comes from the root cgroup (`id="/"`), so it includes the
  kubelet and system daemons. Its network stays **per interface**: CNI
  host-side interfaces (`cali*`, `cilium_*`, `cni0`, `flannel.1`, `tunl0`,
  `vxlan.calico`) carry the same pod traffic as the physical NIC, so a sum over
  all of them double counts.
- **Cilium pod endpoints are left out.** Every interface whose name starts with
  `lxc` (Cilium's host-side end of each pod endpoint, and `lxc_health`) is
  excluded by the node network queries' `interface!~"lxc.*"` matcher and again
  by the reader. Its traffic is the pod's own network series, and one stream
  per pod endpoint would otherwise count toward the series bound. The rule is
  a name prefix: any other interface named `lxc*`, such as an LXC bridge
  `lxcbr0`, is left out too. No other CNI's per-pod interfaces are excluded,
  so Calico `cali*` still counts one stream per pod name.
- **Restarts.** A recreated container or sandbox is a new series with its own
  counter, so no point reads a cumulative total across the recreation. On
  VictoriaMetrics a step whose lookback spans the recreation can read up to the
  sum of both incarnations' rates, for at most one lookback.

**Labelling prerequisites.** The per-pod series (CPU, memory, network) must
carry `cluster`, the configured `az` / `env` labels, `node`, `namespace` and
`pod`. The root-cgroup series (`id="/"`) carry no `namespace` or `pod` and need
`cluster`, `az` / `env` and `node` only. The kubelet's
`/metrics/cadvisor` endpoint emits `namespace`, `pod`, `container`, `id` and
`interface` itself; `node` comes from the scrape job's relabelling (for
example `__meta_kubernetes_node_name` to `node`), and `cluster` / `az` / `env`
from the same external labels the other kubelet series carry. A series missing
one matches no query. Three further prerequisites:

- `kube_pod_info` must carry its stock `uid` and `host_network` labels. A row
  without a `uid` is ignored: its pod is listed only if a usage series names it,
  and then without UIDs, network series or a host-network mark. Without
  `host_network` a host-network pod is not recognised, and the node's interfaces
  are reported as that pod's network.
- The series names assume the kubelet's built-in cAdvisor collector. With the
  `PodAndContainerStatsFromCRI` feature gate on, `/metrics/cadvisor` is served
  from the container runtime, whose series and labels are unverified: this is
  an unsupported configuration. A miss of both pod CPU and pod memory surfaces
  as `build.ErrNoUsageSeries`; a miss of only one of them, or of pod network,
  goes silently empty.
- The node figures need the root cgroup (`id="/"`) exported with the same
  relabelling. On some cgroup v2 hosts the root-cgroup memory series is absent
  or differs from the cgroup v1 figure: an absent one leaves node memory empty
  while CPU and network still answer, and a differing one is returned as
  reported.

The lookup then reports:

| Outcome | When |
|---|---|
| `build.ErrNodeNotObserved` | no `kube_pod_info` row and no pod or node cAdvisor series names the node: a mistyped `cluster` / `az` / `env` / `node`, a zone no backend declares, or an absent node |
| `build.ErrNoUsageSeries` | `kube_pod_info` lists pods on the node, but neither the pod CPU nor the pod memory query matched a series: the cAdvisor series are missing from the `kubelet` store or lack a label above |

A missing root cgroup or missing network series alone is not an error: those
series are returned empty. Any discovery or usage query failure fails the
lookup, as does a usage query returning more series than the request's bound
(default 1000). Every pod
name seen over the range counts, and so does every node interface: Calico and
Cilium give each pod its own host-side interface. The bound is checked in a
fixed query order, so the error always names the same query.

With `ResolveApplications` set, an upstream error on the Application queries
does not fail the lookup: every `PodUsage.Application` is left empty,
`NodePodUsage.ApplicationsDegraded` is set and one Warn names the query. Those
queries are the graph's controller chain, with the same Application source
(`NodePodUsageRequest.ApplicationSource`), so they need the same allowlist entry
per controller kind (`deployments`, `statefulsets`, `daemonsets`, `replicasets`,
`jobs`, `cronjobs`): `[app.kubernetes.io/instance]` in
`--metric-labels-allowlist` for the default `label` source, or
`[argocd.argoproj.io/tracking-id]` in `--metric-annotations-allowlist` for
`annotation`; a kind not allowlisted
resolves no Application, with no error and no degrade marker.

To check a store, every name should appear with a `node` label:

```promql
count by (__name__) ({__name__=~"container_cpu_usage_seconds_total|container_memory_working_set_bytes|container_network_receive_bytes_total|container_network_transmit_bytes_total", node!=""})
count(container_cpu_usage_seconds_total{id="/", node!=""})
```

### Pressure series (opt-in)

With `ResolvePressure` set, four more range queries run on the same grid, with
the same matchers. They read cAdvisor's pressure and CFS period counters and
node_exporter's pressure counters, so the
[requirements](#requirements) of the node detail apply. With the opt-in off none
of these series is read.

| Logical query | Signals, merged by a `signal` label |
|---|---|
| `node_usage_cpu_pressure` | pod `waiting` and `stalled`; node waiting; the highest raw pod CPU waiting counter |
| `node_usage_memory_pressure` | pod and node `waiting` and `stalled` |
| `node_usage_io_pressure` | pod and node `waiting` and `stalled` |
| `node_usage_cpu_throttling` | per pod, the throttled share of CPU periods of the most throttled of its containers and its own cgroup |

- A pod ratio is `max by (namespace,pod) (rate(container_pressure_<r>_<k>_seconds_total{container="",image="",namespace!="",pod!="",M}[W]))`:
  the pod's own cgroup, never a sum over its containers. A node ratio is
  `max by (node) (rate(node_pressure_<r>_<k>_seconds_total{M}[W]))`. There is no
  node CPU `stalled`, which the kernel does not define for a whole machine.
- Points are returned as the store gives them, so scrape timing can put a ratio
  slightly above 1. The node detail caps its ratios at 1; these series do not.
- `NodePodUsage.NodePressure.Status` and `PodPressureStatus` read `available`,
  `absent` or `failed`, and the pod status also `all_zero`
  (every pod's raw CPU waiting counter read 0).
- A failed pressure query does not fail the lookup: what the other queries read
  is kept and the status is `failed`. A failed throttling query marks the pod
  status only. A context that ended still fails the call.
- The series bound applies to each signal of a pressure query on its own, after
  the eight usage queries are checked. Pressure series add no pod and do not
  make a node observed.

To check a store for the pressure and CFS period series, run the node detail's
[check queries](#check-queries).

## Node detail

`GET /v1/node-detail` (in Go, `build.ResolveNodeDetail`) summarises one node over
one window from instant queries. It is not a graph build: it reads no `ALERTS`,
Harvest or service-graph series. The pod list comes from one
[label query](upstream-backend-routing.md#label-query) on `kube_pod_info`; the
other twelve queries are listed under
[Node detail query](upstream-backend-routing.md#node-detail-query). Beside them
it reads the pods' controllers for their ArgoCD Application, see
[Pod Applications](#pod-applications).

`M` stands for the request's `az`, `env`, `cluster` and `node` matchers.
`<r>` is `cpu`, `memory` or `io`, and `<k>` is `waiting` or `stalled`.

| Series | Selector | Read for |
|---|---|---|
| `kube_pod_info` | `M` | the pod list, UIDs, `host_network`, and each pod's direct controller (`created_by_kind`, `created_by_name`) |
| `kube_node_status_capacity` | `resource=~"cpu\|memory",M` | node capacity (kube-state-metrics, `ksm` family) |
| `container_cpu_usage_seconds_total` | pod containers: `container!="",container!="POD",namespace!="",pod!="",M` | pod CPU |
| | `id="/",M` | node CPU |
| | `M` | which steps cAdvisor covered |
| `container_memory_working_set_bytes` | pod containers, as above | pod memory |
| | `id="/",M` | node memory |
| | `M` | the number of samples a step should hold |
| `container_pressure_<r>_<k>_seconds_total` | pod cgroup: `container="",image="",namespace!="",pod!="",M` | pod PSI |
| | pod containers, as above | container PSI |
| `container_cpu_cfs_periods_total`, `container_cpu_cfs_throttled_periods_total` | pod containers and the pod cgroup: `container!="POD",namespace!="",pod!="",M` | CPU limit throttling |
| `node_pressure_{cpu,memory,io}_waiting_seconds_total`, `node_pressure_{memory,io}_stalled_seconds_total` | `M` | node PSI, and the weight of every figure under pressure |

All but the capacity read belong to the `kubelet` family, except the pod list
and the controller reads (`ksm`). **node_exporter must be ingested into the same store as cAdvisor**: the
figures under pressure multiply the two inside one query. `image=""` keeps out
containerd's pause container, which also has `container=""`.

### Pod Applications

Each listed pod that resolves an ArgoCD Application carries it as `application`,
by the same rules and the same `--application-source` as the graph. The body
does not report the controller. The direct controller comes from the pod list's
`created_by_kind` / `created_by_name`, so no `kube_pod_owner` query is issued; a
pod with both empty or `<none>`, or known only from usage series, has none.

The controller reads are by name, at most 100 names per query, in at most two
rounds beside the figure reads, evaluated at `end` over the window plus one
lookback (the span the pod list covers): the ReplicaSet and Job owners, the
controller families of the selected Application source, and the Deployments and
CronJobs guessed from the ReplicaSet and Job names, then in a second round those
the guess missed. None is issued when `kube_pod_info` places more than 1000 pods
on the node.

A failed read of a label family is named `application_labels` in `failed_inputs`,
and the pods whose Application depends on that family have none: a failed Job
family also stops the Job → CronJob hop. When any other controller read fails,
an annotation family included, no pod carries `application` and `failed_inputs`
names `controllers`. Neither changes a figure or fails the request.

### Requirements

- **Pod and container PSI** come from the kubelet's `/metrics/cadvisor`. The
  `KubeletPSI` feature gate is on by default from Kubernetes 1.34 (beta) and
  locked on from 1.36 (GA). The node needs Linux 4.20 or later, cgroup v2 and a
  kernel built with `CONFIG_PSI=y`. Some distributions build PSI in but leave it
  off until the kernel is booted with `psi=1`
  ([Kubernetes PSI reference](https://kubernetes.io/docs/reference/instrumentation/understand-psi-metrics/)).
  On 1.34 and 1.35 a kubelet whose kernel collects nothing exports zeros, which
  the answer reports as `all_zero`.
- **Node PSI** comes from node_exporter's `pressure` collector, which is enabled
  by default.
- **Labels.** cAdvisor and node_exporter series need `cluster`, the configured
  `az` / `env` labels and `node`. node_exporter does not add `node` by itself,
  and several charts do not add it either (see below). cAdvisor series also need
  `namespace`, `pod`, `container`, `image` and `id` as the kubelet emits them.
- **kube-state-metrics** provides `kube_pod_info` (with `host_network`) and
  `kube_node_status_capacity`.

Without the pressure series the route still answers, and its status fields say
what is missing.

### Chart defaults

Read from each chart's default values and templates; a later version may differ.
Apply a change, then run the [check queries](#check-queries).

| Chart and version read | What its defaults do | What to change |
|---|---|---|
| kube-prometheus-stack 96.11.0 | `kubelet.serviceMonitor.cAdvisorMetricRelabelings` ends with a rule that drops every cgroup series without a `pod` (`sourceLabels: [id, pod]`, `regex: '.+;'`). The root cgroup goes with them, so node CPU and memory usage, `share`, `unattributed_share` and `utilization_under_pressure` are absent | Copy the list into your values and change that regex to `'/.+;'`, which keeps `id="/"`. A list in your values replaces the whole default |
| | The node-exporter ServiceMonitor has no relabeling, so its series carry no `node` and node PSI is `absent` | Add to `prometheus-node-exporter.prometheus.monitor.relabelings`: `sourceLabels: [__meta_kubernetes_pod_node_name]`, `targetLabel: node` |
| victoria-metrics-k8s-stack 0.102.0 | `kubelet.vmScrape.spec.metricRelabelConfigs` has `labeldrop` with `regex: (id\|name)`, applied to the cAdvisor scrape. No series carries `id="/"`, so the node figures listed above are absent; cgroups that differed only by `id` also merge into one series, which can distort pod memory usage | Set `kubelet.vmScrapes.cadvisor.spec.metricRelabelConfigs` to the default list without `id` |
| | The node-exporter scrape adds no `node` label (the VictoriaMetrics operator sets it for node targets, not for pod targets) | Add a `relabelConfigs` entry from `__meta_kubernetes_pod_node_name` to `node` under `prometheus-node-exporter.vmScrape.spec.endpoints` |
| | The kube-state-metrics scrape has `labeldrop` with `regex: (uid\|container_id\|image_id)`, so `uids` is empty. The graph routes identify pods by `uid` | Remove `uid` from that rule |
| OpenShift monitoring (cluster-monitoring-operator, commit `6471cbc`) | The kubelet ServiceMonitor drops nothing this route reads | Nothing |
| | node_exporter runs with the `pressure` collector, but the ServiceMonitor puts the node name in `instance` and adds no `node`. The operator manages that object, so it cannot be edited | Where the series leave the platform, copy `instance` to `node` for `job="node-exporter"`, for example with `writeRelabelConfigs` on remote write (not verified here) |
| | The nodes may boot with PSI off. Red Hat documents enabling it with a `MachineConfig` that adds `psi=1` (OpenShift 4.21) | Check `/proc/cmdline` on a node |
| Grafana k8s-monitoring 4.6.4 | The cAdvisor allow list has no `container_pressure_*`, so both pod and container PSI are `absent` | `clusterMetrics.cadvisor.metricsTuning.includeMetrics: ["container_pressure_.*"]` |
| | `dropEmptyContainerLabels` and `dropEmptyImageLabels` drop the CPU, memory and pressure series whose `container` or `image` is empty: the pod cgroup's pressure and the root cgroup | Set both to `false` under `clusterMetrics.cadvisor.metricsTuning` |
| | The Linux host allow list has no `node_pressure_*`, and node_exporter series name the node in `instance` only | `hostMetrics.linuxHosts.metricsTuning.includeMetrics: ["node_pressure_.*"]`, and copy `instance` to `node` in `hostMetrics.linuxHosts.extraMetricProcessingRules` |

None of these charts adds `az` or `env`; set them as external labels.

### Check queries

Replace the four matcher values (and the `az` / `env` label names, if
configured otherwise). Each should return a number; an empty result means the
series is not in the store under those labels. The last two CPU period counts
are also empty on a node where nothing has a CPU limit.

```promql
count(kube_pod_info{az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(kube_node_status_capacity{resource=~"cpu|memory",az="zone-a",env="prod",cluster="c1",node="worker-1"})

count(container_cpu_usage_seconds_total{container!="",container!="POD",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(container_cpu_usage_seconds_total{id="/",az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(container_memory_working_set_bytes{container!="",container!="POD",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(container_memory_working_set_bytes{id="/",az="zone-a",env="prod",cluster="c1",node="worker-1"})

# Pod PSI: the pod's own cgroup.
count(container_pressure_cpu_waiting_seconds_total{container="",image="",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(container_pressure_cpu_stalled_seconds_total{container="",image="",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(container_pressure_memory_waiting_seconds_total{container="",image="",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(container_pressure_memory_stalled_seconds_total{container="",image="",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(container_pressure_io_waiting_seconds_total{container="",image="",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(container_pressure_io_stalled_seconds_total{container="",image="",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})

# Container PSI.
count(container_pressure_cpu_waiting_seconds_total{container!="",container!="POD",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(container_pressure_cpu_stalled_seconds_total{container!="",container!="POD",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(container_pressure_memory_waiting_seconds_total{container!="",container!="POD",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(container_pressure_memory_stalled_seconds_total{container!="",container!="POD",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(container_pressure_io_waiting_seconds_total{container!="",container!="POD",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(container_pressure_io_stalled_seconds_total{container!="",container!="POD",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})

# Node PSI (node_exporter).
count(node_pressure_cpu_waiting_seconds_total{az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(node_pressure_memory_waiting_seconds_total{az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(node_pressure_memory_stalled_seconds_total{az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(node_pressure_io_waiting_seconds_total{az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(node_pressure_io_stalled_seconds_total{az="zone-a",env="prod",cluster="c1",node="worker-1"})

# CPU limit throttling.
count(container_cpu_cfs_periods_total{container!="POD",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})
count(container_cpu_cfs_throttled_periods_total{container!="POD",namespace!="",pod!="",az="zone-a",env="prod",cluster="c1",node="worker-1"})
```

## Reading a node detail

A node detail is evidence, not a verdict. PSI (pressure stall information) says
**who waited, not who caused it**. `waiting` is the share of time in which at
least one task waited for the resource, `stalled` the share in which every
non-idle task did. A waiting ratio of 0.2 means held up a fifth of the time.
The node's ratio is neither the sum nor the maximum of its pods': in a
measurement on an 8-core machine, one container limited to 0.5 CPU raised the
machine's CPU waiting to 0.74, and adding four unlimited busy loops lowered it to
0.25.

### Where each PSI series ends up

| PSI series | Read from | Fields it feeds |
|---|---|---|
| `node_pressure_<r>_waiting_seconds_total` | node_exporter | node `psi.waiting`, `psi.waiting_peak`; the weight of every `..._under_pressure` figure, and through it `share`, `unattributed_share` and `utilization_under_pressure` |
| `node_pressure_{memory,io}_stalled_seconds_total` | node_exporter | node `psi.stalled` |
| `container_pressure_<r>_waiting_seconds_total` | cAdvisor, pod and container rows | pod and container `psi.waiting` and `psi.waiting_under_pressure`; `other_waiting_pods` from the pod rows; the raw CPU counter gives `all_zero` |
| `container_pressure_<r>_stalled_seconds_total` | cAdvisor, pod and container rows | pod and container `psi.stalled` and `psi.stalled_under_pressure` |

### Four cases

"Under pressure" means weighted by the node's waiting at each step, so it
describes the moments in which work waited.

| Case | Figures that identify it |
|---|---|
| One pod takes most of the node and hurts others | the node's `psi.waiting` or `psi.waiting_peak` high and `utilization_under_pressure` near 1; that pod's `share` high; its `other_waiting_pods` above 0; other pods' `psi.waiting_under_pressure` high |
| Too many pods on the node | `utilization_under_pressure` near 1, no pod with a large `share`, many pods waiting, so `other_waiting_pods` is high on all of them |
| A pod held back by its own CPU limit | the node's CPU `psi.waiting` high while `utilization_under_pressure` is low; that pod's `throttled_under_pressure` high; its `other_waiting_pods` 0 when it is the only such pod; other pods throttled at the same time are counted too |
| A daemon outside any pod | `utilization_under_pressure` near 1 and `unattributed_share` high while every pod's `share` is small. A pod whose usage series are missing also counts as unattributed |

`usage_under_pressure` above `usage` means that the pod used more while the node
waited; pods that were held up can show that too. A pod that is large all the
time shows no difference or a slightly lower value, so judge it by its `share`. A
lower value together with a small `share` and a high `psi.waiting_under_pressure`
is a pod that was pushed aside.

### Fields

`node` carries `cluster` (the `<az>-<env>-<cluster>` identity), `name`,
`psi_status` and `cpu`, `memory`, `io`. Each of `pods[]` carries `namespace`,
`name`, `uids`, `host_network`, `cpu`, `memory`, `io` and `containers[]`
(`name`, `cpu`, `memory`, `io`, each holding only `psi`). Beside them the body
carries `apiVersion`, `pod_psi_status`, `container_psi_status`,
`waiting_threshold` and, when a read failed, `failed_inputs`. A pod also carries
`application` when it is known. Pods are ordered
by namespace and name, which is not a ranking. A figure that is not known is
absent, never `null` or 0.

| Field | On | Meaning |
|---|---|---|
| `psi.waiting`, `psi.stalled` | node, pod, container | mean over the window. The node has no CPU `stalled` |
| `psi.waiting_peak` | node | the highest step |
| `psi.waiting_under_pressure`, `psi.stalled_under_pressure` | pod, container | the same, weighted by the node's waiting |
| `usage`, `usage_under_pressure` | node and pod `cpu` (cores), `memory` (working-set bytes) | mean, and weighted mean. Time in which a pod has no sample counts as 0; steps with no cAdvisor data for the node at all are left out |
| `share` | pod `cpu`, `memory` | the pod's `usage_under_pressure` over the node's |
| `unattributed_share` | node `cpu`, `memory` | 1 minus the pods' shares, at least 0 |
| `capacity`, `utilization_under_pressure` | node `cpu`, `memory` | the node's capacity, and `usage_under_pressure` over it |
| `throttled_under_pressure` | pod `cpu` | share of CFS periods in which the limit stopped the pod's most throttled container, or the pod itself when the limit is set on the pod. Absent for a pod without a limit |
| `other_waiting_pods` | pod | how many other listed pods had a `psi.waiting_under_pressure` of at least `waiting_threshold` (0.1) for that resource |

`psi_status` (node), `pod_psi_status` and `container_psi_status` read
`available`, `absent` (no series matched) or `failed`; the last two also
`all_zero`. Under any status but `available` the figures it covers are absent.
When the node's waiting for a resource is 0 throughout, there is nothing to
weigh by, so that resource's figures under pressure, shares and
`other_waiting_pods` are absent.

### I/O

For I/O there is pressure only: `psi` on the node, pods and containers, and
`other_waiting_pods`. The figures say that work waited for storage and whose
work it was, not which pod used the storage.

For the load of NetApp volumes, ask
`GET /v1/storage-graph?node=<name>&az=<az>&env=<env>&start=…&end=…`. Its limits:

- the figures are the last value in the window, unless `io_rollup=avg` or `max`
  is asked for;
- a volume that several pods mount is split evenly over them
  (`labels.attribution` = `split`), and only this node's pods are listed, so it
  does not say which pod used it;
- a FlexGroup volume has no aggregate and enters the chain at the SVM, and a
  volume that does not join a claim has no figure at all;
- `node=` is matched by name in every cluster of the selected zones;
- a pod that has since moved to another node is not listed; ask for it with
  `pod=<namespace>/<name>` instead of `node=`.

Use of a local disk is in neither route.

Not every wait for storage counts as I/O pressure. The kernel counts a task only
while it marks it as waiting for I/O (as of Linux 6.12): buffered reads and
writeback, on NFS too, and synchronous direct I/O on block devices are marked;
direct I/O on NFS, the wait for an NFS commit, and `io_getevents` (libaio) on any
storage are not. A pod working that way, as some databases do, can be held up
with an I/O `waiting` near 0. A high value is evidence; a low one is not proof.

### Limits

- **Coincidence, not cause.** The figures show what happened in the same
  minutes. There is no culprit or severity field.
- **Requests are not compared.** A pod that takes most of a node within its
  reservation reads like one far beyond it.
- **A pod reclaiming memory inside its own limit** may raise the node's memory
  pressure. A high memory `waiting` with `other_waiting_pods` of 0 on that pod is
  the available hint.
- **Steps.** Figures are computed over at most about 300 evaluation steps: 1
  minute up to a 5-hour window, 5 minutes for 24 hours, 1 hour for 7 days, 6
  hours for 30 days. A burst shorter than a step is averaged out, in
  `waiting_peak` too, which is the highest step's mean. A shorter window gives
  shorter steps, so ask for one to look for a short burst.
- **The newest part of a long window is missing.** Steps fall on multiples of
  their spacing, so a window can end up to one step early. Ask for a shorter
  window to see a fresh incident.
- **cAdvisor gaps.** Steps without any cAdvisor data are left out of every usage,
  pod and under-pressure figure, but not out of the node's `psi`. If cAdvisor was
  not scraped during the incident, the node shows the waiting while the pods and
  `utilization_under_pressure` look harmless. To check, compare
  `count_over_time(container_cpu_usage_seconds_total{id="/",...}[<window>])` with
  the window divided by the scrape interval. A gap also shifts figures at the
  steps next to it, in either direction: in a synthetic one-hour check by up to
  17 %, mostly by at most 11 %; over 24 hours all figures were exact on
  VictoriaMetrics. A node whose cAdvisor series began less than one step's
  lookback before the last step is answered as having no usage series.
- **Containers that restart every few minutes** are less exact on a Prometheus
  engine: over 24 hours it read one that restarted every 5 minutes 25 to 44 % off.
- **Capacity** comes from kube-state-metrics. A store without
  `kube_node_status_capacity` omits `capacity` and
  `utilization_under_pressure` only.
- **Stores.** When a zone's node_exporter and cAdvisor series sit in different
  `kubelet` stores, every figure under pressure is absent and the server logs a
  Warn. When several `kubelet` stores hold the node, each query takes the answer
  of the first one by name that has any: what only another store saw is missing,
  and two figures may cover different parts of the window.
- **Size.** A pod's container entry is about 400 bytes, so 900 containers add
  about 0.4 MB. One answer for a node with 300 pods is about 16 000 series in the
  query cache (`--query-cache-max-series`, default 100000); polling every 30 s
  keeps about two answers resident. At the bound of 1000 pods and 5000
  containers one answer is about 78 000 and pushes other results out; raise the
  budget if you poll nodes that large. More than 1000 pods or 5000 containers is
  refused (`too_many_series`), never truncated.
- **Cost.** A request that misses the cache starts 4 queries, and 9 more when the
  read of the missing steps returns. Up to 12 run at once, more than a third of
  one store's 32 concurrency slots, and they are heavier than a graph build's. The
  controller reads run beside them in up to two rounds. Their cost on a production store is unmeasured; `--max-window` bounds
  it.

## traces service-graph (3)

Never narrowed by request matchers. Skipped as a group when a **filtered**
build loaded neither pods nor services.

| Metric | Graph role | Empty / error |
|---|---|---|
| `traces_service_graph_request_total` | Trace-derived edges: `pod-calls-pod`, `pod-calls-service`. Also the source of on-demand `service-selects-pod` fan-out (with the EndpointSlice join). Denominator for `data.metrics.rate`. **Does not** exclude `edge_relation="link"` — those series still emit an edge | Query error fails the build. Empty vector ⇒ no call edges |
| `traces_service_graph_request_failed_total` | `data.metrics.error_rate` on measured edges. Joined to `_total` by **exact series identity** (minus `__name__`) | Omits `error_rate` (never `0`) |
| `traces_service_graph_request_server_seconds_bucket` | `data.metrics.p90_server_ms` (server-observed classic histogram). Read **raw** (no upstream `sum by`); joined by identity minus `le` | Omits `p90_server_ms` |

Labels read on the total series (the two RED series must carry the **same**
identity labels or they join nothing — logged as
`failed_total_label_set_mismatch` / `server_seconds_bucket_label_set_mismatch`):

- `cluster` — trace-source / **client-side** cluster. The server-side cluster
  is recovered by looking up `server_k8s_pod_uid` in the topology pod-UID index
- `client`, `server`
- `client_k8s_pod_uid`, `server_k8s_pod_uid`
- `edge_relation` — value `link` marks a span-link logical edge
  (`labels.relation="link"`); those series are excluded from the two RED
  selectors
- unknown-server peer-address ladder (checked in this order; first non-empty
  wins): `client_server_address`, `client_network_peer_address`,
  `client_net_peer_name`
- span-link broker derivation (always on, no knob): the mirrored SERVER-side
  peer labels `server_server_address`, `server_net_peer_name`,
  `server_dns_answers`, `server_server_port` — read on an `edge_relation="link"`
  series to derive the consumer side's broker node and mark the backing hop
  `labels.relation="transport"`. A collector that drops them still emits the
  `link` edge, but the `transport` marker is lost
- route-engine extras when `--route-store-dsn` is set: `client_dns_answers`
  (required to consult the engine), `client_server_port` / `client_net_peer_port`

`client_network_peer_port` is deliberately **not** read: the stable conventions
split the port into its own attribute, and a port takes part in neither peer
identification nor node naming.

`add_metric_suffixes` must stay on so the histogram is named
`..._server_seconds_bucket` (not `..._server_bucket`).

`data.metrics` (RED) is attached only when the edge is trace-derived, both
resolved endpoints are `type="pod"` or `type="service"`, the hop is not the
ingress-chain **entry** hop, and at least one contributing series is not
`edge_relation="link"`. No RED on: any `external` endpoint; synthesised edges
(`service-selects-pod`, ingress gateway-pod → backend, topology edges); an
all-link edge.

## ALERTS (1)

OPTIONAL (log-and-continue). The `alerts` family is the first **optional**
routing family: a table serving it on no backend is valid and the overlay is
off. `pending` alerts are excluded by the fixed `alertstate="firing"` selector.
The series takes `az`, `env` and `namespace` matchers but **never** `cluster`;
`namespace` renders in its or-absent form (`namespace=~"shop|"`) so the
namespace-less node / controller / aggregate alerts are not excluded upstream.

The leg is read with the MetricsQL `tlast_over_time(ALERTS{…}[w])`, so each series' sample value is its last-sample Unix timestamp. It has the same series selection as `last_over_time`; only the value differs. That value becomes the entry's `time` when its whole second lies inside `[start, end]`, and is omitted otherwise. Series that collapse into one `(name, severity)` entry keep the greatest timestamp, and when two backends serving `alerts` hold the same series, the cross-backend merge keeps the copy with the greater value rather than the first backend's.

**Portable fallback.** A store that rejects the read as an invalid query (`bad_data` — a plain Prometheus, which has no `tlast_over_time`) is asked once more, under the same query name, with `last_over_time(ALERTS{…}[w])`. Every alert still attaches and still feeds `data.status`; its value is the constant `1`, outside any real window, so no entry carries `time`. A dial, timeout or server error does not retry. Two costs on such a store: every build first issues the rejected query (errors are never cached), so `kube_state_graph_upstream_query_failures_total{query="ALERTS"}` and `kube_state_graph_upstream_backend_query_failures_total{backend}` each grow by one per build, and the client logs one ERROR (`promql query failed`) plus the build one Warn (the retry); and the fallback is per leg, so a mixed fleet — one Prometheus and one VictoriaMetrics `alerts` backend — fails the `tlast` fan-out as a whole and loses `time` on every alert.

Matching is label-set, most-specific kind first: `{namespace, pod}` → pod;
else `{namespace, persistentvolumeclaim}` → PVC; else `{aggr}` → aggregate
(it outranks `node` because the stock Harvest `aggr_*` series carry the
owning controller's `node` beside `aggr`); else `{node}` → Kubernetes node
**or** ONTAP controller. When `cluster` is
present it walks the Kubernetes identity ladder for kinds 1–2, and for `{cluster, node}` a Kubernetes identity hit matches the K8s node, a raw label
equal to a known ONTAP cluster matches the controller, and **both** is counted
ambiguous and attached to neither — a Kubernetes cluster and an ONTAP cluster
that share a raw name cannot be disambiguated from labels alone. Missing
`cluster` succeeds only when exactly one node of the eligible kind(s) matches.

**Zone agreement.** When an alert carries both configured `az` / `env` labels,
a candidate whose zone is known and different never matches it. A Kubernetes
object's zone is the pair its cluster identity was composed from; a NetApp
controller's or aggregate's is every pair its ONTAP cluster's entity-naming
Harvest series carried (`volume_labels`, `aggr_*`, `node_*`).
The check applies to the cluster-qualified aggregate and controller lookups
(a cluster-qualified Kubernetes lookup is already zone-exact through the
identity) and removes other-zone candidates BEFORE the missing-`cluster`
uniqueness test, so a same-named object in another zone neither absorbs an
alert nor makes it ambiguous. An unknown zone on either side never excludes.
It matters wherever one build holds several zones' objects or alerts — an
unfiltered `/v1/graph`, or a catch-all alerting or Harvest backend.

Operator precondition: the alerting store MUST stamp the same `az` / `env`
external labels as kube-state-metrics, or its alerts vanish under those
filters. `FamilyAlerts` is excluded from the `selector_family_empty` Warn — an
empty alert vector is the healthy estate.

| Metric | Graph role | Empty / error |
|---|---|---|
| `ALERTS` | `data.alerts` `[{name, state, severity, time}]` on pod / K8s node / PVC / netapp-node / netapp-aggr. Sorted by `(name, severity)`, omitted when empty. `time` is the last firing sample inside the window, in Unix epoch seconds ("last seen firing", not the activation time); it is omitted when it did not resolve | Attribute omitted; build succeeds |

`severity` is compared case-insensitively when the builder folds
`data.status`: `critical` → `critical`; `warning`, an empty value, or any
unrecognised value → `warning`; `info` and `none` have no effect. The same fold
treats NetApp `health="degraded"` and Kubernetes `ready_status="NotReady"` as
critical, and `ready_status="Unknown"` as warning. Worst wins; raw `data.perf`
never participates because performance thresholds belong in alert rules.

Eligible node kinds (`pod`, `node`, `pvc`, `netapp-node`, `netapp-aggr`) always
carry one of `normal`, `warning`, or `critical`. `normal` means only **no
negative signal was observed**; it is not proof that the `alerts` family or
every optional health series was available. Services, externals, SVMs, and
synthesised compound groups carry no `status` key.

## Probe (1)

| Metric | When issued | Role |
|---|---|---|
| `up` | `/readyz`; and during an **unfiltered** build whose topology parsed to zero pods and zero nodes | Distinguishes `outside_retention` from "upstream healthy, window empty". Never materialises nodes or edges |

## Not PromQL — also not graph-input metrics

These are sometimes confused with the catalog above:

| Input | Role |
|---|---|
| ClickHouse Istio route store (`--route-store-dsn` / `KSG_ROUTE_STORE_DSN`) | **Opt-in.** Resolves a global FQDN peer to a Kubernetes Service. Off by default; setting the DSN also **requires** `--router-check-bin` (the native Envoy `router_check_tool`) or the server refuses to start. A miss degrades to the existing `external` node and **never** fails a build. Not a VictoriaMetrics series |
| `kube_state_graph_*` | The API's **own** Prometheus self-metrics (`/metrics`). Not read as graph input |
| `kube_storageclass_info`, `kube_tridentvolume_info`, `kube_tridentbackend_info` | **No longer queried.** The StorageClass node type is gone; Trident CRS metrics are unused. See [`BREAKING.md`](BREAKING.md) |

## Edge type → source metric

| Edge type | Source |
|---|---|
| `pod-to-node` | `kube_pod_info` (`node` label) |
| `pod-mounts-pvc` | `kube_pod_spec_volumes_persistentvolumeclaims_info` |
| `pvc-to-netapp-aggr` | Harvest `volume_labels`, matching the stock `volume` label against a token derived from the PVC's `volumename` |
| `pod-calls-pod` | `traces_service_graph_request_total` |
| `pod-calls-service` | `traces_service_graph_request_total` (target resolved to a service node: `://` connection string, unknown-server peer, or route engine) |
| `service-selects-pod` | same total series + `kube_service_info` / `kube_endpointslice_*` (on-demand fan-out; not a raw series of its own) |
| `storage-flow` | Harvest hop A (claim → SVM / aggregate / controller) + `kube_pod_spec_volumes_persistentvolumeclaims_info` + `kube_pod_info`. Emitted only by `GET /v1/storage-graph` |

## Verifying the store

This checks the graph inputs. The series of the node detail and of the pressure
opt-in have their own [check queries](#check-queries).

Against centralised VictoriaMetrics:

```promql
# Every name the builder can query (55, `up` included). The eight Application
# families of the source that is not selected may be missing. The alternation is
# explicit on purpose: the useful answer is which name is MISSING from the
# output, and a `kube_.+` / `qos_.+` wildcard buries that under the hundreds
# of other series kube-state-metrics and Harvest publish.
count by (__name__) ({__name__=~"ALERTS|aggr_new_status|aggr_space_total|aggr_space_used|kube_cronjob_annotations|kube_cronjob_labels|kube_daemonset_annotations|kube_daemonset_labels|kube_deployment_annotations|kube_deployment_labels|kube_endpointslice_endpoints|kube_endpointslice_labels|kube_job_annotations|kube_job_labels|kube_job_owner|kube_node_info|kube_node_labels|kube_node_status_addresses|kube_node_status_condition|kube_persistentvolumeclaim_annotations|kube_persistentvolumeclaim_info|kube_persistentvolumeclaim_labels|kube_pod_container_info|kube_pod_info|kube_pod_owner|kube_pod_spec_volumes_persistentvolumeclaims_info|kube_replicaset_annotations|kube_replicaset_labels|kube_replicaset_owner|kube_service_annotations|kube_service_info|kube_service_labels|kube_statefulset_annotations|kube_statefulset_labels|kubelet_volume_stats_capacity_bytes|kubelet_volume_stats_used_bytes|node_cpu_busy|node_labels|node_new_status|node_total_data|node_total_latency|node_total_ops|qos_policy_fixed_max_throughput_iops|qos_policy_fixed_max_throughput_mbps|qos_read_data|qos_read_latency|qos_read_ops|qos_write_data|qos_write_latency|qos_write_ops|traces_service_graph_request_failed_total|traces_service_graph_request_server_seconds_bucket|traces_service_graph_request_total|up|volume_labels"})

# The one REQUIRED non-default KSM label.
count(kube_endpointslice_labels{label_kubernetes_io_service_name!=""})

# Harvest join key present on both hops. Compare a `volume` value here with a
# claim's `volumename` to check the configured derivation fits the estate.
count by (volume) (volume_labels)
count(qos_read_ops)
```

The code-side pins: `TestQueryDims_EveryQueryListed` fails if a `Query`
constant is missing from the dimension table; `TestReadTopology_FanOutLegCount`
fails if topology issues anything other than 37 queries when no claim matches a
Harvest volume, or 43 when one does, under either Application source.
`TestBuildStorage_FanOutLegCount` pins the
storage plan's by-reference fan-out the same way: 18 legs when nothing is
named, growing by exactly what the loaded pods, nodes and resolved owners name
— 25 / 27 / 27 with one
StatefulSet-, Deployment- or CronJob-owned pod, and 32 with every controller
kind present, 38 with one matched FlexVol added. With `io_delta=true` the same
rows issue 6 more queries for a one-chunk scope and none when no FlexVol
matched; the delta queries reuse the family names, so the distinct-family
counts above do not move.
`TestBuildStorage_FanOutLegCount_Hub` pins a storage seed: 11 families with no
candidate, 12 with a candidate naming no claim, 31 for one claim's full path.
