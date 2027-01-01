# node-pod-usage Specification

## Purpose
Lets a Go consumer of the graph engine ask, for one Kubernetes node and one time range, which pods ran on that node, how each pod's CPU, memory and network use moved over the range, and how the node's own use moved over the same range. On request it also returns pressure (PSI) and CPU-throttling series for the node and its pods. The question is answered from routed kube-state-metrics, cAdvisor and, for the node's own pressure, node_exporter series, with no HTTP surface.

## Requirements

### Requirement: Node pod usage is an embedder-only query

The engine SHALL expose a node pod usage query to Go consumers, issued against the live routing table. The query and its time series SHALL have no HTTP route; the window summary the `node-detail` capability serves is a separate lookup. Adding the query SHALL NOT change any existing HTTP route, response body or graph build.

#### Scenario: No HTTP surface

- **WHEN** the server is started with this capability present
- **THEN** no `/v1/*` route serves node pod usage time series
- **AND** every existing route returns byte-identical bodies for identical upstream data

### Requirement: Node identity is required and single-valued

A request SHALL name exactly one node through four required, single-valued fields: the RAW cluster name, `az`, `env` and the node name. A missing field, or one that is empty, longer than 1024 bytes, not valid UTF-8 or containing a control character, SHALL fail the request before any upstream query is issued.

#### Scenario: Missing env

- **WHEN** a request names a cluster, an `az` and a node but no `env`
- **THEN** the request fails with an error naming `env`
- **AND** no upstream query is issued

#### Scenario: Control character in the node name

- **WHEN** a request's node name contains a newline
- **THEN** the request fails before any upstream query is issued

#### Scenario: Composed cluster identity in the result

- **WHEN** a request names cluster `c1`, `az` `a` and `env` `prod`
- **THEN** the result's cluster is the composed identity `a-prod-c1`

### Requirement: The unknown cluster bucket is not addressable

A request whose RAW cluster name is `unknown` SHALL fail before any upstream query is issued. The graph build uses `unknown` as the bucket for series that carry no `cluster` label, and the discovery and usage queries cannot select that bucket identically. Series without a `cluster` label are therefore not reachable through this query.

#### Scenario: Cluster unknown is rejected

- **WHEN** a request names cluster `unknown`
- **THEN** the request fails with the invalid-request error
- **AND** no upstream query is issued

#### Scenario: Series without a cluster label

- **WHEN** a node's kube-state-metrics and cAdvisor series carry no `cluster` label and a request names cluster `c1`
- **THEN** no series matches and the request fails with the unobserved-node error

### Requirement: Label keys are validated before querying

The configured `az` and `env` label keys SHALL be valid label names, distinct from each other and from `cluster` and `node`. An invalid binding SHALL fail the request before any upstream query is issued, so no usage query is sent with a selector the discovery query would reject.

#### Scenario: Env key collides with the node label

- **WHEN** a request's label keys bind `env` to `node`
- **THEN** the request fails with the invalid-request error
- **AND** no upstream query is issued

#### Scenario: Key that would inject a matcher

- **WHEN** a request's label keys bind `az` to `az",x="y`
- **THEN** the request fails before any upstream query is issued

### Requirement: Time range and step are validated

A request SHALL carry a non-zero start, a non-zero end and a step that is a whole number of seconds and at least one second, with end strictly after start. Neither instant SHALL default to the current time. A violation SHALL fail the request before any upstream query is issued.

#### Scenario: Zero end

- **WHEN** a request leaves the end instant unset
- **THEN** the request fails and no upstream query is issued

#### Scenario: End not after start

- **WHEN** a request's end equals its start
- **THEN** the request fails and no upstream query is issued

#### Scenario: Sub-second step

- **WHEN** a request's step is 500 ms
- **THEN** the request fails and no upstream query is issued

#### Scenario: Fractional step

- **WHEN** a request's step is 1.5 s
- **THEN** the request fails and no upstream query is issued

### Requirement: Range must be aligned to the step

Start and end SHALL each be an exact multiple of the step, counted in whole seconds from the Unix epoch for any representable instant; an unaligned instant SHALL fail the request before any upstream query is issued and SHALL NOT be silently moved.

#### Scenario: Unaligned end is rejected

- **WHEN** a request's step is 60 s and its end is 12:00:30
- **THEN** the request fails and no upstream query is issued

#### Scenario: Monotonic readings are ignored

- **WHEN** a request's start and end come from `time.Now` and the wall clock stepped between the two readings
- **THEN** alignment, the point count and the discovery window are all judged on the wall-clock instants that are sent upstream

### Requirement: Point count is bounded before querying

The number of points per series, `(end - start) / step + 1`, SHALL NOT exceed 11000. A request over the bound SHALL fail before any upstream query is issued, with an error naming the bound and the requested count.

#### Scenario: Over the point bound

- **WHEN** a request spans 7 days at a 30 s step (20161 points)
- **THEN** the request fails naming the 11000 bound and the count 20161
- **AND** no upstream query is issued

#### Scenario: At the point bound

- **WHEN** a request spans exactly 10999 steps
- **THEN** the request is accepted

#### Scenario: Range longer than a duration holds

