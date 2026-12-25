# Spec Delta

## REMOVED Requirements

### Requirement: The metric is opt-in by name

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: Drop `--app-metadata-metric` / `KSG_APP_METADATA_METRIC` before upgrading. The flag fails startup as an unknown flag; the variable is not read.

### Requirement: Logical fields map to configurable label names

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: Drop `--app-metadata-labels` / `KSG_APP_METADATA_LABELS` before upgrading. The flag fails startup as an unknown flag; the variable is not read.

### Requirement: Cluster and zone labels are not configurable

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: None. The behaviour applied only while the metric was configured.

### Requirement: Configuration is validated at startup

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: None. The behaviour applied only while the metric was configured.

### Requirement: Namespace owner from the metric

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: Join namespace ownership in the consumer, from the store that holds the metric. No response field replaces `data.namespace_owner`.

### Requirement: Application deployer from the metric

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: Join the deployer in the consumer, keyed on the `application` group's name. No response field replaces `data.deployed_by`.

### Requirement: Namespace group and group owner from the metric

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: Join the group and its owner in the consumer. No response field replaces `data.namespace_group` or `data.namespace_group_owner`.

### Requirement: Namespace alias from the metric

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: Join the alias in the consumer. No response field replaces `data.namespace_alias`.

### Requirement: Application deploy time from the metric

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: Join the deploy time in the consumer. No response field replaces `data.deployed_at`.

### Requirement: Deploy time format

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: None. The behaviour applied only while the metric was configured.

### Requirement: The metric belongs to the optional `appmeta` family

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: Remove `appmeta` from every `families` list in the routing table, and any backend that served only it, before upgrading. A table naming it is rejected as an unknown family.

### Requirement: Self-metrics name the query logically

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: None. The behaviour applied only while the metric was configured.

### Requirement: Graph-build degrade on the metric

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: None. The behaviour applied only while the metric was configured.

### Requirement: A `pod` binding is rejected as a removed field

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: None. The behaviour applied only while the metric was configured.

### Requirement: The metric carries no per-pod join

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: None. The behaviour applied only while the metric was configured.

### Requirement: A configured label missing from every row is warned once per process

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: None. The behaviour applied only while the metric was configured.

### Requirement: Rows skipped for a missing join key are tallied at Debug

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: None. The behaviour applied only while the metric was configured.

### Requirement: Cancellation and deadline on the metric are not degraded

**Reason**: The application-metadata metric is removed, so nothing it configures, reads, resolves or logs remains.

**Migration**: None. The behaviour applied only while the metric was configured.
