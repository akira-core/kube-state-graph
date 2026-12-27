# Spec Delta

## ADDED Requirements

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

## MODIFIED Requirements

### Requirement: Node pod usage is an embedder-only query

The engine SHALL expose a node pod usage query to Go consumers, issued against the live routing table. The query and its time series SHALL have no HTTP route; the window summary the `node-detail` capability serves is a separate lookup. Adding the query SHALL NOT change any existing HTTP route, response body or graph build.

#### Scenario: No HTTP surface

- **WHEN** the server is started with this capability present
- **THEN** no `/v1/*` route serves node pod usage time series
- **AND** every existing route returns byte-identical bodies for identical upstream data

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

### Requirement: Self-metric cardinality stays bounded

Upstream observations for this query SHALL be recorded under fixed query names: one per pod or node usage query, and the label query's fixed name for discovery. With the Application opt-in on, they SHALL also be recorded under the fixed names of the nine controller-chain queries the batch pod Application lookup issues. With the pressure opt-in on, they SHALL also be recorded under four fixed pressure query names. No existing self-metric SHALL gain a label.

#### Scenario: Fixed names on the duration metric

- **WHEN** a node pod usage request completes
- **THEN** `kube_state_graph_upstream_query_duration_seconds` gains observations only under fixed query names
- **AND** none of them carries the node or cluster name

#### Scenario: Fixed names with the Application opt-in

- **WHEN** a node pod usage request with the Application opt-in on completes
- **THEN** the added observations are recorded only under `kube_pod_owner`, `kube_replicaset_owner`, `kube_job_owner` and the six controller-annotation query names

#### Scenario: Fixed names with the pressure opt-in

- **WHEN** a node pod usage request with the pressure opt-in on completes
- **THEN** the added observations are recorded only under the four pressure query names, and none carries the node, cluster or a pod name

### Requirement: Pod Applications are opt-in

A request SHALL be able to ask for each pod's ArgoCD Application. With this opt-in and the pressure opt-in both off, the request SHALL issue no query beyond discovery and the eight usage queries. With this opt-in off, every pod's Application SHALL be empty and the result SHALL NOT be marked degraded; every other field is unchanged. "The opt-in" without a name means this one throughout this capability.

#### Scenario: Opt-in off issues no application query

- **WHEN** a request leaves the Application opt-in and the pressure opt-in off
- **THEN** it issues exactly the discovery query and the eight usage queries
- **AND** every pod's Application is empty and the result is not marked degraded