- **WHEN** a request at a 240-hour step spans 10675 steps, about 292 years, so that the range plus the lookback exceeds what a Go `time.Duration` holds
- **THEN** the request fails before any upstream query is issued, rather than computing a shorter range

### Requirement: Usage lookback window

Every usage series SHALL be evaluated over a lookback window equal to the larger of the step and a minimum lookback. The minimum lookback SHALL default to 2 minutes and SHALL be settable per request. A step smaller than the scrape interval SHALL NOT shorten the lookback.

#### Scenario: Small step uses the minimum lookback

- **WHEN** a request's step is 15 s and it sets no minimum lookback
- **THEN** every usage series is evaluated over a 2-minute lookback

#### Scenario: One-minute scrape on VictoriaMetrics

- **WHEN** cAdvisor is scraped every 60 s into VictoriaMetrics and the default lookback applies
- **THEN** a steadily running pod has a CPU point at every step, because VictoriaMetrics' `rate` also uses the last sample before the lookback

#### Scenario: One-minute scrape on Prometheus

- **WHEN** cAdvisor is scraped every 60 s into Prometheus and a late scrape leaves one sample in some step's 2-minute lookback
- **THEN** that step has no CPU or network point
- **AND** a scrape interval of 30 s or less, or a larger minimum lookback, avoids the gap

#### Scenario: Large step uses the step

- **WHEN** a request's step is 5 minutes
- **THEN** every usage series is evaluated over a 5-minute lookback

#### Scenario: Caller-set minimum lookback

- **WHEN** a request's step is 1 minute and it sets a 5-minute minimum lookback
- **THEN** every usage series is evaluated over a 5-minute lookback

### Requirement: Minimum lookback is bounded

A minimum lookback of zero SHALL mean the 2-minute default. A set minimum lookback SHALL be a whole number of seconds between one second and one hour inclusive. A negative value, a fractional value or a value outside those bounds SHALL fail the request before any upstream query is issued.

#### Scenario: Sub-second minimum lookback

- **WHEN** a request sets a 500 ms minimum lookback
- **THEN** the request fails and no upstream query is issued

#### Scenario: Negative minimum lookback

- **WHEN** a request sets a minimum lookback of -1 minute
- **THEN** the request fails and no upstream query is issued

#### Scenario: Minimum lookback over the ceiling

- **WHEN** a request sets a 2-hour minimum lookback
- **THEN** the request fails and no upstream query is issued

### Requirement: Pods are discovered over the whole range

Discovery SHALL find every pod that kube-state-metrics reports on the node within `(start - lookback, end]`, where lookback is the usage lookback window, read from the routed `ksm` store, not only the pods on the node at `end`. Pods SHALL be keyed by `(namespace, pod)`. Each pod SHALL list the distinct non-empty UIDs seen. The result's pod set is defined by the union requirement below.

#### Scenario: Pod that left mid-range is listed

- **WHEN** pod `p` ran on node `n1` for the first half of the range and on `n2` for the second half
- **THEN** a request for `n1` lists `p`

#### Scenario: Two incarnations of one pod name

- **WHEN** pod `ns/p` was recreated on the node during the range with UIDs `u1` and then `u2`
- **THEN** the result lists one `ns/p` entry whose UIDs are `u1` and `u2`, in ascending order

#### Scenario: Pod that left just before start

- **WHEN** the default 2-minute lookback applies and pod `ns/p`'s `kube_pod_info` and cAdvisor series are sampled every 30 s, the last sample falling 1 minute before start
- **THEN** the result lists `ns/p` with its UIDs, its host-network flag and its network series

### Requirement: Discovery ignores incomplete rows

A discovery row with an empty `uid`, `namespace` or `pod` SHALL be ignored. A pod "discovered" or "listed by discovery" means a pod that remains after those rows are ignored, and both empty-data errors count only such pods.

#### Scenario: Rows without a UID only

- **WHEN** discovery returns only rows with an empty `uid` and every usage query returns no series
- **THEN** discovery lists no pod and the request fails with the unobserved-node error

#### Scenario: Discovery misses a pod that usage names

- **WHEN** discovery misses a pod that a usage series names, for example because VictoriaMetrics moved an end within `-search.latencyOffset` of now back by up to that offset and the pod first appeared inside it
- **THEN** the pod is listed only through its usage series, with no UIDs and empty network series

### Requirement: CPU usage is attributed per pod

A pod's CPU series SHALL be, at each step, the per-second rate of `container_cpu_usage_seconds_total` over the lookback window, taken per series and summed over the pod's application containers. Series with an empty `container` label and the `POD` sandbox series SHALL be excluded, so pod-level cgroup series are not counted twice.

#### Scenario: Pod-level cgroup series is not double counted

- **WHEN** a pod has one application container using 0.5 cores and cAdvisor also reports the pod-level cgroup series with `container=""`
- **THEN** the pod's CPU points read 0.5, not 1.0

#### Scenario: Two containers are summed

- **WHEN** a pod's two application containers use 0.25 and 0.5 cores
- **THEN** the pod's CPU points read 0.75

### Requirement: Recreated cgroups overlap for at most one lookback

