# Spec Delta

## MODIFIED Requirements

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

### Requirement: Application results stay deterministic

Pods' Applications SHALL be a pure function of the upstream data and the request, unaffected by backend or row order.

#### Scenario: Shuffled owner rows

- **WHEN** the same owner rows and the same rows of the selected source are returned in a different order
- **THEN** every pod carries the same Application
