# Spec Delta

## REMOVED Requirements

### Requirement: The application-metadata metric is never read

**Reason**: The metric and the `appmeta` family no longer exist, so there is nothing to exclude.

**Migration**: None. The batch lookup issues the same queries and returns the same Applications.
