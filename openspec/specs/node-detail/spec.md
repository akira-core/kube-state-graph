# node-detail Specification

## Purpose

Lets an operator or a Go consumer judge whether a pod affected a whole Kubernetes node over a time window. It puts the node's waiting work (kernel pressure stall information) beside each pod's consumption and the waiting of the pod and its containers, as evidence and without a verdict.

## Requirements

### Requirement: Node detail route

The server SHALL serve `GET /v1/node-detail`, which answers for exactly one node and one time window with one JSON summary. The route SHALL sit behind the same API-key authentication and admission control as every other `/v1/*` route, and adding it SHALL NOT change any existing route, response body or graph build.

#### Scenario: Summary for one node

- **WHEN** a client sends `GET /v1/node-detail?cluster=c1&az=zone-a&env=prod&node=worker-1&start=<t0>&end=<t1>` and the node's series exist
- **THEN** the server returns 200 with a summary of that node and of the pods that ran on it in the window

#### Scenario: Missing API key

- **WHEN** API keys are configured and a request carries no valid `X-API-Key`
- **THEN** the server returns 401 and issues no upstream query

#### Scenario: Existing routes unchanged

- **WHEN** the same upstream data is read through `/v1/graph`, `/v1/storage-graph` or `/v1/k8s-graph`
- **THEN** each body is byte-identical to the one served before this capability existed

### Requirement: Node identity parameters

`cluster` (the RAW name), `az`, `env` and `node` SHALL each be required and carry one distinct non-empty value. Errors SHALL be reported in this order: window errors and the 2-minute minimum, `missing_cluster`, `missing_az`, `missing_env`, `missing_node`, `invalid_scope` (two different values, or a value over 253 bytes, not valid UTF-8 or holding a control character), then the `--max-window` cap. Each is a 400 without any upstream query. Any other parameter SHALL be ignored.

#### Scenario: Missing node

- **WHEN** a request carries a valid window, `cluster`, `az` and `env` but no `node`
- **THEN** the server returns 400 with `reason: "missing_node"`

#### Scenario: Two different nodes

- **WHEN** a request carries `node=worker-1&node=worker-2`
- **THEN** the server returns 400 with `reason: "invalid_scope"` and a message naming `node`

#### Scenario: Repeated identical value

- **WHEN** a request carries `node=worker-1&node=worker-1`
- **THEN** the request is treated as `node=worker-1`

#### Scenario: Window error comes first

- **WHEN** a request carries no `end` and no `node`
- **THEN** the server returns 400 with `reason: "missing_end"`

#### Scenario: Unknown parameter

- **WHEN** a request also carries `namespace=shop`
- **THEN** the response is the same as without it

### Requirement: The unknown cluster bucket has no node detail

A request whose `cluster` is `unknown` SHALL be rejected with 400 `invalid_scope` before any upstream query. The graph routes use that value for series without a `cluster` label, which cannot be tied to one node.

#### Scenario: Cluster unknown

- **WHEN** a request carries `cluster=unknown`
- **THEN** the server returns 400 with `reason: "invalid_scope"` and issues no upstream query

### Requirement: Node detail window

A window shorter than 2 minutes SHALL be rejected with 400 `invalid_range`, because no rate can be read from it. After validation the window SHALL be moved to the same end-alignment grid the graph routes use, keeping its length. A fraction of a second in that length SHALL be dropped, as on the graph routes.

#### Scenario: Fractional window

- **WHEN** a request's `start` is `2026-05-01T12:00:00.5Z` and its `end` is `2026-05-01T12:05:00Z`
- **THEN** the request succeeds and is evaluated over 299 seconds

#### Scenario: Window too short

- **WHEN** a request's `end` is 90 seconds after its `start`
- **THEN** the server returns 400 with `reason: "invalid_range"`

#### Scenario: Shortest accepted window

- **WHEN** a request's `end` is exactly 2 minutes after its `start`
- **THEN** the request is accepted

#### Scenario: Viewers share one evaluation instant

- **WHEN** two requests for one node carry windows of equal length whose ends fall in the same 30-second grid step
- **THEN** both are answered from identical upstream queries

### Requirement: Window is evaluated in steps

Every figure except the node's `capacity`, its last value in the window, SHALL be computed over evaluation steps whose spacing depends only on the window length: the shortest of 1, 2, 5, 10, 15 and 30 minutes and 1, 2, 6, 12 and 24 hours that gives at most 300 steps, or for a longer window the fewest whole days that do. The value at a step SHALL be read over the larger of the spacing and 2 minutes. Steps SHALL fall on whole multiples of the spacing since the Unix epoch.