A recreated container or pod sandbox SHALL contribute its own per-series rate, so no CPU or network point SHALL read a counter's cumulative total across the recreation. On VictoriaMetrics a step whose lookback spans the recreation MAY read up to the sum of both incarnations' rates, for at most one lookback after it, because each series' rate is taken over its own samples.

#### Scenario: Restarted container overlaps for one lookback

- **WHEN** a steady 1-core container restarts at time T under the default lookback
- **THEN** every CPU point after T plus one lookback reads about 1.0
- **AND** no point between T and T plus one lookback reads more than the sum of both incarnations' rates

#### Scenario: Recreated sandbox contributes no counter jump

- **WHEN** a pod's sandbox was recreated during the range, producing a second network series with a new cgroup id
- **THEN** each series contributes only its own rate, and no point reads the sum of both counters' totals

### Requirement: Memory usage is attributed per pod

A pod's memory series SHALL be, at each step, the sum over the pod's application containers of each container's maximum `container_memory_working_set_bytes` within the lookback window. It SHALL use the same container exclusion as CPU, and a container restarted within the lookback SHALL contribute once, not once per restart.

#### Scenario: Restarted container counted once

- **WHEN** a container restarted inside one lookback window, producing two series with different cgroup ids
- **THEN** the pod's memory point for that step counts the container once, at its larger value

### Requirement: Network usage is attributed per pod

A pod's receive and transmit series SHALL be, at each step, the per-second rate of `container_network_receive_bytes_total` and `container_network_transmit_bytes_total` over the lookback window. The rate SHALL be taken per series and then summed over all of the pod's interfaces. The selection SHALL NOT filter on the `container` label, because cAdvisor reports network statistics only on the pod sandbox series.

#### Scenario: Sandbox-only network series is used

- **WHEN** a pod's only network series carries `container=""` (containerd) or `container="POD"` (CRI-O)
- **THEN** the pod's receive and transmit series are populated from it

#### Scenario: Secondary interfaces are summed

- **WHEN** a pod reports 100 B/s received on `eth0` and 50 B/s on `net1`
- **THEN** the pod's receive points read 150

### Requirement: Usage series without a pod are not attributed

A pod usage series whose `namespace` or `pod` label is empty SHALL NOT be attributed to any pod and SHALL NOT create a pod entry.

#### Scenario: CPU series with no pod label

- **WHEN** the CPU query's selection meets a series with a non-empty `container` label and an empty `pod` label
- **THEN** no pod in the result carries its usage and no pod entry is created for it

### Requirement: Host-network pods carry no network series

A pod SHALL be flagged as host-network when any of its discovered kube-state-metrics rows marks it as using the host network, and its receive and transmit series SHALL be empty. cAdvisor attributes the whole node's interface traffic to such a pod, and a misattributed figure SHALL NOT be returned. Its CPU and memory series SHALL be returned as for any pod.

#### Scenario: Host-network pod is flagged and withheld

- **WHEN** pod `kube-system/kube-proxy-x` has `host_network="true"` and cAdvisor reports node-level traffic on its sandbox series
- **THEN** the result flags it as host-network
- **AND** its receive and transmit series are empty
- **AND** its CPU and memory series are populated

#### Scenario: Incarnations disagree on host network

- **WHEN** pod `ns/p` has two discovered rows, one with `host_network="true"` and one with `host_network="false"`
- **THEN** the result flags `ns/p` as host-network and its network series are empty

### Requirement: Node CPU and memory come from the root cgroup

The result SHALL carry the node's CPU-cores series and memory working-set-bytes series, read from the cAdvisor root-cgroup series (`id="/"`) of `container_cpu_usage_seconds_total` (as a per-second rate) and `container_memory_working_set_bytes` (as the maximum within the lookback). Both cover the whole machine, including processes outside any pod. They SHALL use the same lookback window as pod usage.

#### Scenario: Node CPU includes non-pod processes

- **WHEN** the node's pods use 1.5 cores and the kubelet and system daemons use 0.5 cores
- **THEN** the node's CPU points read 2.0

#### Scenario: Pod series exclude the root cgroup

- **WHEN** cAdvisor reports the root-cgroup series with `container=""` and `pod=""`
- **THEN** it contributes to the node's series and to no pod's series

### Requirement: Node network is reported per interface

The result SHALL carry, for each host network interface the root-cgroup series names, except `lxc*`, that interface's receive and transmit bytes-per-second series. The result SHALL NOT carry a sum over interfaces: CNI virtual interfaces in the host namespace carry the same pod traffic a physical interface does, so any sum would double count. Interfaces SHALL be ordered by name, and an interface that appears in only one direction SHALL carry an empty series for the other.

#### Scenario: Two interfaces reported separately

- **WHEN** the root cgroup reports 1000 B/s received on `eth0` and 400 B/s on `cali1234`
- **THEN** the node's network lists `cali1234` and then `eth0`, with receive points 400 and 1000 respectively
- **AND** no field reads 1400

#### Scenario: Interface seen in one direction only

- **WHEN** the root cgroup reports a receive series for `tunl0` and no transmit series for it
- **THEN** the node's network lists `tunl0` with its receive points and an empty transmit series

### Requirement: Missing node series degrade to empty

A node usage query that matches no series SHALL yield an empty node series and SHALL NOT by itself fail the request. Node series SHALL NOT take part in the missing-usage check.

