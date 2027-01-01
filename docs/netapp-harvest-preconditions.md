# Deployment preconditions — NetApp Harvest storage graph

This document is the install-side companion to the Harvest + kubelet table in
`README.md` and the complete catalog in
[`upstream-metrics.md`](upstream-metrics.md) — all 54 graph-input series plus
the `up` diagnostic probe.

## The join is derive-then-suffix, and needs no relabel rule

ONTAP volume names admit only letters, digits and `_`. A Kubernetes
PersistentVolume is named `pvc-<uuid>`. The two can therefore never be equal,
and the join is not a label equality:

```
kube_persistentvolumeclaim_info.volumename        (the bound PV name)
        │
        ▼  rewrite rules            (default: replace `-` with `_`)
   match token
        │
        ▼  suffix                   (the FlexVol name ends with the token)
volume_labels.volume  ==  qos_*.volume            (the ONTAP FlexVol name)
```

Both `volume_labels.volume` and `qos_*.volume` are **stock Harvest labels**. No
Prometheus relabel rule is required, and none is read: a rule that stamps a
PV-name label onto Harvest series is simply ignored.

The defaults resolve a stock Trident estate with no configuration at all.
Trident derives a FlexVol's name by prefixing the transformed PV name with its
backend's `storagePrefix`:

```
PV        pvc-8f0c1e2a-1234-5678-9abc-def012345678
FlexVol   trident_pvc_8f0c1e2a_1234_5678_9abc_def012345678
          └────────┘ the configured storagePrefix
```

The suffix comparison is what makes the prefix irrelevant — the backend never
needs to be told what `storagePrefix` is set to, and an estate running several
backends with different prefixes still resolves. A FlexVol named exactly the
token matches, because a value ends with itself. A clone or snapshot whose
name extends past the token (`trident_pvc_x_clone`) does not.

### Configuration

| Setting | Default | Meaning |
|---|---|---|
| `--netapp-volume-key-rewrite` / `KSG_NETAPP_VOLUME_KEY_REWRITE` | `-=_` | Ordered `<regex>=<replacement>` rules producing the match token from the PV name. Repeat the flag for several rules; the env form is semicolon-separated. Each entry splits on its FIRST `=`; a pattern needing a literal `=` writes `\x3d`. The first flag occurrence REPLACES the default list rather than appending to it |
| `--netapp-qos-scope-batch-bytes` / `KSG_NETAPP_QOS_SCOPE_BATCH_BYTES` | `8192` | Byte budget for one data-derived alternation — a scoped QoS query's `volume`, a `/v1/storage-graph` pod read's `pod`, or a storage-rooted `volume_labels` read's `aggr` / `cluster` / token set. A larger matched set is split across several queries. Independently of the budget, a literal alternation never carries more than 100 values (see `promql.MaxAlternationValues`); the suffix-mode token set is split by bytes alone |

An uncompilable pattern is a **startup failure**, never a silent fallback to
the defaults: a typo would otherwise resolve a different estate than the
operator declared. The comparison is always a suffix. Tokens are bucketed by
length and cost one lookup per Harvest series.

### Tuning loop

1. Deploy with the defaults. Nothing to configure for stock Trident + stock
   Harvest.
2. Read `netapp_volume_join_miss` from the build logs. Zero means the
   derivation covers the estate. Read it from `/v1/graph`: every
   `/v1/storage-graph` request is rooted, and its `volume_labels` read is
   restricted to that root or to the claims it reached, so it cannot report a
   derivation that fits no claim at all — see below.
3. If non-zero, look at what the filer actually calls its volumes:
   `count by (volume) (volume_labels)`, and compare with a claim's
   `volumename`. Adjust the rewrite rules.
4. Once step 2 reports zero, any legacy `volume_name` relabel rule may be
   deleted from the Prometheus scrape config. Leaving it installed is harmless.

## Hops and how they degrade

The join runs in three hops that degrade independently: hop A (`volume_labels`)
decides the graph's shape, hop B (the QoS workload families) decides whether the
edge carries measurements, hop C (the QoS fixed policy) whether the claim's PVC
node carries a ceiling (`data.qos`) and, on a measured edge, whether the edge
does too. A hop-B miss leaves a valid measurement-less edge — it never costs
the claim its storage topology.

