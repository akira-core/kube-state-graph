# Spec Delta

## MODIFIED Requirements

### Requirement: The key does not identify the engine

The key SHALL describe the request only, and the documentation SHALL state that callers sharing a store between engines have to add their own namespace. Upstream addresses, credentials, the routing table, the route store, the configured label names, the Application source and any tenant SHALL NOT be part of the key.

#### Scenario: Two engines, one request

- **WHEN** two engines with the same alignment and different upstreams derive the key of one request
- **THEN** the keys are equal

#### Scenario: The Application source changes

- **WHEN** an embedder restarts its engine with the other Application source and the same store
- **THEN** the keys are unchanged, so the documentation tells it to change its namespace