#### Scenario: One-hour window

- **WHEN** the window is 1 hour
- **THEN** figures are computed over 1-minute steps, each read over 2 minutes

#### Scenario: One-day window

- **WHEN** the window is 24 hours
- **THEN** figures are computed over 5-minute steps, each read over 5 minutes

#### Scenario: End between two steps

- **WHEN** a 24-hour window ends at 12:04:30
- **THEN** the last step is 12:00:00, and what happened after it is in no figure but `capacity` and the `utilization_under_pressure` divided by it

### Requirement: Steps without node data are left out

A step SHALL count toward the figures read from cAdvisor only when the node's cAdvisor CPU series had a sample both in the 2 minutes before the step and in the 2 minutes before the start of its lookback. Any other step SHALL be left out for the node and every pod alike, together with its pressure weight, because it is missing data and not zero usage. The node's own waiting figures SHALL NOT be affected.

#### Scenario: Scrapes fail while the node is starved

- **WHEN** the node used 15 of 16 cores while it waited, and its cAdvisor series have no sample for half of that time
- **THEN** the node's CPU `utilization_under_pressure` is about 0.9, not about half of that

### Requirement: Pods listed in a node detail

The summary SHALL list every pod kube-state-metrics placed on the node during the window or the one lookback before its start, and every pod a CPU or memory usage series names, ordered by namespace and then name. The order SHALL NOT express a ranking. A pod known only from usage series, or listed without a `uid` label, SHALL carry no UIDs.

#### Scenario: Pod that left the node

- **WHEN** pod `shop/job-1` ran on the node only in the first half of the window
- **THEN** the summary lists `shop/job-1`

#### Scenario: Pod info without UIDs

- **WHEN** the store drops the `uid` label from `kube_pod_info` and the pod runs in the host network
- **THEN** the summary lists the pod with no UIDs and its host-network flag set

#### Scenario: Order is by name

- **WHEN** pod `b/y` used more CPU than pod `a/x`
- **THEN** `a/x` is listed first

#### Scenario: Idle node

- **WHEN** no pod ran on the node and the node's own usage series exist
- **THEN** the server returns 200 with an empty pod list

### Requirement: PSI figures are recognisable

Every ratio read from pressure stall information SHALL sit in an object named `psi` inside its resource object, for the node, each pod and each container, and nothing else SHALL sit there. When no ratio of a resource is known its `psi` object SHALL be absent.

#### Scenario: Node and pod ratios

- **WHEN** pressure data is available for the node and for pod `shop/web`
- **THEN** `node.cpu.psi` carries `waiting` and `waiting_peak`, and the pod's `cpu.psi` carries `waiting`, `waiting_under_pressure`, `stalled` and `stalled_under_pressure`

#### Scenario: Pod without pressure data

- **WHEN** no pressure series names pod `shop/api`
- **THEN** its `cpu` object carries its usage and no `psi` object

### Requirement: Node waiting ratio

For CPU, memory and I/O the summary SHALL report the fraction of time in which at least one task on the node was waiting for that resource: the mean over every step that has node pressure data (`waiting`) and the highest such step (`waiting_peak`). For memory and I/O, but not for CPU, where the kernel does not define it for a whole machine, it SHALL also report the mean fraction in which every non-idle task was waiting (`stalled`). A ratio above 1 SHALL be reported as 1.

#### Scenario: Short burst in a long window

- **WHEN** the node's CPU waiting ratio was 0.6 for one fifth of the window and 0.01 otherwise
- **THEN** the node's CPU `waiting` is about 0.13 and `waiting_peak` is about 0.6

#### Scenario: Measured ratio above one

- **WHEN** the upstream computes a waiting ratio of 1.12 for a fully saturated node
- **THEN** the summary reports 1

#### Scenario: CPU stalled is not reported

- **WHEN** the node's pressure data is available
- **THEN** the node's CPU `psi` object carries no `stalled` field

### Requirement: Usage over the window

The summary SHALL report the mean CPU cores and mean working-set bytes of the node and of each pod over the counted steps. Time in which a pod has no sample SHALL count as zero, also within one step's lookback, so the figure is the pod's average claim on the node, not its average while running.

#### Scenario: Short-lived pod

- **WHEN** a pod used 2 cores for one twelfth of the window and did not exist otherwise
- **THEN** its CPU `usage` is about 0.17

#### Scenario: Restarting pod

- **WHEN** a pod's container restarts every 5 minutes and runs for 60 seconds at 4 cores each time, over a 24-hour window
- **THEN** its CPU `usage` is about 0.8, not 4