The ceiling is resolved once per claim and copied to both places, so they can
never disagree. The two differ only in when they appear: the edge carries a
ceiling only alongside a measurement, while the PVC node carries `data.qos`
whenever the claim's policy group resolved one — including a FlexGroup claim
(no aggregate, hence no edge) and a claim whose edge carries no `metrics`. Both
still need hop B: the policy group is recovered from a matched workload series,
so a claim with no workload series at all has a ceiling in neither place.

Hop A and hop B are not independently *reachable*, though: hop B is issued only
for the FlexVol names hop A matched (see "The QoS read is scoped" below), so a
build where hop A matched nothing issues no hop-B query at all.

## Derivation blind spots (inherited by the graph)

1. **A FlexVol whose name embeds no PV name** under the configured derivation
   never joins: its claim keeps `volumename`, has no `svm`, and draws no
   `pvc-to-netapp-aggr` edge. This is what `netapp_volume_join_miss` counts.
2. **Trident "economy" drivers** pack many claims into one shared FlexVol (the
   PV maps to a qtree or LUN, not a volume), so no per-claim volume series
   exists. Per-claim I/O figures do not exist.
3. **FlexGroup volumes** span aggregates; the matched series carries an empty
   `aggr` label. No aggregate edge can be drawn. `svm` may still resolve, and so
   may the declared ceiling: the PVC node carries `data.qos` when one of the
   claim's workload series names a policy group the fixed-policy families hold,
   keyed on the ONTAP cluster the SVM pick landed on.
4. **Volumes with no QoS workload.** ONTAP does not collect a workload for every
   volume, so hop B can miss where hop A hit. The claim keeps its edge,
   aggregate, controller and `svm` and simply carries no `metrics` key. It has
   no `data.qos` either, since the policy group is recovered from a workload
   series; a claim whose only workload rows are LUN-level (a SAN backend) is
   the exception — its edge carries no `metrics` while its PVC node keeps
   `data.qos`.
5. **A FlexVol name matched from two zones or environments.** A claim PREFERS
   FlexVols of its OWN zone: when at least one matched `volume_labels` series
   agrees with the `az` / `env` pair its `kube_persistentvolumeclaim_info` series
   carries, only the agreeing series are candidates; when none agrees, every
   matched series is. A series disagrees only when BOTH sides carry a complete
   pair and the pairs differ, so a Harvest series with no `az` / `env` still
   competes for every claim. Two filers of
   ONE zone whose volume names both match a claim's token are still both
   candidates, and the claim joins the lexically-smallest
   `(ontap_cluster, aggr)` with no warning. FlexVol names derived from
   Kubernetes PV names (`pvc-<uuid>`) do not collide; a hand-chosen naming
   scheme that does is the operator's risk. Everything the claim resolves stays
   on the filer that pick landed on: the `svm` label, the QoS workloads that
   measure the edge, and the `(ontap_cluster, svm)` pair the throughput ceiling
   is keyed on all come from that filer's series alone. The excluded series
   still names its aggregate, controller and SVM for the owner vote and the
   storage inventory.

## ONTAP cluster and controller names must be unique across the estate

Every NetApp node id is qualified by its ONTAP cluster
(`netapp/<ontap_cluster>/…`), and a `/v1/storage-graph` request may select
several zones and environments in one body. The graph therefore assumes **an
ONTAP cluster name — and a controller name — identifies one filer across the
whole estate**: two filers sharing either merge into one node on BOTH endpoints
(their aggregates, SVMs and claims land under one controller and one storage
cluster), in `/v1/graph` and `/v1/storage-graph` alike. Aggregate and SVM names
are NOT required to be unique — `aggr1` and `svm0` recur on every filer — which
is why `aggr=` / `svm=` accept `<ontap_cluster>/<name>` to root exactly one.
Check the assumption before selecting several zones:

```promql
count by (cluster) (count by (cluster, az, env) (node_labels)) > 1
```

Any row it returns is an ONTAP cluster name reported in more than one zone or
environment. That is legitimate for ONE filer that several zones' Harvest
pollers scrape (each stamping its own `az` / `env`); it is a collision when the
name belongs to two different filers.

