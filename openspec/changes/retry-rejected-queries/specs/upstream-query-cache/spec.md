## ADDED Requirements

### Requirement: Coalesced callers share retries

Callers that waited on one shared upstream query and are to send it again after its rejection SHALL do so as one shared query. Each caller SHALL decide on its own deadline whether it waits for the retry, whatever the deadlines of the others.

#### Scenario: One retry for eight callers

- **WHEN** eight callers wait on one shared query and the store answers it with `429` once, then succeeds
- **THEN** two upstream requests are sent in total and all eight callers receive the result

#### Scenario: Callers with different deadlines

- **WHEN** two callers wait on one shared query, the store rejects it after 10 seconds, and one caller has 5 seconds left and the other 50
- **THEN** the first receives the rejection at once
- **AND** the second receives the result of the retry

#### Scenario: Joining the retry of an optional read

- **WHEN** a caller joins a shared query that another caller sent again under the shorter time its optional reads have
- **THEN** the time the store is given follows from the first caller's own deadline, not from that shorter time

#### Scenario: Rejection is not cached

- **WHEN** a store rejects a query on every attempt and the same query is issued again
- **THEN** the second query is sent upstream