#### Scenario: Pod without usage samples

- **WHEN** kube-state-metrics lists a pod for which no usage series exists, while other pods have usage series
- **THEN** the pod is listed without usage figures

### Requirement: Usage under pressure

For each resource, a figure named `..._under_pressure` SHALL be the mean of the value over the counted steps, weighted by the node's waiting ratio for that resource at each step, with a step in which a pod has no sample counting as zero. The same weights SHALL be used for the node and every pod. `throttled_under_pressure` uses them too but is a share of periods, so a step without periods does not count for it.

#### Scenario: Pod that bursts while the node waits

- **WHEN** a pod used 13 cores for one fifth of the window while the node's CPU waiting ratio was 0.6, and 1 core during the rest while the ratio was 0.01
- **THEN** its CPU `usage_under_pressure` is about 12, far above its CPU `usage` of about 3.4

#### Scenario: Pod pushed aside

- **WHEN** another pod fell from 3 cores to 1.5 cores in the same steps
- **THEN** its CPU `usage_under_pressure` is below its CPU `usage`

#### Scenario: Pod absent during the pressure

- **WHEN** the node waited, and a pod with usage samples ran only outside those steps
- **THEN** its `usage_under_pressure` is 0, not missing

### Requirement: Weighting needs pressure and usage in one store

Under-pressure figures SHALL be computed only where one upstream store holds both the node's pressure series and the cAdvisor series. When no store holds both, every under-pressure figure and what derives from it SHALL be omitted, never 0, and all other figures SHALL still be reported. A Warn SHALL be logged when, in that case, the node's CPU waiting ratio is above 0.

#### Scenario: Two kubelet stores in one zone

- **WHEN** a zone has two stores serving the `kubelet` family, one holding only node_exporter series and the other only cAdvisor series, and the node waited for CPU
- **THEN** the server returns 200 with the node's `waiting`, every pod's `usage` and `waiting`, and no under-pressure figure

### Requirement: No pressure observed

When the node's waiting ratio for a resource is available and zero at every step, the summary SHALL report `waiting` as 0 and SHALL omit every under-pressure figure, share and `other_waiting_pods` of that resource, for the node, every pod and every container.

#### Scenario: Node without I/O waiting

- **WHEN** the node's I/O waiting ratio is 0 throughout the window
- **THEN** the node's I/O `waiting` is 0
- **AND** no pod or container carries I/O `waiting_under_pressure` or `stalled_under_pressure`, and no pod I/O `other_waiting_pods`

### Requirement: Share of the node's use

For CPU and memory each pod SHALL carry its `share`: its usage under pressure divided by the node's usage under pressure for the same resource. The node SHALL carry `unattributed_share`: 1 minus the sum of the pod shares, never below 0. It covers system daemons and pods whose series are missing.

#### Scenario: Daemon outside pods

- **WHEN** a system daemon used 12 of the node's 15 busy cores while the node waited
- **THEN** the pods' CPU shares sum to about 0.2 and the node's CPU `unattributed_share` is about 0.8

#### Scenario: Node usage missing

- **WHEN** pod usage series exist but the node's own usage series do not
- **THEN** no pod carries a `share` and the node carries no `unattributed_share`

### Requirement: Node capacity

For CPU and memory the summary SHALL report the node's `capacity` as kube-state-metrics states it, and `utilization_under_pressure`: the node's usage under pressure divided by that capacity. When the capacity is not known both SHALL be omitted, and nothing else SHALL change.

#### Scenario: Waiting on an idle node

- **WHEN** one pod held back by its own CPU limit makes the node's CPU waiting ratio 0.74 while 0.5 of 8 cores are used
- **THEN** the node's CPU `utilization_under_pressure` is about 0.06, which shows that the node itself was not full

#### Scenario: Capacity series missing

- **WHEN** no capacity series names the node
- **THEN** `capacity` and `utilization_under_pressure` are absent and every other figure is reported

### Requirement: Pod waiting ratio

For CPU, memory and I/O each pod SHALL carry the fraction of time in which at least one of its tasks was waiting, as a mean over the counted steps (`waiting`) and weighted by the node's waiting (`waiting_under_pressure`), both at most 1. The value SHALL be the pod's own, never a sum over its containers. It says that the pod was held up, not that it held up others.

#### Scenario: Two containers waiting together

- **WHEN** both containers of a pod wait during the same half of the window
- **THEN** the pod's `waiting` is about 0.5, not 1

#### Scenario: Sandbox series is not the pod

- **WHEN** a container runtime also exports pressure for the pod's pause container
- **THEN** that series does not affect the pod's figures

