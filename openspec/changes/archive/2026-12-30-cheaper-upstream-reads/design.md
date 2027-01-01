# Design

## Context

The store cannot be configured or replaced, and most of a request's time is spent waiting for it. Every saving below comes from asking for less or handling the answer faster; no figure is approximated.

## Goals / Non-Goals

**Goals:** less store CPU, fewer bytes and less decoding per request, with the same figures.

**Non-Goals:** caching built graphs, changing the window or step, new settings.

## Decisions

### Reading only the labels the graph uses

**Decision.** For ten kube-state-metrics families, `promql.Render` wraps the range
read of `/v1/graph` in an aggregation over the labels the Go readers use, plus
`cluster` and the configured zone and environment keys: `group by (…)
(last_over_time(…))`, and `max by (…) (tlast_over_time(…))` for
`kube_pod_container_info`, whose value is read. The lists are one table,
`readerLabels` in `pkg/promql/projection.go`.

**Why.** kube-state-metrics puts labels on these series that no reader uses
(`host_ip`, `image_id`, `container_id`, endpoint `address`), and each scrape target
adds its own. They are most of the answer's bytes, and a changed one makes a second
row of the same fact. The store reads the same series either way; the saving is in
sending and decoding the answer.

**Which families.** Those whose rows grow with pods, containers or kept history:
`kube_pod_info`, `kube_pod_owner`, `kube_replicaset_owner`, `kube_job_owner`,
`kube_endpointslice_endpoints`, `kube_pod_container_info`, and the ReplicaSet and Job
label and annotation families. Client time per leg on a 6 h window was 0.38 to 0.57
of the whole-series read, and 0.53 to 0.76 on 1 h.

Left out:

- `kube_service_info` and `kube_endpointslice_labels`: their readers keep the last row
  of a key, so another row order could change the graph. Both are small.
- `kube_node_labels`: the reader takes every `label_*` key.
- Claim families, Deployment and Service labels, nodes: they gain by the same ratio but
  only a few milliseconds each, in parallel with larger legs.
- Restricted reads (storage, k8s, node detail, lookups): they return few rows, and
  their readers include some this table does not describe.

**Keeping the list and the readers in step.** An unlisted label reads as absent, with
no error. A test builds one estate twice, from projected and from whole rows, where the
rows carry every label kube-state-metrics exports with varying values; a reader that
uses an unlisted label gives two graphs. A second test drops each listed label in turn
and requires another graph, so the list has no dead entry and the estate exercises each
label. The test queriers apply the projection, so the other tests see it as well.

**Pod address.** A window query stamps every series with its evaluation time, so for a
UID that reported two addresses the store's row order used to decide. Grouping changes
that order. The reader now picks the lexically smallest among equal timestamps.

**Two stores, one container.** The merge kept the first backend's copy of a duplicate.
For a value that is a last-seen time that copy can be stale, so
`kube_pod_container_info` keeps the greater value, as `ALERTS` does. It swaps the
sample and writes to none, because cached vectors are shared.

**Series counts.** The store applies `-search.maxUniqueTimeseries` before it
aggregates. The projection neither avoids that limit nor shows how near it is: the
result-size metric and `largest_leg` count returned rows and are a lower bound for
these families.

**Portability.** `group by` and `max by` are standard PromQL. `tlast_over_time` was
already required by this leg.

### Node detail: decide once which steps count

A step counts when the node has a cAdvisor CPU sample at both ends of its lookback. The eleven queries stated that rule 19 times, and each statement read every CPU series of the node twice, at every step.

**Decision.**

1. Every figure of a query is a signal of one subquery, so the rule is evaluated once per query, 9 times instead of 19.
2. One new query, `node_detail_missing_steps`, lists the steps without a sample, over the window and one lookback before it. A missing step rules out itself and the step one lookback later. The nine figure queries leave those out by time (`unless on() (vector(time()) >= a <= b or ...)`), or carry no condition when nothing is missing.
3. When the steps are not known, the figure queries use the rule read from the series: after a failed read, with stores that disagree, with more than 64 separate runs, or with a row that cannot be read. The figures are the same, and slower.
4. The list says which instant it was evaluated at. VictoriaMetrics moves an instant query near now back by up to `-search.latencyOffset`, by a different amount for every query. The window is counted back from the list's own instant, and later steps are left out, so no step without data enters a divisor.
5. The list may take a third of the time left. Three required reads wait for it and can do without it.