#### Scenario: Root cgroup absent

- **WHEN** pod CPU and memory series exist but no root-cgroup series matched
- **THEN** the request succeeds with empty node CPU, memory and network

### Requirement: Pod set is the union of discovery and usage

The result SHALL list every pod found by discovery and every `(namespace, pod)` that a usage series names. A pod found only through usage series SHALL carry no UIDs, SHALL NOT be flagged as host-network, and SHALL have empty network series because its host-network status is unknown. A discovered pod without usage samples SHALL be listed with empty series, unless the missing-usage error applies, which takes precedence.

#### Scenario: Completed pod beside a running one

- **WHEN** discovery lists pods `ns/job-1` and `ns/web`, and the pod CPU and memory series name only `ns/web`
- **THEN** the result lists `ns/job-1` with empty CPU, memory and network series
- **AND** `ns/web` carries its CPU and memory series

#### Scenario: Pod seen only by cAdvisor

- **WHEN** a CPU series names pod `ns/p` that discovery did not list
- **THEN** the result lists `ns/p` with its CPU series, no UIDs, and empty network series

### Requirement: Points are returned as the upstream computed them

For every pod and node series, the result SHALL carry exactly the points the upstream range query returned, except that a non-finite value SHALL be dropped as a gap and the network series withheld by the host-network and usage-only rules SHALL be empty. The engine SHALL NOT add, interpolate, zero-fill or carry forward any point.

#### Scenario: Pod that starts mid-range

- **WHEN** a pod's CPU samples begin halfway through the range
- **THEN** its CPU series has no point in the first half

#### Scenario: Pod that stops mid-range

- **WHEN** a pod's samples stop halfway through the range and never resume, and the range's end is at least `-search.latencyOffset` before now or its step is at least `-search.maxStepForPointsAdjustment`
- **THEN** its points continue for at most one lookback past its last sample, and none after
- **AND** otherwise VictoriaMetrics may copy the last value onto the points within `-search.latencyOffset` of now, and those points are returned as received

#### Scenario: Non-finite point

- **WHEN** the upstream returns a NaN point in a pod's memory series
- **THEN** that step has no memory point
- **AND** the series still counts as matched for the missing-usage check

### Requirement: Result is deterministic

The result SHALL be a pure function of the upstream data and the request. Pods SHALL be ordered by namespace then pod name, UIDs ascending, node interfaces by name, and every series' points by ascending timestamp. The result SHALL carry the composed cluster identity, the node name, the start, end and step it was evaluated over, and no time-of-call field. No returned value SHALL alias data held by the query layer's caches.

#### Scenario: Backend order does not change the result

- **WHEN** the same upstream data is returned with series in a different order
- **THEN** the result is identical

#### Scenario: Caller mutation is isolated

- **WHEN** a caller modifies a returned point
- **THEN** a later identical request returns the original value

### Requirement: Missing usage data is an error, not an empty trend

When discovery lists at least one pod and neither the pod CPU nor the pod memory query matched any series, the request SHALL fail with a distinct error that a caller can test for, stating that kube-state-metrics lists pods but no cAdvisor series matched. Pod network and every node series SHALL NOT take part in this check. When discovery lists no pod, this error SHALL NOT apply.

#### Scenario: Wrong labels on cAdvisor series

- **WHEN** discovery lists five pods and the CPU and memory queries both return no series
- **THEN** the request fails with the distinct missing-usage error

#### Scenario: Only completed pods

- **WHEN** discovery lists only `ns/job-1` and no pod CPU or memory series exists
- **THEN** the request fails with the distinct missing-usage error

#### Scenario: Network missing alone is not an error

- **WHEN** CPU and memory series exist but the network queries return no series
- **THEN** the request succeeds with empty network series

#### Scenario: Idle node

- **WHEN** discovery lists no pod, no pod usage query returns a series, and the root-cgroup series exist
- **THEN** the request succeeds with an empty pod list and populated node series

### Requirement: An unobserved node is an error

When discovery lists no pod and none of the eight pod and node usage queries matched any series, the request SHALL fail with a distinct error that a caller can test for, naming the cluster, `az`, `env` and node it looked for. A mistyped identity and an absent node cannot be told apart in this case, so an empty result SHALL NOT be returned for it.

#### Scenario: Mistyped node name

- **WHEN** a request names a node that no kube-state-metrics or cAdvisor series carries
- **THEN** the request fails with the distinct unobserved-node error naming that node

#### Scenario: Zone no backend declares

- **WHEN** a request's `az` is a value that no backend serving `ksm` or `kubelet` declares, and none of them is a catch-all
- **THEN** every query returns no series and a Warn names the zone
- **AND** the request fails with the unobserved-node error

#### Scenario: Idle node without root-cgroup series

- **WHEN** discovery lists no pod, no pod usage query returns a series, and the node's cAdvisor endpoint exports no root-cgroup series
- **THEN** the request fails with the unobserved-node error

### Requirement: Outcomes are checked in a fixed order

A request SHALL report the first applicable outcome in this order: a validation failure, before any query; a query failure or an exceeded series bound; the unobserved-node error; the missing-usage error; an Application wave failure that does not degrade, either the context's error or a failure that is not an upstream query error; a degraded success; success.