#### Scenario: One pod without pressure series

- **WHEN** pressure series exist for other pods but none for `shop/web`
- **THEN** `shop/web` carries its usage and no waiting figure

### Requirement: Pod stalled ratio

For CPU, memory and I/O each pod SHALL also carry the fraction of time in which every non-idle task of the pod was waiting at once: `stalled` over the counted steps and `stalled_under_pressure` weighted by the node's waiting, both at most 1. In that time the pod did no work at all, while `waiting` alone means that part of it was held up.

#### Scenario: Pod that stands still

- **WHEN** at least one task of pod `shop/api` waited for I/O in 70 % of the time the node waited, and all of its non-idle tasks waited together in 60 % of it
- **THEN** its I/O `psi` carries `waiting_under_pressure` of about 0.7 and `stalled_under_pressure` of about 0.6

#### Scenario: One slow worker

- **WHEN** one of a pod's threads waits for I/O throughout the window while others keep working
- **THEN** its I/O `waiting` is about 1 and its I/O `stalled` is about 0

### Requirement: Container pressure

Each pod SHALL carry `containers`, ordered by name, with one entry for every container of it that a pressure series names in the window. An entry SHALL carry the container's `name` and, in `cpu`, `memory` and `io`, a `psi` object with the four ratios a pod has, and nothing else. Successive runs of one container SHALL count as one container with their waiting added up. A pod without such a series SHALL carry no `containers`, and such a series SHALL NOT add a pod.

#### Scenario: Main container waits, sidecar does not

- **WHEN** container `app` of a pod waited for I/O in 70 % of the time the node waited and its `sidecar` in 2 %
- **THEN** the entry `app` carries I/O `waiting_under_pressure` of about 0.7 and the entry `sidecar` about 0.02

#### Scenario: Container that restarts often

- **WHEN** a container runs for 60 seconds, restarts every 2 minutes, and waits in 40 % of the time it runs, over a 24-hour window
- **THEN** its one entry carries a `waiting` of about 0.2

#### Scenario: Pause container

- **WHEN** a container runtime also exports pressure for the pod's pause container
- **THEN** `containers` has no entry for it

#### Scenario: Store keeps container series only

- **WHEN** a store holds pressure series of containers and none of the pods themselves
- **THEN** `pod_psi_status` is `absent`, `container_psi_status` is `available`, each pod carries its `containers`, and no pod ratio is derived from them

### Requirement: CPU limit throttling

Each pod with a CPU limit SHALL carry `throttled_under_pressure`: the share of CPU scheduling periods in which a limit stopped its most throttled container, or the pod itself when the limit is set on the pod, weighted by the node's CPU waiting. It SHALL be omitted, never 0, when no such series names the pod, because that means either no limit or missing data.

#### Scenario: Pod held back by its own limit

- **WHEN** a pod's limit stopped it in 95 % of its periods while the node waited
- **THEN** its CPU `throttled_under_pressure` is 0.95

#### Scenario: Sidecar that is not throttled

- **WHEN** a pod's main container was stopped in 95 % of its periods and its limited sidecar in none
- **THEN** the pod's CPU `throttled_under_pressure` is 0.95, not about half of that

#### Scenario: Limit on the pod as a whole

- **WHEN** a pod of two containers has a pod-level CPU limit that stopped it in 80 % of its periods, and neither container was stopped by itself
- **THEN** its CPU `throttled_under_pressure` is 0.8, not 0

#### Scenario: Pod without a limit

- **WHEN** a pod sets no CPU limit
- **THEN** it carries no `throttled_under_pressure`

### Requirement: Other waiting pods

For each resource every pod SHALL carry `other_waiting_pods`: how many other listed pods had a `waiting_under_pressure` of at least 0.1. The body SHALL state that cutoff as `waiting_threshold`. The cutoff is a counting rule only and SHALL NOT hide or label any pod. The count SHALL be omitted for a resource for which no pod's `waiting_under_pressure` is known.

#### Scenario: One pod hurts many

- **WHEN** pod A used most of the node's CPU, and pods B, C and D have CPU `waiting_under_pressure` of 0.6, 0.4 and 0.02
- **THEN** pod A carries CPU `other_waiting_pods` 2 and pod B carries 1

#### Scenario: Only the limited pod waited

- **WHEN** the only pod at or above the cutoff is the one held back by its own CPU limit
- **THEN** that pod carries CPU `other_waiting_pods` 0

### Requirement: I/O is reported as pressure only