## Storage-rooted requests read claims FROM the FlexVol name

A `/v1/storage-graph` request rooted at `ontap_cluster=`, `ontap_node=`, `aggr=` or `svm=`
does not scan the zone's claims: it reads the rooted `volume_labels` rows first
and derives candidate PersistentVolume names from their `volume` label — every
suffix that starts with `pvc_` at the start of the name or right after a `_`,
with `_` rewritten to `-` (`trident_pvc_ab12_cd34` → `pvc-ab12-cd34`). Only
claims bound to a candidate PV are read, under the request's `az` / `env`
matchers and from the backends its `az` values select — a filer shared across
zones is drawn with the selected zones' claims only, each preferring FlexVols
of its own zone. The
configured derivation above still decides every pick; extraction only decides
which claims are loaded. That adds a precondition the forward join does not
have:

- **The FlexVol name must embed the PV name `pvc-<uid>` as `pvc_<uid>`.**
  Trident's default naming (`<storagePrefix>_pvc_<uid>`) and an empty storage
  prefix both do. A statically provisioned PV (any PV not named `pvc-…`), a
  provisioner configured with a custom volume-name prefix, or a Trident
  `nameTemplate` that drops the PV name is NOT found from a storage root, even
  when the forward join would match it: such a claim draws no path in a
  storage-rooted body. `/v1/graph` and storage requests
  rooted at `pod=`, `pvc=`, `pv=`, `application=` or `node=` still join it;
  `pv=<pv-name>` (or `pvc=<namespace>/<claim>`) is the way to see such a claim's
  filer, aggregate and SVM from a storage-graph request, because a claim root
  reads the claim directly instead of deriving it from a FlexVol name. Size the
  gap with `count(kube_persistentvolumeclaim_info{volumename!~"pvc-.+", volumename!=""})`.
- **The claim-binding family must carry `persistentvolumeclaim`.** The storage seed
  scopes `kube_pod_spec_volumes_persistentvolumeclaims_info` on that label; an
  exporter labelling the binding with `claim_name` only (outside the documented
  label contract) draws no path from a storage root.

The operator-configured rewrite rules do not change the extraction: an ordered
list of regexps cannot be inverted, so a custom rule set can make a
storage-rooted request find fewer claims, never attach a wrong one.

## Zone and environment labels are optional on Harvest

A Harvest series is not required to carry the configured `az` / `env` labels
(default `az` / `env`, see `--az-label` / `--env-label`). No Harvest query
renders them as matchers. `?az=` still selects which `harvest` backend is asked
(see `upstream-backend-routing.md`); `env`, `cluster` and `namespace` never
reach a Harvest query. A catch-all `harvest` backend therefore returns every
zone's series. Operators who need a shared store to answer with only one
environment's filers give that environment its own `harvest` backend with
`zones`.

A series that does carry the labels takes part in zone preference and in the
zone-agreeing alert match. A claim's `volume_labels` candidates are the series
whose zone agrees with the claim's when at least one does, and every matched
series otherwise. QoS workload rows that differ only by zone are counted once:
for each workload (ONTAP cluster, SVM, FlexVol, LUN and family) one zone's rows
are kept — the claim's own zone, else the rows that carry no pair, else the
lexically-smallest complete pair. Different workloads of one claim are never
dropped in favour of one another.

The labels also scope alert matching. Each ONTAP cluster collects the `az` / `env` pairs carried by its
entity-naming series (`volume_labels`, `aggr_*`, `node_*` — not
the QoS families), and an alert naming that filer's aggregate or controller
attaches only when its own `az` / `env` pair is one of them. This keeps another
zone's alert about an identically named filer off this one, which matters
whenever one build holds several zones' filers or alerts — an unfiltered
`/v1/graph`, or a catch-all alerting or Harvest backend. A filer whose series carry no pair, or an alert without one, matches on
the ONTAP cluster name alone, exactly as before. Only series carrying BOTH
labels count; a half-stamped series is ignored.

Three coverage signals, each gated on its OWN family being present:

- `slog.Warn("netapp_volume_join_miss", "count", n)` — claims with no hop-A
  match, or only empty-`aggr` matches, **iff** at least one `volume_labels`
  series was read. Under a `/v1/storage-graph` request rooted at
  `ontap_cluster=` / `ontap_node=` / `aggr=` / `svm=` the read is restricted to the rooted components, so
  the count is taken over the claims that MATCHED a series: a FlexGroup still
  reports, while a claim with no candidate at all is one the request did not ask
  about and is not counted. A derivation that fits NO claim therefore reports
  nothing on a rooted request — alert on it from `/v1/graph`, the unrooted path.
- `slog.Warn("netapp_qos_join_miss", "count", n)` — claims that DID draw their
  edge but matched no QoS workload series, **iff** at least one QoS series was
  read. Under the scoped read that means "at least one issued chunk of at least
  one QoS family returned series"; a build that issued no QoS query at all is
  silent.
- `slog.Warn("storage_root_claim_miss", "reason", r, …)` — a storage-rooted
  request (the seed above) whose rooted rows led to no claim.
  `reason="no_pv_candidate"` (with `volumes`) means rooted volumes were read
  and none embeds `pvc_` — the FlexVol naming does not carry the PV name.
  `reason="no_claim"` (with `candidates`) means candidates were derived and no
  claim is bound to any of them in the stores the build reaches — PVs renamed,
  or claims in a store the routing table does not serve for the `ksm` family.
  Root volumes (`vol0`, `<svm>_root`) never yield a candidate, so a root
  that holds nothing else fires `no_pv_candidate` too. Neither changes the response status.

So a deployment running the volume template without the QoS template gets its
topology graph and no spurious I/O warning, and a non-NetApp deployment (neither
family) stays silent on both. No signal is emitted for a missing ceiling — an
SVM with no fixed-policy series is the normal case, not a defect.

The PVC's retained `data.storageclass` is the operator's discriminator between
"this claim was never meant to have a NetApp backend" and "this claim should
have joined and did not". The builder does not interpret StorageClass names.

## Harvest series (verified against the Harvest metric catalogue)

Every series below was verified against the stock templates of the NetApp
Harvest repository at release **v26.08.0**. The **Template** column names the
REST-collector template file (path relative to the Harvest repo root); the ZAPI
collector ships the same object under `conf/zapi/cdot/9.8.0/` (config objects)
or `conf/zapiperf/cdot/9.8.0/` (perf objects) with identical counter names, so a
ZAPI-only estate exports the same metric names. A Harvest metric name is
`<template object>_<counter>`, which is why every series here is prefixed by the
object (`volume`, `qos`, `qos_policy_fixed`, `aggr`, `node`) rather than by the
template name.