#### Scenario: Query failure wins over an empty result

- **WHEN** the pod CPU query fails and every other query matched nothing
- **THEN** the request fails with the CPU query's error, not the unobserved-node error

#### Scenario: Series bound wins over a degraded wave

- **WHEN** the opt-in is on, the pod CPU query returns more series than the bound, and the pod-owner read fails
- **THEN** the request fails naming the pod CPU query and the bound, not as a degraded success

### Requirement: Any query failure fails the request

The request SHALL fail if any of its upstream queries fails, including a backend error during fan-out, and SHALL NOT return a partial result. Only a failed Application or pressure query is exempt: it degrades that data. The caller's context SHALL bound the whole request: its cancellation SHALL end the request's wait on every query, return the context's error and cancel every range query. A discovery query coalesced with another caller's identical query SHALL keep running for that caller.

#### Scenario: Memory query fails

- **WHEN** every other query succeeds and the pod memory query fails
- **THEN** the request fails with an error naming the memory query
- **AND** no result is returned

#### Scenario: Node query fails

- **WHEN** every pod query succeeds and the node CPU query fails upstream
- **THEN** the request fails, because a query error is not the same as a series that matched nothing

#### Scenario: Caller cancels

- **WHEN** the caller's context is cancelled while queries are in flight
- **THEN** the request returns the context's error and every range query is cancelled
- **AND** a discovery query shared with a live second caller still completes for that caller

#### Scenario: Application query fails

- **WHEN** the Application opt-in is on and only the `kube_pod_owner` read fails
- **THEN** the request succeeds, marked degraded, with every Application empty

#### Scenario: Pressure query fails

- **WHEN** the pressure opt-in is on and only the memory pressure query fails upstream
- **THEN** the request succeeds with every CPU, memory and network series intact

#### Scenario: Caller cancels during a pressure query

- **WHEN** the pressure opt-in is on and the caller's context ends while only a pressure query is in flight
- **THEN** the request returns the context's error, not a degraded success

### Requirement: Returned series are bounded

Each usage query, pod or node, SHALL return at most the request's series bound, which SHALL default to 1000. The bound SHALL count the distinct streams of the merged result over the whole range, so pods that ran one after another each count. Discovery SHALL return at most the label query's default bound of 10000 label sets. Exceeding a bound SHALL fail the request with an error naming the bound and the observed count, and SHALL NEVER truncate.

#### Scenario: Too many CPU series

- **WHEN** the CPU query returns 1001 series under the default bound
- **THEN** the request fails naming the 1000 bound and the count 1001

#### Scenario: Pod churn counts toward the bound

- **WHEN** a CronJob created 1001 short-lived pods on the node over the range, never more than ten at a time,
- **THEN** the request fails naming the 1000 bound and the count 1001

#### Scenario: Raised bound

- **WHEN** a request sets a series bound of 2000 and the CPU query returns 1500 series
- **THEN** the request is accepted

### Requirement: Series bound is settable within limits

A request SHALL be able to set its series bound. Zero SHALL mean the default of 1000. A negative value, or a value above 10000 (the discovery bound), SHALL fail the request before any upstream query is issued.

#### Scenario: Bound above the discovery bound

- **WHEN** a request sets a series bound of 10001
- **THEN** the request fails and no upstream query is issued

#### Scenario: Negative bound

- **WHEN** a request sets a series bound of -1
- **THEN** the request fails and no upstream query is issued

### Requirement: The series bound is checked in a fixed order

The bound SHALL be checked after every query returned, in the order pod CPU, pod memory, pod receive, pod transmit, node CPU, node memory, node receive, node transmit, then, with the pressure opt-in on, CPU pressure, memory pressure, I/O pressure, CPU throttling, and the error SHALL name the first query over it, whichever query returned first. The node network queries count one stream per interface, and a CNI that gives each pod its own host-side interface (Calico `cali*`) adds one per pod name.

#### Scenario: Two queries over the bound

- **WHEN** the pod CPU query returns 1001 series and the node receive query returns 1002
- **THEN** the request fails naming the pod CPU query and the count 1001, on every run

#### Scenario: Per-pod CNI interfaces count toward the bound

- **WHEN** a Calico node ran 999 pod names over the range and the node receive query returns their 999 `cali*` interfaces plus `eth0`, `tunl0` and `vxlan.calico`
- **THEN** the request fails naming the node receive query, the 1000 bound and the count 1002

#### Scenario: Cilium pod endpoints do not count toward the bound

- **WHEN** a request sets a series bound of 3, the node ran one pod, and its root cgroup reports `eth0`, `cilium_host`, `lxc_health` and four `lxc<hash>` interfaces
- **THEN** the node receive and node transmit queries each return 2 streams and the request succeeds

### Requirement: Usage queries are fixed and request-scoped

Every usage query SHALL match the requested `cluster`, the configured `az` and `env` label keys, and `node`, using exact matching with escaped values. It SHALL NOT restrict the namespace to any value (the fixed `namespace!="",pod!=""` matchers of the pod queries are allowed) and SHALL accept no caller-supplied PromQL or metric name. The same request SHALL always render the same query strings.

#### Scenario: No caller PromQL