For I/O the node, each pod and each container SHALL carry PSI ratios, and each pod `other_waiting_pods`, and nothing else: no bytes, operations, share or `unattributed_share`. The figures say that work waited for storage and whose work it was, not which pod used the storage.

#### Scenario: Pods held up by storage

- **WHEN** the node's I/O waiting ratio was 0.8 for part of the window, and in that part pods A, B and C waited for I/O in a fraction 0.05, 0.7 and 0.5 of the time
- **THEN** `node.io.psi.waiting_peak` is about 0.8, B and C carry I/O `waiting_under_pressure` of about 0.7 and 0.5, and pod A carries I/O `other_waiting_pods` 2
- **AND** no field names a pod as the user of the storage

#### Scenario: No I/O usage figures

- **WHEN** the store holds `container_fs_*` series for the node and its pods
- **THEN** they are not read, and no `io` object carries a figure outside `psi` except `other_waiting_pods`

### Requirement: Pressure data status

The summary SHALL state the status of the node's, the pods' and the containers' pressure data separately: `available`; `absent` when no series matched; `failed` when that read failed; and for pods and containers also `all_zero` when each of their cumulative CPU waiting counters is zero, which a kubelet before Kubernetes 1.36 reports when the kernel does not collect pressure. A failed `..._under_pressure` read SHALL change no status.

#### Scenario: Node pressure absent

- **WHEN** no node_exporter pressure series names the node but usage series exist
- **THEN** the server returns 200 with the node status `absent`, usage present, and no waiting or under-pressure figure for the node, any pod or any container except the `waiting` and `stalled` of pods and containers

#### Scenario: Counters that are always zero

- **WHEN** every pod's CPU waiting counter on the node reads 0
- **THEN** the pod status is `all_zero`

#### Scenario: One under-pressure read fails

- **WHEN** only the I/O under-pressure query fails upstream
- **THEN** all three statuses stay `available`, every `waiting` and `stalled` figure and all CPU and memory figures are present, and `failed_inputs` is `["io_under_pressure"]`

### Requirement: Unknown waiting is never zero

Under any pressure status but `available`, the figures that status covers SHALL be omitted, never 0. For the node and the pods these are everything in `psi`, and for the pods also `other_waiting_pods`; for the containers it is `containers` as a whole. Pressure of one level SHALL NOT be used in place of another's.

#### Scenario: Pod counters all zero

- **WHEN** the pod status is `all_zero`
- **THEN** no pod carries a `psi` object or `other_waiting_pods`

#### Scenario: Pod pressure never stands in for the node

- **WHEN** the node status is `absent` and a pod's own `waiting` is 0.9
- **THEN** the summary reports no node waiting figure

### Requirement: Figures the weighting store lacks are omitted

A pod's or container's under-pressure figure SHALL be omitted when the store that computed the under-pressure figures returned no figure of that kind for any pod. `unattributed_share` SHALL be omitted when a pod's usage is known but its usage under pressure is not.

#### Scenario: Weighting store holds no pod pressure

- **WHEN** pod pressure is available, and the store that computed the under-pressure figures holds none
- **THEN** each pod carries `waiting` and no `waiting_under_pressure` or `other_waiting_pods`

### Requirement: Optional reads degrade

A failed upstream read of pressure, capacity or controller data SHALL NOT fail the request. What depends on it SHALL be omitted. Its name SHALL appear in the sorted `failed_inputs`, absent when nothing failed. The names SHALL be `application_labels`, `capacity`, `container_pressure`, `container_under_pressure`, `controllers`, `cpu_under_pressure`, `io_under_pressure`, `memory_under_pressure`, `node_pressure` and `pod_pressure`.

#### Scenario: Capacity read fails

- **WHEN** only the capacity query fails upstream
- **THEN** the server returns 200 with `failed_inputs: ["capacity"]`, no `capacity` or `utilization_under_pressure`, and every other figure

#### Scenario: Container pressure read fails

- **WHEN** only the container pressure query fails upstream
- **THEN** `container_psi_status` is `failed`, no pod carries `containers`, every pod and node figure is present, and `failed_inputs` is `["container_pressure"]`

#### Scenario: Missing is not failed

- **WHEN** the capacity query succeeds and matches nothing
- **THEN** `failed_inputs` does not name it

#### Scenario: Node pressure read fails

- **WHEN** the node pressure query fails upstream
- **THEN** the node status is `failed` and `failed_inputs` names `node_pressure`

### Requirement: Required reads fail the request

A failed read of the pod list, pod CPU, pod memory or node usage SHALL fail the request with 502 `upstream`, and a request whose own deadline passed or whose client left SHALL fail as such, never as a summary with failed inputs.