| Series | Hop | Template (Harvest v26.08.0) | Role |
|---|---|---|---|
| `volume_labels` | A | `conf/rest/9.12.0/volume.yaml` (`object: volume`; `instance_keys: aggr, node, style, svm, volume`) | Topology: aggregate, owning controller, `svm`. Info series — value ignored, labels only. Read UNFILTERED on `/v1/graph`. A `/v1/storage-graph` request restricts it: a storage root to the rooted `ontap_cluster=` / `ontap_node=` / `aggr=` / `svm=` (every aggregate an SVM or controller root touched re-read whole for its owner vote, then re-read for the matched claims' tokens), any other root to the loaded claims' tokens (every aggregate they touch re-read whole) |
| `qos_read_ops`, `qos_write_ops`, `qos_read_latency`, `qos_write_latency`, `qos_read_data`, `qos_write_data` | B | `conf/restperf/9.12.0/workload.yaml` (`object: qos`; counters `read_ops`, `write_ops`, `read_latency`, `write_latency`, `read_data`, `write_data`; `instance_keys` include `lun`, `policy_group`, `svm`, `volume`) | I/O (verbatim; no `rate()`; data families are already bytes/s). Read SCOPED |
| `qos_policy_fixed_max_throughput_iops`, `qos_policy_fixed_max_throughput_mbps` | C | `conf/rest/9.12.0/qos_policy_fixed.yaml` (`object: qos_policy_fixed`; `instance_keys: class, name, svm`; `max_throughput_iops` / `max_throughput_mbps` are instance labels) | Declared ceiling of the volume's own policy group, keyed on `(cluster, svm, policy_group)` — cluster and svm from hop A, policy group from hop B. Surfaced as `data.qos` `{policy_group, max_iops, max_bytes_per_sec}` on the claim's PVC node, and as `max_iops` / `max_bytes_per_sec` on its `pvc-to-netapp-aggr` edge when that edge carries a measurement. The policy's identity label is `name` here, which is why the reader falls back to `policy_group` only for template variance |
| `aggr_new_status`, `aggr_space_used`, `aggr_space_total` | — | `conf/rest/9.12.0/aggr.yaml` (`object: aggr`; `space.block_storage.used => space_used`, `space.block_storage.size => space_total`; `new_status` from the LabelAgent `value_to_num` mapping of `state`) | Aggregate health / usage |
| `node_new_status` | — | `conf/rest/9.12.0/node.yaml` (`object: node`; `new_status` from the LabelAgent `value_to_num` mapping of `healthy`) | Controller health |
| `node_labels` | — | `conf/rest/9.12.0/node.yaml` (`object: node`; `instance_keys: ha_partner, node, serial`; `instance_labels` include `model`, `vendor`, `version`, `location`) | Controller hardware identity — `data.hardware` `{model, serial, version, vendor, location}`. Info series — value ignored, labels only |
| `node_cpu_busy`, `node_total_ops`, `node_total_latency`, `node_total_data` | — | `conf/restperf/9.12.0/system_node.yaml` (`object: node`; counters `cpu_busy`, `total_ops`, `total_latency`, `total_data`) | Controller performance — `data.perf` `{cpu_busy_pct, total_ops, total_latency_us, total_bytes_per_sec}`, read verbatim (Harvest has already resolved the base counters, so no `rate()`). Never turned into a health verdict |

Required Harvest templates: volume instance labels (for `volume_labels`), QoS
workload, and QoS fixed policy. The aggregate, node and `system_node` templates
are OPTIONAL — a template that is not deployed is an empty answer, never an
error, so a deployment running none of them keeps its storage topology and simply
carries no aggregate usage, controller health, `data.hardware` or `data.perf`.

## SVM entity and the storage-flow chain

Hop A also resolves the SVM (`volume_labels.svm`) as a first-class
`type="netapp-svm"` node (`netapp/<ontap-cluster>/svm/<svm>`,
`labels={ontap_cluster}`). It is an identity only in this change — no SVM-level
Harvest series are read — and is emitted **only** by `GET /v1/storage-graph`.
`GET /v1/graph` is unchanged: the SVM stays the PVC's `svm` label.

That endpoint expresses the storage chain as directed `storage-flow` edges,
oriented storage → workload, one hop per adjacent pair of the fixed tier chain:

```
netapp-node → netapp-aggr → netapp-svm → pvc → pod → node
```

Each edge carries `labels.tier` (`node-aggr`, `aggr-svm`, `svm-pvc`, `pvc-pod`,
`pod-node`). A FlexGroup claim (empty `aggr`) enters at `svm-pvc`. A claim with
no resolved SVM contributes no path — there is no `aggr → pvc` shortcut. I/O
weights ride every hop of a measured path and conserve tier to tier; see the
`storage-graph-api` spec.

## The QoS read is scoped

ONTAP collects a QoS workload for every volume on the filer, and the resolver
consults them only for claims that already matched a `volume_labels` series — so
an unfiltered read fetches series that are provably discarded before they are
read. The six QoS workload legs are therefore issued in a **second wave**,
after hop A, restricted to exactly the FlexVol names the loaded claims matched:

```
last_over_time(qos_read_ops{volume=~"trident_pvc_a|trident_pvc_b"}[5m])
```

Consequences worth knowing:

- **An empty scope issues no QoS query at all.** No claim matched, so hop A drew
  no edge for hop B to measure.
- The second wave waits on exactly two legs —
  `kube_persistentvolumeclaim_info` and `volume_labels` — not on the whole first
  wave, so it is not delayed by the slowest kube-state-metrics leg.
- A scope larger than `--netapp-qos-scope-batch-bytes` is split across several
  queries per family, since upstream installations cap query length
  (`-search.maxQueryLen`). A scope of more than 100 FlexVol names is split as
  well, whatever its length: VictoriaMetrics resolves an alternation by exact
  value lookup only up to 100 values and by a regex over every indexed
  `volume` value past that. On `/v1/graph` each chunk degrades on its own: a
  failed chunk costs I/O measurements only for the claims whose volumes it
  carried, and never an edge, aggregate, controller or `svm`. On
  `/v1/storage-graph` a failed chunk fails the request.
- The `volume` restriction is derived from upstream data, not from the request.
  It is not an `az` / `env` / `cluster` / `namespace` matcher — but the claims
  that produced it were themselves loaded under the request's selectors, so this
  is the capability's "narrowed by reference" rule reaching the query layer.

**Volume granularity is a READER rule, not a matcher.** The QoS legs carry the
`volume` scope and nothing else; the reader sums only candidates whose `lun`
label is empty. ONTAP collects a workload per LUN as well as per volume and a
LUN workload carries the `volume` of its containing FlexVol, so the two must
never be summed for one claim — but the discard has to live in the reader,
because on a SAN backend that LUN row is the ONLY series naming the QoS policy.

**On `ontap-san`, the ceiling is reachable only through the LUN workload.** The
QoS policy is attached to the LUN, so the FlexVol's own workload falls into
ONTAP's built-in `User-Best_effort` class, which declares no ceiling and appears
in no `qos_policy_fixed_max_throughput_*` series. The policy pick therefore
reads both granularities and prefers a `policy_group` the fixed-policy families
actually hold — data-driven, never a hardcoded list of built-in class names.
If a SAN claim shows I/O but no `max_iops`, check that its LUN workload carries
a `policy_group` that `qos_policy_fixed_max_throughput_iops` also names:

```promql
count by (cluster, svm, policy_group) (qos_read_ops)   # both granularities
count by (cluster, svm, name) (qos_policy_fixed_max_throughput_iops)
```

A reader-side discard is also strictly stronger than the `lun=""` matcher it
replaces: an empty-string matcher admits series carrying no `lun` label at all,
so a template omitting `lun` on a LUN workload slipped straight through it.

**Unit conversion.** `qos_policy_fixed_max_throughput_mbps` is the ONE value not
read verbatim: `max_bytes_per_sec = mbps × 1048576`, so the ceiling shares the
unit of the measured `read_bytes_per_sec` / `write_bytes_per_sec`. The ceiling
is the volume's OWN policy group's figure, keyed on the
`(ontap_cluster, svm, policy_group)` triple — cluster and svm from hop A, policy
group from the workload series, and the fixed-policy series addressed by its
`name` (with a `policy_group` fallback for template variance). An incomplete or
unmatched key is ignored, never widened: a volume in no policy group carries no
ceiling rather than borrowing another group's figure from the same SVM.

The resolved ceiling is exposed on the PVC node as `data.qos`
(`{policy_group, max_iops, max_bytes_per_sec}`; each figure omitted when its own
family held no series, the object omitted when neither did) — a copy of the edge's
figures, rounded to 6 significant digits the same way, so a node and its edge
serialise identical digits.

**`svm` is required on the fixed-policy families.** A `qos_policy_fixed_max_*`
series carrying no `cluster` or no `svm` label is not indexed at all, so a
Harvest template that omits `svm` there loses EVERY ceiling in the estate
silently: no coverage signal fires, because hop B still matched and a missing
ceiling is a legitimate reading. The same holds for the policy's identity label
— a series carrying neither `name` nor `policy_group` cannot be keyed.

All twenty Harvest/kubelet legs are OPTIONAL on `/v1/graph`: a query error
logs and continues with an empty vector and never fails that build. On
`/v1/storage-graph` they fail closed — any query error returns 502 `upstream`
naming the family — because a storage body with a silently missing Harvest leg
reads as a filer that serves nothing. Absence (an empty vector) never fails
either endpoint.

## Trident custom-resource-state config is removable

`kube_tridentvolume_info` / `kube_tridentbackend_info` are no longer queried.
The KSM CRS config over the `tridentvolumes` / `tridentbackends` CRDs can be
removed from the kube-state-metrics deployment after this upgrade.
