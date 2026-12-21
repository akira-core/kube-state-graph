# Spec Delta

## ADDED Requirements

### Requirement: Pod Applications are opt-in

A request SHALL be able to ask for each pod's ArgoCD Application. With the opt-in off, the request SHALL issue no query beyond discovery and the eight usage queries. Every pod's Application SHALL then be empty and the result SHALL NOT be marked degraded; every other field is unchanged.

#### Scenario: Opt-in off issues no application query

- **WHEN** a request leaves the Application opt-in off
- **THEN** it issues exactly the discovery query and the eight usage queries
- **AND** every pod's Application is empty and the result is not marked degraded

### Requirement: Pod Applications resolve through the batch lookup

With the opt-in on, each pod listed by discovery SHALL carry the Application the batch pod Application lookup's resolution rules give for it, without that lookup's request-size bounds. The rules are evaluated for the request's cluster, `az`, `env` and label keys, at the range's end, over the window `(end - start) + lookback`. A pod that resolves no Application SHALL carry an empty one.

#### Scenario: Deployment-managed pod on the node

- **WHEN** the opt-in is on and discovered pod `shop/web-abc` is owned through ReplicaSet `web-7d9` by Deployment `web` carrying tracking-id `shop-app:apps/Deployment:shop/web`
- **THEN** the result's `shop/web-abc` carries Application `shop-app`

#### Scenario: Pod that left before the end

- **WHEN** the opt-in is on and Job pod `shop/job-1` ran on the node only in the first half of the range, with its owner and Job tracking-id series ending there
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

#### Scenario: Job annotation read fails

- **WHEN** the opt-in is on, the `kube_job_annotations` read fails, and every other query succeeds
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

- **WHEN** the same owner and annotation rows are returned in a different order
- **THEN** every pod carries the same Application

## MODIFIED Requirements

### Requirement: Self-metric cardinality stays bounded

Upstream observations for this query SHALL be recorded under fixed query names: one per pod or node usage query, and the label query's fixed name for discovery. With the Application opt-in on, they SHALL also be recorded under the fixed names of the nine controller-chain queries the batch pod Application lookup issues. No existing self-metric SHALL gain a label.

#### Scenario: Fixed names on the duration metric

- **WHEN** a node pod usage request completes
- **THEN** `kube_state_graph_upstream_query_duration_seconds` gains observations only under fixed query names
- **AND** none of them carries the node or cluster name

#### Scenario: Fixed names with the Application opt-in

- **WHEN** a node pod usage request with the Application opt-in on completes
- **THEN** the added observations are recorded only under `kube_pod_owner`, `kube_replicaset_owner`, `kube_job_owner` and the six controller-annotation query names

### Requirement: Any query failure fails the request

The request SHALL fail if any of its upstream queries fails, including a backend error during fan-out, and SHALL NOT return a partial result. A failed Application query is the one exception: it degrades the Application wave, as its own requirement states. The caller's context SHALL bound the whole request: its cancellation SHALL end the request's wait on every query, return the context's error and cancel every range query. A discovery query coalesced with another caller's identical query SHALL keep running for that caller.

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

### Requirement: Outcomes are checked in a fixed order

A request SHALL report the first applicable outcome in this order: a validation failure, before any query; a query failure or an exceeded series bound; the unobserved-node error; the missing-usage error; an Application wave failure that does not degrade, either the context's error or a failure that is not an upstream query error; a degraded success; success.

#### Scenario: Query failure wins over an empty result

- **WHEN** the pod CPU query fails and every other query matched nothing
- **THEN** the request fails with the CPU query's error, not the unobserved-node error

#### Scenario: Series bound wins over a degraded wave

- **WHEN** the opt-in is on, the pod CPU query returns more series than the bound, and the pod-owner read fails
- **THEN** the request fails naming the pod CPU query and the bound, not as a degraded success