#### Scenario: Pod CPU read fails

- **WHEN** the pod CPU query fails upstream
- **THEN** the server returns 502 with `reason: "upstream"` and no partial summary

#### Scenario: Deadline passes during an optional read

- **WHEN** the request's deadline passes while only the capacity query is outstanding
- **THEN** the server returns 504 with `reason: "timeout"`

### Requirement: Unobserved node

When kube-state-metrics lists no pod on the node and none of its CPU or memory usage series has a value at a counted step, the server SHALL return 404 with `reason: "node_not_observed"` and a message naming the cluster, `az`, `env` and node it looked for. It SHALL NOT return an empty summary, because a mistyped name and an absent node look the same.

#### Scenario: Mistyped node name

- **WHEN** a request names a node that no series carries
- **THEN** the server returns 404 with `reason: "node_not_observed"`

#### Scenario: Zone no store declares

- **WHEN** a request's `az` matches no store in the routing table
- **THEN** the server returns 404 with `reason: "node_not_observed"`

### Requirement: Pods without any usage series

When kube-state-metrics lists pods on the node but no pod CPU or memory series has a value at a counted step, the server SHALL return 404 with `reason: "no_usage_series"`. The cAdvisor series are missing, lack the identity labels, or began less than one lookback before the last step; only in the last case can a later request help.

#### Scenario: Wrong labels on cAdvisor series

- **WHEN** five pods are listed on the node and no pod CPU or memory series carries its `node` label
- **THEN** the server returns 404 with `reason: "no_usage_series"`

### Requirement: Node detail series bound

A node detail SHALL list at most 1000 pods and 5000 containers. When the pod list or any one signal of a read is longer than the bound for its kind, the CFS periods of containers with a CPU limit excepted, or the pod list exceeds the label query's own limit, the server SHALL return 400 with `reason: "too_many_series"` and a message naming the bound and advising a shorter window. It SHALL NOT return a truncated list.

#### Scenario: Pod churn over a long window

- **WHEN** 1200 short-lived pods with CPU usage ran on the node during the window
- **THEN** the server returns 400 with `reason: "too_many_series"`

#### Scenario: More containers than pods

- **WHEN** 600 pods with three containers each ran on the node during the window
- **THEN** the server returns 200 and lists 1800 containers

#### Scenario: Pods only kube-state-metrics saw

- **WHEN** kube-state-metrics lists 10001 pods on the node over a week-long window and few of them have usage series
- **THEN** the server returns 400 with `reason: "too_many_series"`, not 502

#### Scenario: Many containers with a CPU limit

- **WHEN** no container pressure is available and the node ran 900 pods with 5400 containers that have a CPU limit during the window
- **THEN** the server returns 200, because the summary lists no container

### Requirement: Node detail body

The body SHALL carry `apiVersion`, `node`, `pod_psi_status`, `container_psi_status`, `waiting_threshold` and `pods`, plus `failed_inputs` when a read failed. `node` SHALL carry the composed cluster identity, the node name, its `psi_status` and one object each for `cpu`, `memory` and `io`; each pod SHALL carry its namespace, name, UIDs, host-network flag, `application` when known, the same three objects and its `containers`.

#### Scenario: Cluster identity

- **WHEN** a request names cluster `c1`, `az` `zone-a` and `env` `prod`
- **THEN** `node.cluster` is `zone-a-prod-c1`, the identity the graph routes use

#### Scenario: Not the graph shape

- **WHEN** a node detail is returned
- **THEN** the body carries no `clusters` and no `elements`

### Requirement: Node detail body leaves out what it does not know

A figure that is not known SHALL be absent, never null or 0. The body SHALL NOT carry `start`, `end` or a time of evaluation.

#### Scenario: Known zero and unknown figure

- **WHEN** a pod's memory `waiting` is known to be 0 and its CPU usage is not known
- **THEN** its memory `psi` object carries `waiting` 0 and its `cpu` object carries no `usage`

#### Scenario: Evaluation time

- **WHEN** a node detail is returned
- **THEN** no field states the window or the time the figures were computed

### Requirement: Evidence without a verdict

The summary SHALL NOT carry a field that names a cause, a culprit, a severity or a yes/no answer. One threshold cannot tell a contended node from a pod held back by its own limit, and a wrong name would lead an operator to evict the wrong pod.

#### Scenario: Self-limited pod

- **WHEN** one pod held back by its own CPU limit is the only cause of the node's CPU waiting
- **THEN** the body shows a high node waiting ratio, a low `utilization_under_pressure`, that pod's high `throttled_under_pressure` and its `other_waiting_pods` of 0
- **AND** no field states that the pod affected the node

