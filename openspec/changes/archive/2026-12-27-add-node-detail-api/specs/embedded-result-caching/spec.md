# Spec Delta

## MODIFIED Requirements

### Requirement: Degradation stays out of the response body

The degraded inputs of a graph build SHALL be available to in-process callers only. No graph response body, response header or element attribute SHALL carry them, and a graph body SHALL be byte-identical to the one produced before they were reported. A node detail is not a graph build and names its failed inputs in its own body (the `node-detail` capability).

#### Scenario: Body of a degraded build

- **WHEN** a `/v1/graph` request is served while an optional query fails
- **THEN** the response has exactly the fields `apiVersion`, `clusters` and `elements`, and no header names the failed query

### Requirement: Body version

The engine SHALL publish a version number for its graph bodies, and every key SHALL include it. The version SHALL be raised in each change that can alter a graph body for the same request and the same upstream data. The node detail body has no key and SHALL NOT be covered by this version.

#### Scenario: Version separates keys

- **WHEN** the body version is raised
- **THEN** no key derived after the change equals a key derived before it

#### Scenario: Changed golden body without a new version

- **WHEN** a change alters a golden graph body and leaves the version as it was
- **THEN** the test suite fails and names the version to raise, also when the same change adds other golden bodies

#### Scenario: Changed node detail body

- **WHEN** a change alters only a golden node detail body
- **THEN** the version stays as it was and stored graph bodies stay valid