- **WHEN** a consumer builds a request
- **THEN** the request type has no field accepting a PromQL expression or a metric name

#### Scenario: Value is escaped, not interpreted

- **WHEN** a node name contains a double quote
- **THEN** it is rendered as an escaped string literal and the query matches only that exact node name

#### Scenario: Configured label keys reach every query

- **WHEN** a request binds `az` to `zone` and `env` to `tier`, with `az` `a` and `env` `prod`
- **THEN** the discovery query and every usage query carry `zone="a"` and `tier="prod"`
- **AND** none of them carries an `az` or `env` matcher

### Requirement: Self-metric cardinality stays bounded

Upstream observations for this query SHALL be recorded under fixed query names: one per pod or node usage query, and the label query's fixed name for discovery. With the Application opt-in on, they SHALL also be recorded under the fixed names of the controller-chain queries the batch pod Application lookup issues. With the pressure opt-in on, they SHALL also be recorded under four fixed pressure query names. No existing self-metric SHALL gain a label.

#### Scenario: Fixed names on the duration metric

- **WHEN** a node pod usage request completes
- **THEN** `kube_state_graph_upstream_query_duration_seconds` gains observations only under fixed query names
- **AND** none of them carries the node or cluster name

#### Scenario: Fixed names with the Application opt-in

- **WHEN** a node pod usage request with the Application opt-in on completes
- **THEN** the added observations are recorded only under `kube_pod_owner`, `kube_replicaset_owner`, `kube_job_owner` and the query names of the six controller families of the selected source

#### Scenario: Fixed names with the pressure opt-in

- **WHEN** a node pod usage request with the pressure opt-in on completes
- **THEN** the added observations are recorded only under the four pressure query names, and none carries the node, cluster or a pod name

### Requirement: Cilium pod endpoint interfaces are not reported

A node network interface whose name starts with `lxc` SHALL NOT be reported, and the node receive and transmit queries SHALL NOT return it from the upstream store, so it never counts toward the series bound. These are Cilium's host-side pod endpoints and its `lxc_health` endpoint, whose traffic each pod's own network series already carry. No other interface SHALL be left out on account of its name.

#### Scenario: Cilium pod endpoints left out

- **WHEN** the root cgroup reports `eth0`, `cilium_host`, `cilium_net`, `cilium_vxlan`, `lxc_health`, `lxc1a2b3c4d5e6f` and `lxc0f1e2d3c4b5a`
- **THEN** the node's network lists `cilium_host`, `cilium_net`, `cilium_vxlan` and `eth0`, and no interface whose name starts with `lxc`

#### Scenario: Filtered at the source

- **WHEN** a request is issued
- **THEN** the node receive and node transmit queries each carry a matcher excluding interfaces whose name starts with `lxc`
- **AND** no other usage query carries an interface matcher

#### Scenario: Other CNIs unchanged

- **WHEN** the root cgroup reports `eth0`, `tunl0` and `cali1234`
- **THEN** the node's network lists all three

### Requirement: Pod Applications are opt-in

A request SHALL be able to ask for each pod's ArgoCD Application. With this opt-in and the pressure opt-in both off, the request SHALL issue no query beyond discovery and the eight usage queries. With this opt-in off, every pod's Application SHALL be empty and the result SHALL NOT be marked degraded; every other field is unchanged. "The opt-in" without a name means this one throughout this capability.

#### Scenario: Opt-in off issues no application query

- **WHEN** a request leaves the Application opt-in and the pressure opt-in off
- **THEN** it issues exactly the discovery query and the eight usage queries
- **AND** every pod's Application is empty and the result is not marked degraded

### Requirement: Pod Applications resolve through the batch lookup

With the opt-in on, each pod listed by discovery SHALL carry the Application the batch pod Application lookup's resolution rules give for it, without that lookup's request-size bounds. The rules are evaluated for the request's cluster, `az`, `env`, label keys and selected source, at the range's end, over the window `(end - start) + lookback`. A pod that resolves no Application SHALL carry an empty one.

#### Scenario: Deployment-managed pod on the node

- **WHEN** the opt-in is on and discovered pod `shop/web-abc` is owned through ReplicaSet `web-7d9` by Deployment `web` carrying instance label `shop-app`
- **THEN** the result's `shop/web-abc` carries Application `shop-app`

#### Scenario: Deployment-managed pod under the annotation source

- **WHEN** the opt-in is on, the annotation source is selected, and Deployment `web` carries tracking-id `store:apps/Deployment:shop/web` and instance label `shop-app`
- **THEN** its pods carry Application `store`

#### Scenario: Pod that left before the end

- **WHEN** the opt-in is on and Job pod `shop/job-1` ran on the node only in the first half of the range, with its owner series and its Job's series of the selected source ending there
- **THEN** the result's `shop/job-1` carries the Job's Application

#### Scenario: Ownerless pod

- **WHEN** the opt-in is on and discovered pod `kube-system/etcd-n1` has no controller owner
- **THEN** its Application is empty and the result is not marked degraded

### Requirement: Discovered pods are not capped for the Application lookup

The pods passed to the Application lookup are derived from upstream data, not from the request. They SHALL be chunked and SHALL NOT be rejected or truncated for their count, unlike a caller-supplied batch pod list. They SHALL be the pods that remain after discovery ignores incomplete rows.