### Requirement: Node detail is deterministic

The body SHALL be a pure function of the aligned window, the node identity and the upstream data. Figures SHALL be rounded to 6 significant digits, UIDs SHALL be ascending, and the order in which the upstream returns series SHALL NOT change the body.

#### Scenario: Upstream order changes

- **WHEN** the same upstream data is returned with series in a different order
- **THEN** the body is byte-identical

### Requirement: Node detail load is bounded and shared

One node detail SHALL issue at most 13 logical upstream queries for its figures and pod list, one of which reads the steps to leave out, whatever the number of pods or containers or the window length. For Applications it SHALL add at most two rounds of controller reads by name, at most 100 names per query, and none when kube-state-metrics places more than 1000 pods on the node. Every query SHALL be eligible for the query-result cache and for coalescing.

#### Scenario: Many viewers of one node

- **WHEN** 20 clients ask for the same node and equal windows within one end-alignment step and one cache lifetime
- **THEN** each query reaches a store once

#### Scenario: Large node

- **WHEN** the node ran 300 pods owned by 300 ReplicaSets
- **THEN** the figures and the pod list take no more queries than for a node with one pod, and the controller reads stay within two rounds, no query naming more than 100 controllers

### Requirement: A node detail is not a graph build

A node detail is not a graph build: it SHALL read no `ALERTS` and no service-graph series, SHALL NOT change a last-build gauge or a build or serialise duration histogram, and has no request key or body version. Its timeout is still counted in `kube_state_graph_build_rejected_total`. A reload of the routing table MAY fall between two of its queries.

#### Scenario: Alert store down

- **WHEN** the store serving `ALERTS` is unreachable
- **THEN** the node detail is unaffected

### Requirement: Node detail errors do not leak upstream details

An error body of this route SHALL carry only fixed text, the request's own bounded values, a server limit, the name of the logical query that failed, and the number of pods listed on the node. It SHALL NOT carry an upstream address, query text or error text.

#### Scenario: Store unreachable

- **WHEN** a store refuses the connection
- **THEN** the 502 body names at most the logical query that failed and no host, port or URL

### Requirement: Node detail for Go consumers

The engine SHALL offer the same summary in-process: as a lookup that takes a typed request, and as an engine method that takes the route's query parameters and returns the body the route would serve. Invalid parameters SHALL give the route's reason. An engine built on a querier that cannot route by family SHALL return a distinct error a caller can test for, before any query.

#### Scenario: Same body as the route

- **WHEN** the same parameters are sent to the route and to the engine method against the same data
- **THEN** both give byte-identical bodies

#### Scenario: Engine without a router

- **WHEN** an engine was built from a plain querier
- **THEN** the call returns the distinct error and issues no query

#### Scenario: Testable outcomes

- **WHEN** a Go consumer asks for a node no series names
- **THEN** it receives the same distinct unobserved-node error the node pod usage lookup returns

#### Scenario: Caller changes a result

- **WHEN** a Go consumer modifies a returned summary
- **THEN** a later identical request returns the original values

### Requirement: Pod controller behind a node detail's Application

The direct controller of a listed pod SHALL come from the `created_by_kind` and `created_by_name` labels of its `kube_pod_info` series on the node. A ReplicaSet SHALL be replaced by the Deployment that owns it; among several controllers, the smallest `(kind, name)` after that replacement SHALL win. Controllers SHALL be read over the span the pod list covers.

#### Scenario: Deployment-managed pod

- **WHEN** pod `shop/web-7d9-x` was created by ReplicaSet `web-7d9`, which Deployment `web` owns
- **THEN** its `application` is that of Deployment `web`

#### Scenario: CronJob-managed pod

- **WHEN** a pod was created by Job `nightly-29`, which has no Application of its own in the selected source and which CronJob `nightly` controls
- **THEN** its `application` is that of CronJob `nightly`

#### Scenario: Pod without a controller

- **WHEN** both `created_by` labels are empty or `<none>`, or the store drops them, or the pod is known only from usage series
- **THEN** the pod is listed without `application`

### Requirement: Controller reads of a node detail degrade

Under the label source a failed label family SHALL be named `application_labels` in `failed_inputs`, and only the pods whose Application depends on it SHALL have none. A failed `kube_job_labels` read SHALL also withhold the CronJob's Application from the pods of Jobs. When any other controller read fails, an annotation family under the annotation source included, no pod SHALL carry `application` and `failed_inputs` SHALL name `controllers`. Neither SHALL change any figure or fail the request.

