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
- **THEN** the added observations are recorded only under `kube_pod_owner`, `kube_replicaset_owner`, `kube_job_owner`, the three controller-label and the six controller-annotation query names

#### Scenario: Fixed names with the pressure opt-in

- **WHEN** a node pod usage request with the pressure opt-in on completes
- **THEN** the added observations are recorded only under the four pressure query names, and none carries the node, cluster or a pod name