#### Scenario: More pods than a caller may request

- **WHEN** the opt-in is on, the series bound is set to 2000, and discovery lists 2000 pods over the range, each with CPU and memory series
- **THEN** the request is not rejected for the pod count and every listed pod is resolved

### Requirement: The Application lookup starts with discovery's result

With the opt-in on, the Application lookup SHALL start as soon as discovery returns, while the usage queries may still be in flight. When discovery lists no pod, no Application query SHALL be issued.

#### Scenario: Application reads overlap the usage queries

- **WHEN** the opt-in is on and the usage queries are held in flight
- **THEN** the pod-owner read is issued after discovery returns and before any usage query completes

#### Scenario: Idle node

- **WHEN** the opt-in is on and discovery lists no pod
- **THEN** no Application query is issued

### Requirement: Usage-only pods carry no Application

A pod listed only through its usage series SHALL carry an empty Application and SHALL NOT be passed to the Application lookup. Such a pod is one that discovery missed, which the same kube-state-metrics store's owner series cannot be relied on to name either. Its absence SHALL NOT mark the result degraded.

#### Scenario: Pod seen only by cAdvisor

- **WHEN** the opt-in is on and a CPU series names pod `ns/p` that discovery did not list
- **THEN** the result lists `ns/p` with an empty Application
- **AND** no Application query names `ns/p`

### Requirement: The opt-in requires an instant querier

With the opt-in on, the querier SHALL also answer routed instant queries. When it also routes by zone, the Application queries SHALL be routed to the request's zone, bound once per request. With the opt-in on and a querier that cannot answer instant queries, the request SHALL fail with the invalid-request error before any query. The querier contract for the opt-in off SHALL NOT change.

#### Scenario: Querier without instant support

- **WHEN** the opt-in is on and the querier answers only label and range queries
- **THEN** the request fails with the invalid-request error and no upstream query is issued

#### Scenario: Router satisfies the opt-in

- **WHEN** the opt-in is on and the querier is the engine's routing table
- **THEN** the request succeeds and every Application query is routed to the request's zone

### Requirement: The opt-in reserves the namespace and pod labels

With the opt-in on, the configured `az` and `env` label keys SHALL also be distinct from `namespace` and `pod`, the rule the batch pod Application lookup applies. A violation SHALL fail the request with the invalid-request error before any upstream query. With the opt-in off, the label-key rules SHALL NOT change.

#### Scenario: Env key bound to pod with the opt-in on

- **WHEN** the opt-in is on and the request's label keys bind `env` to `pod`
- **THEN** the request fails with the invalid-request error and no upstream query is issued

#### Scenario: Env key bound to pod with the opt-in off

- **WHEN** the opt-in is off and the request's label keys bind `env` to `pod`
- **THEN** the request is validated exactly as without this capability

### Requirement: An Application read failure degrades the whole wave

When an Application query fails upstream, the request SHALL still succeed, marked degraded, unless an earlier outcome applies. Every pod's Application SHALL then be empty, never partially filled, and one Warn SHALL name the failed query. Any other Application failure SHALL fail the request. An Application failure SHALL NOT cancel the usage queries; a usage query failure SHALL fail the request and cancel the Application reads.

#### Scenario: Job label read fails

- **WHEN** the opt-in is on, the `kube_job_labels` read fails, and every other query succeeds
- **THEN** the request succeeds with every usage series populated, every Application empty and the result marked degraded
- **AND** no pod carries its CronJob's Application in place of its Job's

#### Scenario: Job annotation read fails

- **WHEN** the opt-in is on, the annotation source is selected, the `kube_job_annotations` read fails, and every other query succeeds
- **THEN** the request succeeds with every usage series populated, every Application empty and the result marked degraded
- **AND** no pod carries its CronJob's Application in place of its Job's

#### Scenario: Application failure that is not an upstream query error

- **WHEN** the opt-in is on and the Application reads stop on an internal failure that is not an upstream query error, such as a recovered panic
- **THEN** the request fails with that error and is not reported as degraded

#### Scenario: Usage query fails while Applications resolve

- **WHEN** the opt-in is on and the pod memory query fails
- **THEN** the request fails with an error naming the memory query, as without the opt-in

#### Scenario: Degraded wave does not hide an empty-data error

- **WHEN** the opt-in is on, discovery lists pods, the pod-owner read fails, and no pod CPU or memory series matched
- **THEN** the request fails with the missing-usage error

### Requirement: Cancellation is not degraded

A cancelled caller or an expired deadline observed by an Application query SHALL NOT be reported as a degraded result. Unless an earlier outcome in the fixed order applies, the request SHALL fail with the context's error.

#### Scenario: Deadline expires during the Application reads

- **WHEN** the opt-in is on, every usage query has returned with CPU and memory series, and the caller's deadline expires while a controller read is in flight
- **THEN** the request returns the deadline error and no result

#### Scenario: Missing usage wins over a deadline seen only by the Application reads

- **WHEN** the opt-in is on, discovery lists pods, no pod CPU or memory series matched, and the deadline expires while a controller read is in flight after every usage query returned
- **THEN** the request fails with the missing-usage error

