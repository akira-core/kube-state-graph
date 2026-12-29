---
paths:
  - "pkg/build/netapp*.go"
  - "pkg/build/qosscope*.go"
  - "pkg/build/volumekey*.go"
  - "pkg/build/volumelabelscope*.go"
  - "pkg/build/claimscope*.go"
  - "pkg/build/flowless*.go"
  - "pkg/build/zone*.go"
  - "pkg/promql/qosscope*.go"
  - "pkg/promql/volumelabels*.go"
  - "pkg/promql/harvestpair*.go"
---

# NetApp storage join

Disclosed reference for `CLAUDE.md`. The text is the authoritative statement of each rule; `CLAUDE.md` carries only a one-line reminder.

## The three hops

- **NetApp storage join is three independently-degrading hops** (`pkg/build/netapp.go`
  `resolveNetAppStorage`), all rooted at the same key — the PVC's `volumename`
  (the bound PV name) **rewritten into a match token** and matched against the
  **stock** Harvest `volume` label (the ONTAP FlexVol name). It is NOT a label
  equality: ONTAP volume names admit only letters, digits and `_`, so a `volume`
  value can never equal a `pvc-<uuid>` PV name. The derivation is an ordered
  list of regex rewrite rules (`--netapp-volume-key-rewrite`), defaulting to
  "replace `-` with `_`", compared as a **suffix** — which resolves a stock
  Trident estate without the deployment declaring its `storagePrefix`, while
  rejecting a clone whose name extends past the PV name. A FlexVol named
  exactly the token matches. `pkg/build/volumekey.go` owns it and resolves
  suffix through a length-bucketed hash index (O(volumes)). An uncompilable
  pattern is a STARTUP failure (`internal/config`), never a silent fallback.
  **No relabel rule is required or read.** Hops:
  - **hop A `volume_labels`** — the SOLE source of storage *topology*: the
    `pvc-to-netapp-aggr` edge, the `netapp-aggr` / `netapp-node` entities, and
    the PVC `svm` label. An **info series**: its sample value is discarded, only
    its labels (`cluster` = ONTAP cluster, `node`, `aggr`, `svm`) are read.
    **Zone preference**: a claim's CANDIDATE set —
    the matched series every pick runs over (aggregate, SVM, the owner the edge
    names, the QoS scope, the ceiling key) — is the series whose zone agrees
    with the claim's WHEN AT LEAST ONE agrees, and every matched series
    otherwise. `pvcVolume.zone` is the `(az, env)` pair of the claim's
    `kube_persistentvolumeclaim_info` series and `volumeLabelCandidate.zone` the
    series' own, both read through the configured label keys by `zoneOf` (the
    shared `zone` type in `pkg/build/zone.go`, which alerts use too), and
    `zonesAgree` is false only when BOTH sides carry a complete pair and the
    pairs differ — an unknown zone agrees. `volIndex` / `allByAggr` are NOT
    filtered, so the owner vote and the inventory see every series. A
    cross-zone FlexVol-token collision (a Trident clone, a hand-chosen naming
    scheme) therefore stays inside the claim's own zone while such a series
    exists, and a claim none of whose matches agree still joins. It applies to
    the shared join, so an unfiltered `/v1/graph` changes only in an estate
    holding such a collision.
    **Rooted read**: a `/v1/storage-graph` request rooted
    at `ontap_cluster=`, `aggr=` and/or `svm=` reads it restricted. Phase 1 is up
    to two query GROUPS mirroring the projection, which UNIONS `aggr=` with
    `svm=` and narrows both by `ontap_cluster=`: `{cluster=…,aggr=…}` and
    `{cluster=…,svm=…}` (the cluster matcher an AND — an `aggr=`/`svm=` root
    names a component only WITHIN the `ontap_cluster=` values; `{cluster=…}` alone
    for a cluster-only request), merged in (group, chunk) order de-duplicated by
    fingerprint. A QUALIFIED `aggr=` / `svm=` value adds one group per ONTAP
    cluster after the bare groups (`{cluster="oc",aggr=~…}` / `{cluster="oc",svm=~…}`,
    clusters in sorted order; `rootedVolumeLabelsChunks`), and the chunk cap
    counts every group; a qualified aggregate is read whole like a bare one
    (owner completion and `uncoveredAggrPairs` skip it), and its flowless gauges go
    through `issueHarvestPairMap` — assigned by the by-name read first, merged by the
    pair read after, so the order is load-bearing. **Owner completion** then re-reads whole every
    `(cluster, aggr)` an SVM-group row names, minus the aggregates an `aggr=`
    root already read whole, because `pickOwner` votes over EVERY series of an
    aggregate and an SVM group returns only its share (the takeover case). Phase 2
    re-reads `volume=~".*<token>"` for
    exactly the claims phase 1 matched, because `pickAggr` / `pickSVM` are
    lexically-smallest over a claim's WHOLE candidate set and a Trident clone or a
    same-named FlexVol on a second filer would otherwise move a claim onto or off
    the rooted aggregate. Under an `svm=` root, every aggregate phase 2 ALONE
    named is completed too, after phase 2: the two picks are separate, so a
    claim retained through its rooted SVM can land on such an aggregate and draw
    its controller. Completion and phase 2 are merged (fingerprint de-dup —
    a series two reads return must vote once in `pickOwner`) only AFTER the seed's
    claim read took its candidates from phase 1, so completion rows are never a
    claim source. It is the FORWARD derivation the join already computes. Phase 2
    is NOT issued when phase 1 matched no claim. A restriction naming ONLY ONTAP
    clusters gives phase 2 a `cluster!~"…"` for them — phase 1 read those filers
    whole. A seed that would take more than `maxRootedVolumeLabelChunks`
    (= `scopeConcurrency`) queries is rejected 400 `invalid_scope` before any
    query: the root parameters are repeatable and the parser bounds each value's
    LENGTH, never the count, so this is the one scope a client can inflate.
    A request carries one root kind, so `pod=`, `pvc=`, `pv=`, `application=` and
    `node=` do not compose with a storage root. The join is always suffix, so the token
    restriction is always renderable. `/v1/graph` never restricts
    (`fullPlan` answers false structurally). The one body-changing corner: an
    aggregate or controller named by `volume_labels` ALONE (no `aggr_*` /
    `node_*` series) outside the rooted components is not materialised, which can
    change whether a `cluster`-less alert matches a unique entity — the stock
    Harvest templates name every one, so it needs a non-stock estate.
    **A storage root's seed reads claims FROM the FlexVol name** (`claimscope.go`):
    `pvCandidates` turns every `pvc_` boundary suffix of a seeded `volume` into a
    PV name (a generator, never a judge; static PVs and custom volume-name
    prefixes are NOT reached from a storage root), `kube_persistentvolumeclaim_info`
    is scoped on `volumename`, and the expansion reads the other claim families
    on the tracked `(namespace, persistentvolumeclaim)` pairs, grouped across
    namespaces (`issueClaimFamiliesByPair`, shared by every seed kind's claim side
    and mounter completion — a claim name alone would be read across the estate),
    filtered to the loaded `(az, env, cluster, namespace, claim)` keys. A data-derived scope is chunked however large it is and never replaced
    by a read across the zone. `storage_root_claim_miss` (`no_pv_candidate` /
    `no_claim`) reports a seed that found nothing (`no_claim` drops to Debug under
    a `cluster=` / `namespace=` filter). **The Kubernetes side stays in the request's zones**:
    `buildStorage` renders the request's FULL selector and binds
    `QuerierFor(sel)`, so no kube-state-metrics, kubelet or `ALERTS` query
    reaches the store of a zone the request did not select, and a filer shared
    across zones draws the selected zones' claims only. Harvest is zone-routed
    and carries no request matcher: a zone-declared `harvest` backend is still
    the only store asked, and a catch-all returns every zone's series, which
    the reader prefers by the claim's zone. Do NOT reintroduce an az/env
    matcher on Harvest, or an az/env-relaxed Kubernetes read. Alert
    matching also AGREES ON ZONE (`pkg/build/alerts.go`), for the builds
    that do hold several zones (unfiltered `/v1/graph`, a multi-zone `/v1/storage-graph`, catch-all backends): an alert's `az`/`env` pair must agree with the
    candidate's zone — a Kubernetes object's composed identity, a NetApp
    controller/aggregate's `ontapZones` set (the pairs its entity-naming Harvest
    series carry, collected by `ontapZonesOf`, QoS excluded). The check runs on
    the cluster-qualified NetApp path and filters every kind's no-`cluster`
    candidates BEFORE `matchUnique`; an unknown zone on either side never
    excludes. It runs on every build path. Tests: `pkg/build/volumelabelscope_test.go`
    (parity across root shapes, clone, cross-filer collision, takeover, owner
    completion, chunking, degrade), `pkg/build/claimscope_test.go`,
    `pkg/build/hubrouting_test.go`, `pkg/promql/volumelabels_test.go`,
    `internal/integration` (`TestStorageGraphHubStaysInTheRequestZone`).
  - **hop B `qos_{read,write}_{ops,latency,data}`** — the six measured I/O
    figures. **Volume granularity is a READER rule, not a matcher**: the
    queries carry the `volume` scope and nothing else, and `sumQoSIO` skips
    every candidate with a non-empty `lun`. ONTAP collects a workload per LUN as
    well as per volume and a LUN workload carries its FlexVol's `volume`, so the
    two must never be summed — but the LUN row has to be FETCHED, because on an
    `ontap-san` backend the QoS policy is attached to the LUN and the FlexVol's
    own workload sits in ONTAP's built-in `User-Best_effort` class, which
    declares no ceiling and has no fixed-policy series. A `lun=""` matcher hid
    the only route to a SAN ceiling; it was also never airtight, since an
    empty-string matcher admits rows carrying no `lun` label at all. Cardinality
    stays bounded because the six legs are issued ONLY through
    `RenderQoSVolumeScopedRollup` (`RenderQoSVolumeScoped` delegates to it
    with the zero rollup) and, under `io_delta=true`,
    `RenderQoSVolumeScopedDelta` — both over the same `volume` scope. The
    range function is chosen at render time, per series, before the LUN discard, the one-zone-per-workload choice and the
    sum: `last_over_time`, `max_over_time` or `avg_over_time`. `/v1/graph`
    leaves the rollup at its zero value, so those six queries render
    `last_over_time` there. A `/v1/storage-graph` build uses the request's
    `io_rollup`. Ceilings, gauges and perf counters are never rolled up.
    Candidates are further scoped in
    Go to the picked aggregate's ONTAP cluster (and its `svm` when both sides
    resolve one) so a colliding FlexVol name across two filers cannot merge.
    **One zone per workload**: the queries
    carry no `az` / `env` matcher, so the same workload can return once per
    pair. `preferQoSZone` keys the in-scope rows by `qosWorkload`
    (`ontap_cluster`, `svm`, `volume`, `lun`, family) and keeps, per key, the
    rows of ONE zone — `zone.prefers`: the claim's zone, else rows carrying no
    pair (they agree with every claim, as in hop A), else the lexically-smallest
    complete pair (`zone.compare`). Both `resolveCeiling` and `sumQoSIO` read
    that slice, which is why neither re-tests `qosInScope`. The choice is per
    workload, NEVER per claim: a claim matching two FlexVols, or holding a LUN
    row in its own zone beside a volume row in another, keeps every workload's
    rows — a per-claim group would drop real I/O. A zone present only on
    another filer cannot win. The slice is new and keeps input order; the
    shared index is never mutated.
    **These six legs are read in a SECOND WAVE** (`pkg/build/qosscope.go`
    `readScopedQoS`), issued only after hop A and restricted to exactly the
    FlexVol names the loaded claims matched
    (`promql.RenderQoSVolumeScopedRollup` renders an anchored `volume=~"…"` as
    the query's ONLY matcher; the rollup changes the function name and nothing
    else). The launcher waits on `kube_persistentvolumeclaim_info`
    and `volume_labels` ALONE — a dependency edge inside the one errgroup, not a
    barrier behind the whole first wave. An **empty scope issues no QoS query at
    all** (hop A drew no edge for hop B to measure), mirroring the
    service-graph short-circuit. A scope exceeding
    `--netapp-qos-scope-batch-bytes` (default 8192), or holding more than
    `promql.MaxAlternationValues` (100) names, is chunked deterministically
    (`promql.ChunkQoSVolumeScope`); a single over-budget name still gets its own
    query rather than being dropped. Chunks are issued concurrently under
    `scopeConcurrency` and merged **in chunk-index order, never completion
    order** — `sumQoSIO` adds float64s, so a timing-dependent merge would make
    the last bits of every I/O figure depend on which chunk answered first.
    On `/v1/graph` each chunk degrades on its own (log-and-continue), so a failed
    chunk costs I/O measurements only for the claims whose volumes it carried and
    never an edge, aggregate, controller or `svm`; on `/v1/storage-graph` a failed
    chunk fails the build. The `volume` alternation is derived
    from UPSTREAM DATA, not the request, so `queryDims` is unchanged and the
    Harvest family still renders no `az` / `env` / `cluster` / `namespace`
    matcher — but the claims that produced it were loaded under the request's
    selectors, which is "narrowed by reference" reaching the query layer.
    **Change over the window (`io_delta=true`, `/v1/storage-graph` only).** The
    same wave also issues, per family and per chunk, the end-minus-start change
    of every series over the SAME `volume` scope, rendered by
    `promql.RenderQoSVolumeScopedDelta`:
    `last_over_time(f{volume=~"…"}[w]) - last_over_time(f{volume=~"…"}[w] offset w)`.
    The right operand is the last sample in the `w` before `start`, so a series
    with no start sample has no match and drops out: its delta is absent, never
    `0`. A series whose labels changed inside the window is NOT dropped by the
    query: the OLD series has samples on both sides of `start` and returns its
    stale change, while the new one has no start sample; the reader's gate
    below discards it. It is two rollups of ONE selector, not a join of two
    families, and not PromQL `delta()` (extrapolated in Prometheus,
    staleness-dependent in VictoriaMetrics). The window is rendered twice, so a
    delta chunk uses HALF the byte budget (`deltaBudget`); it is independent of
    `io_rollup`. Queries keep the bare family name (no new `Query` constant), land
    in six `QoS*Delta` vectors in chunk order, and are read by the SAME reader:
    `resolveNetAppStorage` indexes them into a second `qosIndex`, gates it
    with `keepUnchangedDeltaRows(deltaIndex, qosIndex)`, then runs
    `preferQoSZone` + `sumQoSIO` over it per claim (LUN discard, one zone per
    workload, scope test, sorted sum) and copies the result onto the claim's
    existing `IOMetrics` as the `*Delta` fields — only when that `IOMetrics` is
    non-nil, so a delta never creates a measurement. **The gate** keeps a
    group's delta rows only when, for that `deltaGateKey` (ONTAP cluster,
    `volume`, `lun`, family — `qosWorkload` WITHOUT the `svm`) taken ACROSS
    EVERY `svm` AND ZONE, the set of distinct series in the delta index EQUALS
    the set in the measurement index; else the whole group contributes no
    delta. A series is `qosCandidate.series` (`seriesFingerprint`: the label
    set minus `__name__`, which stores keep or drop differently through range
    functions and arithmetic — VictoriaMetrics keeps it on `last_over_time`
    and drops it on `-`; the cached `Metric` is cloned, never mutated),
    computed only when the build read at least one delta row, so `/v1/graph`
    and a storage build without `io_delta` never pay for it. The delta's left
    operand reads the same window and selector as the measurement, so its
    series are a subset of the measured ones, and the sets differ when a
    series of the group appeared inside the window without a start value: a
    relabel (policy group moved, `svm` added or renamed), a re-zoned poller, or
    a new poller of ANY zone starting mid-window — the last drops the group's
    delta even when another zone's copy had a valid one (accepted). A delta
    series the measurement lacks fails too. Per group, never per claim: a
    claim's other FlexVols, LUN workloads and families keep theirs. Do NOT
    narrow it to per (workload, zone) — a relabel of `az` / `env` itself would
    then pass its stale change — nor put the `svm` back in the key — an `svm`
    label appearing or renamed would. Keep the ONTAP cluster (filers never mix)
    and the `lun` (LUN churn never touches the volume's delta). Equal sets do
    NOT prove freshness; undetected: a rename of a key label (a FlexVol renamed
    to another name the claim still matches, an ONTAP cluster, a `lun`), a
    series that moved away before `start` and back inside the window, and a
    cached measurement read before a relabel within ingestion lag of `end`.
    `resolveCeiling`, the policy pick and the `netapp_*_join_miss` signals read
    the measurement rows only, so the gate never changes them.
    Storage-only: `topologyPlan.ioDelta` is set by `BuildStorageWith` alone, so
    `/v1/graph` and `/v1/k8s-graph` never issue a delta query. Delta chunks
    fail closed like every storage-build query and are NOT written to
    `ScopeIssued` / `ExtraSeriesCount`, so the per-family series tally keeps
    describing the measurement read. Tests: `pkg/promql/qosscope_test.go`,
    `pkg/build/iodelta_reader_test.go` (the gate:
    `TestIODelta_ALabelChangeInsideTheWindowLeavesNoDelta`,
    `TestIODelta_TheLabelChangeGateIsPerWorkload`,
    `TestIODelta_AnUnchangedSeriesSetKeepsItsDelta`,
    `TestIODelta_ASeriesNewInsideTheWindowLeavesNoDelta`,
    `TestIODelta_ADeltaSeriesTheMeasurementLacksLeavesNoDelta`,
    `TestIODelta_TheGateIgnoresTheMetricName`,
    `TestIODelta_ANewLUNWorkloadLeavesTheVolumeDelta`,
    `TestIODelta_AnSVMRelabelInsideTheWindowLeavesNoDelta`,
    `TestIODelta_OneFlexVolNameInTwoSVMsKeepsItsDelta`), `pkg/build/iodelta_test.go`,
    `pkg/kubegraph/storage_iodelta_test.go` (the embedder reads the change by
    value, gate included), `internal/integration` `TestIODelta`
    (`TestRelabelInsideTheWindowLeavesNoDelta`: VictoriaMetrics returns the old
    series' stale change, the body carries none),
    `TestBuildStorage_FanOutLegCount` (`+6` queries for a one-chunk scope).
  - **hop C `qos_policy_fixed_max_throughput_{iops,mbps}`** — the declared
    ceiling, joined on the `(ontap_cluster, svm, policy_group)` triple assembled
    from BOTH topology hops: **hop A** owns the ONTAP cluster of the picked
    aggregate (a FlexGroup claim, which resolved no aggregate, takes the ONTAP
    cluster the SVM pick itself landed on) and the SVM the `volume_labels` match
    resolved, **hop B** owns the
    `policy_group` (`volume_labels` carries no policy identity, so hop B is the
    only upstream statement of which policy governs this FlexVol). Anchoring the
    first two on hop A is what lets a workload series carrying a `policy_group`
    but NO `svm` still resolve a ceiling, and keeps the key on the filer the
    edge points at. The policy's identity label is read as `name` with a
    `policy_group` fallback (Harvest spells it differently across templates).
    The pick reads candidates at BOTH granularities and **prefers a
    `policy_group` the fixed-policy index actually holds**, falling back to the
    lexically-smallest non-empty value — data-driven rather than a hardcoded
    list of built-in class names, and load-bearing because `User-Best_effort`
    sorts BEFORE a name like `gold-tier`. An incomplete or unmatched key is
    **ignored, never widened** — no hop-A
    `svm`, no non-empty `policy_group`, or no matching series leaves both fields
    absent rather than borrowing another policy group's figure from the same
    SVM. `max_bytes_per_sec` is the **one** value not read verbatim:
    `mbps × 1048576` (`bytesPerMB`), so the ceiling shares the unit of
    `read_bytes_per_sec`.
  The hop split is load-bearing: a hop-B miss leaves a valid **measurement-less
  edge**, it never costs the claim its topology. On the EDGE a ceiling can NEVER
  appear without a measurement — structurally, because the attachment sits inside
  the `io != nil` branch (`applyCeiling`), with `metricsDTO` deliberately not
  letting a ceiling set `filled`. The **PVC node** carries the same ceiling as
  `data.qos` whenever one resolved, measured or not and aggregate or not
  (FlexGroup included): `resolveCeiling` runs ONCE per claim, before the
  aggregate gate, into `netappResult.qosByPVC` (stamped onto `PVCNode.QoSValue`
  beside the `svm` / `aggr` labels), and the edge copies its two figures from
  that value, so node and edge cannot disagree and never share a float cell. The
  node is decoupled from the measurement rule but NOT from hop B: the policy
  group is still recovered only FROM a matched workload series (LUN rows
  included), so a claim with no in-scope workload series has no `qos` in either
  place. A volume in no policy group carries no ceiling.
  Both `volumename` and `svm` are **plain labels**, set only when non-empty;
  `svm` is impossible without `volumename` and comes from hop A ONLY (hop B's
  own `svm` only SCOPES a workload candidate to the claim's volume in
  `qosInScope` — it is neither a join key nor a fallback since the
  ceiling's `svm` component is keyed onto hop A). The hop-A pick runs `pickAggr` FIRST and scopes
  `pickSVM` to the ONTAP cluster it landed on, so a cross-filer FlexVol-name
  collision cannot pair one filer's aggregate with another's SVM — which would
  reject every in-scope workload and key the ceiling on a foreign tenant;
  with no aggregate resolved (FlexGroup) the pick is unscoped and the claim
  still gains its `svm`. **`volumename` ≠ `volume`**.
  A third plain label, **`aggr`**, is copied verbatim from the `target` of the
  same claim's `pvc-to-netapp-aggr` edge — never composed or re-derived — so it
  is an **opaque node id** (`netapp/<ontap_cluster>/aggr/<aggr>`), matched
  against a `netapp-aggr` node's `data.id` and never parsed for its aggregate
  name or ONTAP cluster. It is absent, never an empty string, whenever the
  claim resolved no aggregate (a FlexGroup volume, a join miss, a claim with no
  `volumename`, or a window without Harvest), and it is independent of `svm`:
  an empty-`svm` series still yields `aggr`, and a FlexGroup series yields
  `svm` with no `aggr`. Both `GET /v1/graph` and `GET /v1/storage-graph` carry
  it, stamped once in the shared topology beside `svm` — on `/v1/graph` it
  restates the `pvc-to-netapp-aggr` edge already in the body.
  All 20 Harvest/kubelet legs plus `ALERTS` are OPTIONAL (log-and-continue) on `/v1/graph`.
  **`/v1/storage-graph` fails closed**: `storagePlan.failClosed`
  makes every first-wave leg and every scoped QoS chunk required except `ALERTS`, and every wave
  only a by-reference plan issues (pods, nodes, controllers, application recovery, the
  seed's `volume_labels` incl. owner completion, and the expansion's claim-keyed reads) is required unconditionally — `scopedFamily` has no error class any more.
  A failed query is wrapped in `build.QueryError`; `build.Error.Query` carries the bare family
  name and `mapBuildError` writes `upstream query failed: <family>` (never upstream text).
  An empty vector still never fails a build. **Two** coverage
  warnings, each gated on its OWN family having been read:
  `slog.Warn("netapp_volume_join_miss", "count", n)` (hop-A miss or
  empty-`aggr`; under a restricted volume-label read counted only over claims
  that matched a series, so a FlexGroup still reports and a claim off the rooted
  components does not) and
  `slog.Warn("netapp_qos_join_miss", "count", n)` (edge drawn,
  no QoS match — under the scoped read its gate means "at least one issued chunk
  returned series", so a build that issued none is silent). No signal for a
  missing ceiling — an SVM with no fixed-policy series is normal. Tests: `pkg/build/volumekey_test.go`, `pkg/build/qosscope_test.go`,
  `pkg/build/netapp_test.go` (incl. the fan-out pin: 37 legs with no matched
  volume, 43 with one, under either Application source), `pkg/build/build_storage_plan_test.go` (the storage
  plan's parity pin and its by-reference fan-out pin: 18 legs with nothing
  named, growing per named pod/node/owner up to 38 with every controller kind
  present and a matched volume; an `application=` root adds 6 / 6+1+2 / 6+2+6
  as in docs/upstream-metrics.md; per-kind seed and expansion counts are pinned by
  `TestBuildStorage_FanOutLegCount` and `TestBuildStorage_FanOutLegCount_Hub`, whose
  `pvc` / `pv` rows pin 2 / 7 / 25 / 32 queries), `pkg/build/claimseed_test.go`,
  `pkg/build/podscope_test.go`,
  `pkg/build/appscope_test.go`, `pkg/build/nodescope_test.go`,
  `pkg/build/controllerscope_test.go`, `pkg/build/scopedread_test.go`,
  `pkg/promql/scope_test.go`, `pkg/promql/appscope_test.go`,
  `pkg/promql/qosscope_test.go`,
  `pkg/promql/queries_test.go` (`TestRender_QoSVolumeGranularity` pins the
  ABSENCE of any `lun` matcher),
  `internal/api/testdata/golden/with-netapp-storage-cytoscape.json`,
  `internal/integration` (`TestPVCNetAppHarvestJoin`).