**Alternatives.** Asking only whether every step counts helps windows without a gap and costs more than today with one: 126 against 124 ms at 1 hour, 195 against 188 ms at 24 hours in an earlier measurement. A list costs the same scan and serves windows with gaps and nodes younger than the window too. Decision 1 alone gives about half of the gain and is what the fallback amounts to.

**A figure whose series have no sample in the window stays unknown.** A step can count on samples from just before the window. A first version returned the divisor together with the sum, and a one-hour mean then appeared that rested on one minute from before the window. With two stores of which the first had a gap, it showed 1.5 cores where the second store's full data gave 0.22. The divisor is therefore dropped unless a summed series has a sample inside the window. This needs one more read of the series per usage and pressure query; its cost is in the table below.

**Measured.** Whole lookups, controller reads included, on one VictoriaMetrics v1.107.0 with synthetic data: 8 nodes, 25 hours, 30-second scrapes, 73,639 series, store cache off, no network delay. Median wall time in ms / store CPU in ms; "without" is the version that lacks the last condition. The bodies were identical in every row.

| Node, window | Before | Without | Now |
|---|---|---|---|
| ordinary, 1 h | 95 / 601 | 41 / 205 | 48 / 244 |
| ordinary, 24 h | 116 / 872 | 49 / 286 | 59 / 339 |
| scrape gaps, 1 h | 74 / 499 | 36 / 190 | 39 / 213 |
| scrape gaps, 24 h | 114 / 828 | 44 / 313 | 46 / 289 |
| gaps and 600 ended pods, 1 h | 135 / 857 | 76 / 426 | 76 / 461 |
| gaps and 600 ended pods, 24 h | 320 / 2143 | 190 / 1068 | 190 / 1134 |

**Trade-offs.**

- One more round trip. With 20 ms added to each request an ordinary node still took 86 ms at 1 hour, 127 before (measured without the last condition).
- A zone with two `kubelet` stores gets the full gain only when both cover the same steps of the node. Taking one store's list for the other's figures would count steps the other does not have.
- A failed list is not in `failed_inputs`. That list names what a summary lacks, and nothing is lacking. The failure is logged.
- Throttling needs one quotient per container, so that query returns both sides and the reader divides them.

**Compared with today.** Random nodes on a real VictoriaMetrics, with scrape gaps, restarts, dropped scrapes, missing series and two stores: 8,920 past windows and 7,687 windows ending about now, each asked of the version before, of this one, and of this one with the list of steps failing. No past window differed. Near now one answer of the fallback did: the version before had returned a passing value, and the fallback the one both versions give once the samples had settled. The version without the last condition was caught by the same run.

### Decoding instant answers in one pass

**Decision.** `promql.New` wraps the client library's API in `onePassAPI`. For each
instant query it runs the library's own `Query` over a `promapi.Client` that takes
the rows out of the body the moment it arrives (`rowsClient.Do` → `decodeVector`)
and hands the library the same body with `result` emptied. The library still builds
the request, falls back to GET, types every error and decodes the envelope, so
`warnings`, `infos`, `status` and a malformed envelope need no second
implementation. When the rows are anything but plain samples, the library gets the
body untouched. No path sends a second request.

**Why.** The library scans the rows several times: the envelope, the `result` raw
message, the vector, each sample and each pair are separate unmarshal steps. One
pass with `encoding/json/jsontext` takes about 0.37 of the library's time and a
third of its allocations on a 50000-row `kube_pod_info` answer.

**Exactness.** Timestamps and values go through `model.Time.UnmarshalJSON` and
`model.SampleValue.UnmarshalJSON`, the library's own parsers. The decoder rejects
rather than interprets: nulls, unknown, repeated or differently-cased members,
invalid UTF-8 and lone surrogates all go to the library. A table test and
`FuzzOnePass_SameOutcomeAsClientGolang` compare value bits, order, warnings, infos,
error text and API error type with the library's.

**Short answers.** Below 1 KiB the library reads the body whole: setting up the
decoder costs as much as it saves on one or two rows.

**Range queries are left to the library.** A prototype took about 0.4 of the
library's time, but saved only 6 ms on a 1 MB answer (110 series of 360 points).
Only the node pod usage lookup issues range queries, and a matrix would need its
own equality proof.

**Toolchain.** `encoding/json/jsontext` is part of Go 1.27's default build. It is
absent under `GOEXPERIMENT=nojsonv2`, where `pkg/` did not build before either:
`prometheus/common` v0.74 imports it on Go 1.27.

**Rejected.** Sending the request without the library: it would re-implement the
fallback, the error typing and the envelope. Decoding while the body downloads: a
doubt found late would have lost the body the library needs.