### Requirement: Application results stay deterministic

Pods' Applications SHALL be a pure function of the upstream data and the request, unaffected by backend or row order.

#### Scenario: Shuffled owner rows

- **WHEN** the same owner rows and the same rows of the selected source are returned in a different order
- **THEN** every pod carries the same Application

### Requirement: Pressure data is opt-in

A request SHALL be able to ask for pressure data. With the pressure opt-in on, it SHALL issue exactly four more range queries, one each for CPU, memory and I/O pressure and one for CPU throttling, on the same start, end, step and lookback. With it off, the queries, the result and the failure behaviour SHALL be exactly those of a request without this feature, and the pressure status SHALL read as not requested. This opt-in needs no instant querier and adds no label-key rule.

#### Scenario: Opt-in off

- **WHEN** a request leaves both opt-ins off
- **THEN** it issues exactly the discovery query and the eight usage queries, and no pressure series is returned

#### Scenario: Opt-in on

- **WHEN** a request turns only the pressure opt-in on
- **THEN** it issues the discovery query, the eight usage queries and the four pressure queries

### Requirement: Pressure series returned

With the pressure opt-in on, the node SHALL carry waiting ratios for CPU, memory and I/O and stalled ratios for memory and I/O, read from node_exporter. Each pod SHALL carry waiting and stalled ratios for all three, read from the pod's own cgroup and never summed over containers. The node SHALL carry no stalled ratio for CPU, which the kernel does not define for a whole machine.

#### Scenario: Pod waiting series

- **WHEN** a pod's tasks waited for CPU for 30 seconds of a 2-minute lookback
- **THEN** its CPU waiting series reads about 0.25 at that step

#### Scenario: Pause container ignored

- **WHEN** the store also holds a pressure series for the pod's pause container
- **THEN** it does not appear in and does not change the pod's series

### Requirement: Throttled series returned

With the pressure opt-in on, each pod SHALL also carry the ratio of CPU periods in which a limit stopped its most throttled container, or the pod itself when the limit is set on the pod.

#### Scenario: Pod without a CPU limit

- **WHEN** a pod sets no CPU limit
- **THEN** its throttled series is empty

#### Scenario: Limit on the pod as a whole

- **WHEN** a pod-level CPU limit stopped a pod in 80 % of its periods and none of its containers was stopped by itself
- **THEN** its throttled series reads about 0.8

### Requirement: Pressure points are returned unaltered

The points of a pressure series SHALL follow the same rule as every other series of the result: exactly those the upstream returned, with non-finite values dropped. A ratio slightly above 1, which scrape timing can produce, SHALL be returned as it is.

#### Scenario: Ratio above one

- **WHEN** the upstream returns a waiting ratio of 1.12
- **THEN** the series carries 1.12 at that step

### Requirement: Pressure data status is explicit

With the pressure opt-in on, the result SHALL state a status for the node's and for the pods' pressure data separately: available, absent when no series matched, or failed when a read failed. For the pods it SHALL also be able to state all-zero, when every pod's cumulative CPU waiting counter read 0 throughout, which means the kernel collected nothing. When only some reads failed, the series that were read SHALL be kept.

#### Scenario: Store without node pressure

- **WHEN** pod pressure series exist and no node_exporter pressure series names the node
- **THEN** the request succeeds with the pod status available and the node status absent

#### Scenario: Kernel without pressure information

- **WHEN** every pod's CPU waiting counter reads 0 at every step
- **THEN** the pod status is all-zero

#### Scenario: One pressure read fails

- **WHEN** the I/O pressure query fails and the CPU and memory ones succeed
- **THEN** the CPU and memory pressure series are returned and both statuses are failed

### Requirement: Throttling counts toward the pod status only

A failed CPU throttling read SHALL mark the pods' pressure status failed and leave the node's as it is. Throttled series alone SHALL NOT make the pods' status available.

#### Scenario: Only the throttling read fails

- **WHEN** the three pressure reads return series and the throttling read fails upstream
- **THEN** the node status is available and the pod status is failed

### Requirement: Pressure series do not decide the outcome

Pressure series SHALL NOT add a pod to the result, SHALL NOT count as observing the node, and SHALL NOT take part in the missing-usage check. A pressure query that matches nothing SHALL NOT fail the request.

#### Scenario: Pressure without usage

- **WHEN** discovery lists pods and pod pressure series exist, but no pod CPU or memory series matched
- **THEN** the request fails with the distinct missing-usage error

### Requirement: Pressure queries are fixed and bounded

Each pressure query SHALL match the requested `cluster`, the configured `az` and `env` label keys and `node` exactly, with escaped values, and SHALL accept no caller-supplied PromQL. A pressure query returns several signals at once; the request's series bound SHALL apply to each signal on its own.

#### Scenario: Signals are counted separately

- **WHEN** the series bound is 1000 and 600 pods each return a CPU waiting and a CPU stalled series
- **THEN** the request succeeds, because neither signal exceeds 1000

#### Scenario: One signal over the bound

- **WHEN** the series bound is 100, the node has 90 pods with CPU usage, and the CPU pressure query returns 101 waiting series
- **THEN** the request fails naming the CPU pressure query, the bound 100 and the count 101
