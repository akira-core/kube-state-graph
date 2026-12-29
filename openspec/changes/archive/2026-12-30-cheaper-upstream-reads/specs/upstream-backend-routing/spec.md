## ADDED Requirements

### Requirement: Instant answers are decoded in one pass

The query layer SHALL decode the rows of a successful instant vector answer in one pass over the response body, storing each distinct label name and label value of that answer once. The outcome of the query — samples and their order, label sets, timestamps, values, warnings and error — SHALL equal the one the Prometheus client library produces for the same answer.

#### Scenario: Large vector answer

- **WHEN** a store answers an instant query with 50000 rows
- **THEN** the query returns the same samples, in the same order, as the client library decodes from that body
- **AND** a label value carried by many rows is stored once

#### Scenario: Warnings beside the rows

- **WHEN** a store answers with rows and a `warnings` list
- **THEN** the rows are returned and the warnings are logged

#### Scenario: Label strings do not keep the body alive

- **WHEN** a decoded result stays in the query-result cache
- **THEN** it holds copies of its label strings and no reference to the response body

### Requirement: Decoding does not change the request

The upstream request, its GET fallback, its credentials, its trace span, its evaluation timeout and its response size bound SHALL NOT depend on how the answer is decoded.

#### Scenario: Oversized answer keeps its error

- **WHEN** a body grows past the response size bound
- **THEN** the query fails with the size bound's own error

#### Scenario: GET fallback

- **WHEN** a store answers the POST request with `405` and the GET request with rows
- **THEN** the rows are returned and exactly those two requests were sent

### Requirement: Other answers are read by the client library from the same body

An answer that the one-pass decoder does not recognise completely SHALL be handed to the Prometheus client library with the body already received, and SHALL NOT cause a second upstream request. An answer too short to gain from the one-pass decoder MAY be read by the library as well.

#### Scenario: Rejected query keeps its error type

- **WHEN** a store answers `400` with `errorType` `bad_data`
- **THEN** the query fails with the client library's error of that type and one request was sent

#### Scenario: Truncated body fails

- **WHEN** a `200` answer ends in the middle of a row
- **THEN** the query fails with the client library's decoding error, no partial result is returned, and one request was sent

#### Scenario: Rows the decoder does not recognise

- **WHEN** a `200` answer is not a vector, or a row holds a histogram, a null, a repeated or unknown member, invalid UTF-8, or a timestamp or value the library rejects
- **THEN** the query's outcome is the client library's for that body and one request was sent

### Requirement: Duplicate last-seen rows keep the latest

For `ALERTS` and `kube_pod_container_info`, whose sample value is a last-sample timestamp, the copy of a duplicate series with the greatest value SHALL survive the merge, whichever backend returned it. The merge SHALL NOT modify a returned sample, because cached results are shared.

#### Scenario: Container image last seen by another backend

- **WHEN** backend `zone-a` last saw image `app:1` of a container at time 100 and `app:2` at time 90, and backend `zone-b` last saw `app:2` at time 200
- **THEN** the container's image is `app:2`

#### Scenario: Alert last seen by another backend

- **WHEN** two backends return one `ALERTS` series, `zone-a` with an earlier last-sample timestamp than `zone-b`
- **THEN** the merged result carries it once, with `zone-b`'s value

### Requirement: Stores agree on the steps to leave out

The query for the steps a node detail leaves out SHALL give an answer only when every selected backend names the same steps. It SHALL fail when any selected backend fails.

#### Scenario: Stores cover different steps

- **WHEN** stores `a` and `b` both serve the node's zone and only store `a` has a gap in the node's cAdvisor series
- **THEN** the query for the steps to leave out gives no answer
- **AND** every figure leaves out the steps missing in the store it is read from

## MODIFIED Requirements

### Requirement: Fan-out merge de-duplicates identical series

A series whose label set is byte-identical to one already contributed by an earlier backend in merge order SHALL be **dropped**, so a series present in two backends contributes exactly once and the surviving copy is the one from the lexically-smallest backend name. "Duplicate last-seen rows keep the latest" states the one exception. A dropped copy carrying a different sample value SHALL be logged at Debug and counted, and SHALL NOT fail the build.

#### Scenario: Duplicate series contributes once

- **WHEN** backends `zone-a` and `zone-b` both return a series with an identical label set
- **THEN** the merged result carries exactly one copy of it, the one returned by `zone-a`

#### Scenario: Duplicate service-graph series does not double a rate

- **WHEN** the same `traces_service_graph_request_total` series is returned by two backends serving the `servicegraph` family
- **THEN** the resulting edge's `data.metrics.rate` is the single-backend value, not twice it
- **AND** de-duplication is required for correctness, since values summed across contributing series — notably service-graph request rates and error numerators — would otherwise be multiplied by the number of backends holding the series

#### Scenario: Colliding sample values

- **WHEN** the dropped copy of a duplicate series carries a different sample value from the kept one
- **THEN** the collision is logged at Debug and counted, and the build does not fail

### Requirement: One store answers a node detail query whole

As an exception to the fan-out merge, a `kubelet` query of the `node-detail` capability SHALL take the whole answer of the first selected backend by name that counted a step, or for the node's own pressure returned a row. It SHALL NOT merge rows, because a sum is only meaningful beside the divisor of the same store. A raw counter alone is not an answer. The node-capacity query SHALL merge as any instant query does.

#### Scenario: Two stores with unequal history

- **WHEN** store `a` holds the last 6 hours and store `b` all 24 hours of a node's series, and the window is 24 hours
- **THEN** every figure of the summary is the one store `a` alone gives

#### Scenario: First store lacks pod pressure

- **WHEN** store `a` holds a node's usage and node pressure for 6 hours but no pod pressure, and store `b` holds everything for 24 hours
- **THEN** each pod's `waiting` is the one store `b` alone gives
- **AND** no pod carries `waiting_under_pressure` or `other_waiting_pods`

#### Scenario: First store was just added

- **WHEN** store `a` holds less than one lookback of the node's series and store `b` the whole window
- **THEN** every usage figure, every pod and container pressure figure and every under-pressure figure is the one store `b` alone gives
- **AND** the node's own `waiting`, `waiting_peak` and `stalled` may be those of store `a`

### Requirement: Stores that do not answer a node detail query

A store that observed no step SHALL NOT answer, except for the node's own pressure, which any store holding the node's pressure series answers. A store that holds none of the series a query sums SHALL NOT answer for pod usage and for pod or container pressure. For node usage and for figures under pressure it MAY still answer, and the figures it lacks are then unknown.

#### Scenario: Store without pod usage

- **WHEN** store `a` holds only the node's root-cgroup series and store `b` holds the node's and its pods' series
- **THEN** every pod's `usage` is the one store `b` gives