#### Scenario: Label read fails

- **WHEN** only the `kube_deployment_labels` query fails and Deployment `shop/web` carries tracking-id `storefront:apps/Deployment:shop/web`
- **THEN** its pods carry no `application`, no annotation query is issued, and `failed_inputs` is `["application_labels"]`

#### Scenario: One label family fails

- **WHEN** only the `kube_cronjob_labels` query fails and Deployment `shop/web` carries label value `web-prod`
- **THEN** its pods carry `application` `web-prod` and `failed_inputs` is `["application_labels"]`

#### Scenario: Job label read fails

- **WHEN** only the `kube_job_labels` query fails, and a pod's Job is controlled by CronJob `nightly`, which carries label value `reports`
- **THEN** the pod carries no `application`, never `reports`, and `failed_inputs` is `["application_labels"]`

#### Scenario: Annotation read fails

- **WHEN** under the annotation source only the `kube_cronjob_annotations` query fails and Deployment `shop/web` carries tracking-id `storefront:apps/Deployment:shop/web`
- **THEN** the server returns 200 with every figure, no pod carries `application`, and `failed_inputs` is `["controllers"]`

#### Scenario: Owner read fails

- **WHEN** only the `kube_replicaset_owner` query fails
- **THEN** the server returns 200 with every figure, no pod carries `application`, and `failed_inputs` is `["controllers"]`

### Requirement: Application of a node detail's pods

Each listed pod that resolves an ArgoCD Application SHALL carry it as `application`, from the selected source, by the rules of the `cluster-topology-source` capability. A pod that resolves none SHALL carry no `application`. The body SHALL NOT report the controller.

#### Scenario: Only the selected source is read

- **WHEN** the pod's Deployment carries label value `web-prod` and tracking-id `storefront:apps/Deployment:shop/web`
- **THEN** its `application` is `web-prod` under the label source and `storefront` under the annotation source, and the pod carries no `owner`

#### Scenario: Nothing in the selected source

- **WHEN** under the label source the pod's Deployment carries a tracking-id and no instance label
- **THEN** the pod carries no `application`, and `failed_inputs` names neither `application_labels` nor `controllers`

#### Scenario: Same Application as the graph

- **WHEN** a pod ran only on this node, its `kube_pod_info` names its controller, the owners, labels and tracking-ids of its controllers did not change during the window or the one lookback before it, and `/v1/k8s-graph` is asked for it over the same window
- **THEN** both report the same `application`

### Requirement: The steps to leave out are read once

One node detail SHALL read which steps to leave out in one query, and every figure read from cAdvisor SHALL leave out the steps it names. A store MAY evaluate that query at an earlier instant than the window's end. The steps SHALL then be read against the window that ends at that instant, and a later step SHALL be left out of every figure read from cAdvisor.

#### Scenario: Window with a scrape gap

- **WHEN** a node's cAdvisor series have no sample for 20 minutes of a 24-hour window
- **THEN** the body is the one obtained when each query for figures read from cAdvisor determines the steps itself

#### Scenario: Store evaluates a recent window earlier

- **WHEN** a window of 12 steps ends now, the store evaluates it 30 seconds earlier, and the node's first sample is newer than the first step of that earlier window
- **THEN** that step is left out and no divisor counts it

### Requirement: Figures do not depend on the query for the steps

When the stores' answers do not settle every step, including when the query fails or takes more than a third of the time the request has left, each query for figures read from cAdvisor SHALL determine the steps from the series of the store it reads, with the same rule. That failure SHALL NOT fail the request, omit a figure, or appear in `failed_inputs`. A request whose own deadline passed or whose client left meanwhile SHALL fail as such.

#### Scenario: Query for the steps fails

- **WHEN** only the query for the steps to leave out fails upstream
- **THEN** the server returns 200 with every figure, and `failed_inputs` is absent

#### Scenario: Query for the steps never answers

- **WHEN** a request has 15 seconds and the store does not answer the query for the steps
- **THEN** the queries for figures read from cAdvisor start after 5 seconds and the body holds every figure

#### Scenario: Client leaves while the steps are read

- **WHEN** the client disconnects before the steps to leave out are known
- **THEN** no figure query is started

### Requirement: Figures without a sample in the window are unknown

A step near the window's start can count on samples from before the window. When the store that answers holds no sample inside the window of any series summed for pod usage, pod pressure or container pressure, those figures SHALL be omitted.

#### Scenario: Window begins as scraping stops

- **WHEN** a 2-minute window begins at the last cAdvisor sample before a gap that outlasts the window
- **THEN** no pod carries a CPU `usage`
