---
paths:
  - "pkg/promql/nodedetail*.go"
  - "pkg/promql/nodepressure*.go"
  - "pkg/promql/testdata/node-detail-queries.txt"
  - "pkg/build/nodedetail*.go"
  - "pkg/build/nodepodusage_pressure*.go"
  - "pkg/nodedetail/**"
  - "pkg/kubegraph/nodedetail*.go"
  - "pkg/kubegraph/*_nodedetail_test.go"
  - "pkg/kubegraph/parse_nodedetail*.go"
  - "internal/api/*nodedetail*.go"
  - "internal/api/testdata/golden-node-detail/**"
---

# Node detail and pressure series

Disclosed reference for `CLAUDE.md`. The text is the authoritative statement of each rule; `CLAUDE.md` carries only a one-line reminder. Operator-facing meaning of the figures: `docs/upstream-metrics.md` ("Node detail", "Reading a node detail").

## Shape

- **`/v1/node-detail` is a summary from instant queries; the series lookup stays range-only and Go-only.** Instant queries pass the result cache and coalescing, range queries do not. The figures and the pod list are one `kube_pod_info` label query plus twelve `QNodeDetail*` queries in one errgroup, whatever the pod count or window (`TestResolveNodeDetail_ThirteenQueriesForAnyPodCount`); the controller reads for the pods' Applications come on top. The nine that count steps start when `QNodeDetailMissingSteps` returns; the pod list, node pressure and capacity do not wait for it.
- **It is evidence, never a verdict**: no cause, culprit, severity or yes/no field. PSI marks who waited, not who caused it, and a pod held back by its own limit raises the node's figure.
- **It is not a graph build**: no `ALERTS`, no service graph, no last-build gauge, no build or serialise histogram, no `CacheKey` / `BodyVersion`. Its goldens live in `internal/api/testdata/golden-node-detail/`, apart from the graph goldens, so a change there invalidates no stored graph (`TestGolden_NodeDetailResponses`).

## Selectors (`pkg/promql/nodedetail_render.go`, `nodepressure.go`)

- **All rendered strings are pinned** (`TestNodeDetailQuery_Expressions`, `TestRenderNodeUsage_PressureExpressions`), stay under VictoriaMetrics' 16 KB with 100-byte identity values (`TestNodeDetailQuery_LongIdentityStaysUnder16KB`, with the longest list of steps left out) and take `az` / `env` / `cluster` + `node`, never a namespace.
- **A pod's PSI is its own cgroup (`container="",image=""`), never its containers' folded**: PSI is a fraction of time, so two containers waiting together are not two waits. `image=""` keeps out containerd's pause container.
- **Successive runs are summed with `increase / L`, but folded with `max` under `rate`.** A restarted container or recreated pod is a new series whose waits do not overlap, so the summary sums them. The range series use `rate`, where a sum would double the step of the recreation.
- **`increase / L`, not `rate`, in the summary**: `rate` divides by the time between a series' own samples, so a pod that ran for part of a lookback counts at full rate for all of it.
- **No `__name__` regex under `rate()` / `increase()`**: Prometheus rejects it and VictoriaMetrics adds different metrics together without a word, which the VictoriaMetrics-only integration suite would not catch. Merge signals with `label_replace(...) or ...`.
- **A step counts only when cAdvisor CPU had a sample at both ends of its lookback** (`seen`), for the node and every pod alike: a scrape gap is missing data, not zero usage. The node's own PSI means have no gate, because node_exporter does not depend on cAdvisor.
- **Which steps count is read once per request, and evaluated once per query.** Deciding it from the series reads every cAdvisor CPU series of the node twice, more than most figures cost. `QNodeDetailMissingSteps` lists the steps without a sample; `CountedStepsFrom` rules out each of them and the step one lookback later; the figure queries then leave those out by time, or carry no condition when nothing is missing. The answer also carries the instant the store evaluated at (`vector(time())`), because VictoriaMetrics moves an evaluation near now back by up to `-search.latencyOffset`, by a different amount for every query: the window's start is counted from that instant, and the steps after it are left out as unseen (`TestCountedStepsFrom_EvaluatedBeforeTheInstantAskedFor`). So all figures of one summary use one set of steps. Every figure of a query is a signal of ONE subquery: a second subquery would repeat the condition (`TestNodeDetailQuery_GateForms`, `TestCountedStepsFrom`).
- **Unknown steps are never guessed.** `CountedSteps{}` renders the condition from the series (`seen`), which is right for any store. It is what a failed read, no marker row, a step off the grid, more than `maxLeftOutSpans` runs, or stores that name different steps give (`TestCountedStepsFrom_Unknown`, `TestQueryNodeDetail_MissingStepsNeedAgreement`).
- **`counter_max` is read over the whole window, without the condition**: a counter that rose only at steps left out still shows that the kernel collects pressure, so the status stays `available`. A store whose answer holds only `counter_max` counted no step and does not answer (`countedAny`, `TestQueryNodeDetail_CounterAloneIsNoAnswer`).
- **`steps` is dropped where no summed series has a sample inside the window** (`sumsHeld`: pod usage, pod and container pressure). A step counts on samples of the lookback before it, so a window that begins as scraping stops still has a sum, taken from before the window. Without its divisor that figure is unknown. The sums themselves stay in the answer, so the same store answers.
- **node_exporter and cAdvisor must share one `kubelet` store**: the weighting is one expression. `node_pressure_*` belongs to the `kubelet` family so that no routing table changes; a split zone omits every under-pressure figure with a Warn (`TestResolveNodeDetail_PressureAndUsageInDifferentStores`).
- **Throttling is read from period counters per cgroup with a limit, and the pod takes the highest**: its containers, and its own cgroup (`container=""`), which a pod-level limit (on by default from Kubernetes 1.34) stops while no container is. Summing would let an unthrottled sidecar halve the figure. The query returns `throttled` and `periods` per cgroup and the reader divides them (`TestResolveNodeDetail_ThrottlingIsTheHighestCgroups`).
- **A kubelet query takes one store's answer whole** (`fanoutQuerier.issueWhole`): its rows are sums beside the `steps` or `weight` they are divided by, and a row-by-row merge of two stores with unequal coverage divides one store's sum by the other's count (`TestQueryNodeDetail_TakesOneStoresAnswerWhole`). The store is chosen per query, so every read of plain sums carries its own `steps` row, present only where the store holds the summed series, and an answer needs a counted step (`TestResolveNodeDetail_SumsAreDividedByTheirOwnSteps`). Capacity and discovery merge as usual.

