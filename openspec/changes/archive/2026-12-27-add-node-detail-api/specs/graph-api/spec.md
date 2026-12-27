# Spec Delta

## MODIFIED Requirements

### Requirement: Per-build timeout (graph endpoints)

For `GET /v1/graph` and `GET /v1/node-detail`, the server SHALL apply a configurable per-build `context.WithTimeout` derived from `--build-timeout` (default 15 seconds), and on `context.DeadlineExceeded` SHALL abort the build or node detail and respond `504 Gateway Timeout` with `reason: "timeout"`.

#### Scenario: Timeout is counted

- **WHEN** a build hits `context.DeadlineExceeded`
- **THEN** the `kube_state_graph_build_rejected_total{reason="timeout"}` counter is incremented
- **AND** the status follows RFC 9110 §15.6.5: the gateway did not receive a timely response from an upstream server it needed to access in order to complete the request

#### Scenario: Upstream stalls beyond build timeout

- **WHEN** centralised VictoriaMetrics fails to respond to a `/v1/graph` build within `--build-timeout`
- **THEN** the request returns 504 with `reason: "timeout"`

#### Scenario: Node detail uses the same budget

- **WHEN** a `/v1/node-detail` request is still reading upstream when `--build-timeout` passes, with `--api-timeout` set lower
- **THEN** the request returns 504 with `reason: "timeout"` at `--build-timeout`, not at `--api-timeout`
- **AND** `kube_state_graph_build_rejected_total{reason="timeout"}` is incremented once

### Requirement: Per-request timeout (non-graph endpoints)

For non-graph endpoints other than `GET /v1/node-detail` that perform upstream calls (`GET /readyz` `up{}` probe), the server SHALL apply a `context.WithTimeout` derived from `--api-timeout` (default 5 seconds) to the upstream call, and on `context.DeadlineExceeded` SHALL respond `503 Service Unavailable` with `reason: "upstream_unreachable"`, as for any failed readiness probe.

#### Scenario: Same timeout bounds the retention probe

- **WHEN** a build issues its `up{}` retention probe
- **THEN** the probe is bounded by the same `--api-timeout`

#### Scenario: Endpoints without upstream calls are not subject to it

- **WHEN** a client sends `GET /livez`, `GET /metrics`, `GET /openapi.*`, or `GET /docs*`
- **THEN** the request is not subject to this timeout, because those endpoints do not perform upstream calls

#### Scenario: Readiness probe stalls beyond api timeout

- **WHEN** centralised VictoriaMetrics fails to respond to the `/readyz` `up{}` probe within `--api-timeout`
- **THEN** the request returns 503 with `reason: "upstream_unreachable"`

#### Scenario: Cluster discovery stalls beyond api timeout

- **WHEN** a client sends `GET /v1/clusters` while centralised VictoriaMetrics is unresponsive
- **THEN** the request returns 404 Not Found immediately — the endpoint is removed, no upstream call is made, and the api timeout does not apply

#### Scenario: Edge-type catalogue request while upstream is unresponsive

- **WHEN** a client sends `GET /v1/edge-types` while centralised VictoriaMetrics is unresponsive
- **THEN** the request returns 404 Not Found immediately with the standard error body — the endpoint is removed, no upstream call is made, and the api timeout does not apply

### Requirement: Optional window cap

The server SHALL accept `--max-window` / `KSG_MAX_WINDOW` (a duration, default `0` = no cap; a negative value is a startup error). When it is non-zero, a request to `/v1/graph`, `/v1/storage-graph`, `/v1/k8s-graph` or `/v1/node-detail` whose caller-supplied `end - start` exceeds it SHALL be rejected `400 Bad Request` with `reason: "invalid_range"`, after every other parameter check and before any upstream query. A window equal to the cap SHALL be accepted.

#### Scenario: A window past the cap

- **WHEN** the server runs with `--max-window=24h` and a client sends `/v1/graph` with a 25-hour window
- **THEN** the server returns 400 with `reason: "invalid_range"` and issues no upstream query

#### Scenario: Every graph endpoint applies it

- **WHEN** the same over-cap window is sent to `/v1/storage-graph`, `/v1/k8s-graph` or `/v1/node-detail` with an otherwise valid request
- **THEN** each returns 400 with `reason: "invalid_range"`

#### Scenario: Other parameter errors win

- **WHEN** an over-cap window is sent to `/v1/storage-graph` with no root
- **THEN** the server returns 400 with `reason: "missing_root"`

#### Scenario: The cap reads the caller's window

- **WHEN** a window equal to the cap is sent
- **THEN** it is accepted, and end alignment, which preserves the window length, cannot push it over the cap