## Lookup (`pkg/build/nodedetail*.go`)

- **Required reads**: pod list, pod CPU, pod memory, node usage. Every other read is optional: its failure is named in `FailedInputs`, logged without the error chain, and leaves only its own figures unknown. An ended context fails the request before any optional failure is considered (`TestResolveNodeDetail_RequiredReadFails`, `_OptionalReadFailsAlone`, `_EndedContextDuringOptionalRead`).
- **A failed `QNodeDetailMissingSteps` costs no figure**, so it is logged and is not in `FailedInputs`; the figure queries find the steps themselves (`TestResolveNodeDetail_MissingStepsReadFails`). It may take a third of the time left (`missingStepsContext`), because three required reads wait for it (`_StalledMissingStepsLeaveTimeForTheFigures`). An ended context starts none of them (`_EndedContextDuringMissingSteps`).
- **Unknown is never zero.** Figures that can be unknown are pointers. A missing `weight` means unknown, a `weight` of 0 means no pressure observed (figures omitted), and a pod with no row beside a positive weight used or waited 0, provided the signal has a row for any pod: a signal without one is unknown, because the store that weighed may not hold it (`TestResolveNodeDetail_WeighingStoreLacksASeries`). Under any PSI status but `available` the figures it covers are absent; one level's pressure never stands in for another's (`TestResolveNodeDetail_Unknown`, `_PressureStatus`, `_NoPressureObserved`).
- **Outcomes are checked in order**: validation, required read or context, series bound (1000 pods, 5000 containers, rows without a container counted as pods, the limited containers of the CPU under-pressure read not counted; the label query's own limit counts as the bound), `ErrNodeNotObserved`, `ErrNoUsageSeries`, success (`TestResolveNodeDetail_Outcomes`). A list is never truncated.
- **A validation failure carries no `build.Reason`** (500 `internal`): the HTTP parser has already rejected the client's mistakes, so what is left is a server setting, such as a label key that collides with a label the queries use.
- **A `kube_pod_info` row without a `uid` still lists its pod** and its `host_network` (`TestResolveNodeDetail_RowsWithoutUID`); the node pod usage lookup ignores such a row.
- **Cached vectors are read only** (`TestResolveNodeDetail_ResultsDoNotShareTheCache`), and the result does not depend on series order (`_UpstreamOrderDoesNotMatter`).

## Pod Applications (`pkg/build/nodedetail_apps.go`)

- **The direct controller comes from the discovery rows** (`created_by_kind` / `created_by_name`, restated as `kube_pod_owner` samples), never from a `kube_pod_owner` query. It is used only to find the Application: neither the result nor the body carries an owner. `<none>` and empty values name none.
- **The reads reuse `controllerReads`** (at most two rounds, by name), start in the same errgroup when discovery returns 1 to 1000 pods, and are evaluated at `End` over window plus one lookback. They are ordinary instant queries, so `NodeDetailQuerier` carries `Instant`; the source setting applies (`NodeDetailRequest.ApplicationSource`).
- **They never cancel a figure**: the errgroup member always returns nil. Each label family is read by its own call, so a failure costs only the Applications that depend on that family (`application_labels`; the annotation never answers instead), and a lost `kube_job_labels` suppresses the Job → CronJob hop (`TestResolveNodeDetail_LabelReadFailsAlone`). Any other failure, an annotation family under the annotation source included, is `controllers` and no pod has an Application (`TestResolveNodeDetail_ControllerReadFails`).

## Body (`pkg/nodedetail`)

- **Every PSI ratio sits in a `psi` object and nothing else does**; an empty one is absent. Figures round to 6 significant digits, unknown figures are absent, and the body names no window or evaluation time (`TestSerialise_LeavesOutWhatIsNotKnown`, `TestSerialise_Figures`).
- **The route and `Engine.NodeDetailFromValues` give equal bytes** (`TestNodeDetail_MatchesTheHTTPBody`). Both parse with `kubegraph.ParseNodeDetailValues` and align with `kubegraph.AlignWindow`.
- **An error body carries no upstream address, query text or error text** (`TestNodeDetail_UpstreamErrorDoesNotLeak`).

## Pressure opt-in (`NodePodUsageRequest.ResolvePressure`)

- **Off, the lookup is exactly what it was** (`TestResolveNodePodUsage_PressureOptInOff`); on, four more range queries on the same grid.
- **A pressure failure degrades, a done context does not** (`_PressureQueryFailureDegrades`, `_PressureCallerCancels`). Pressure series add no pod and decide no outcome, and the series bound applies per signal, after the eight usage queries (`_PressureSeriesBound`).
- **Points are returned unaltered**, a ratio above 1 included (`_PressurePointsAreUnaltered`); only the summary caps ratios.
