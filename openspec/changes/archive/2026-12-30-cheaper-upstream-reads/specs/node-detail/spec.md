## ADDED Requirements

### Requirement: The steps to leave out are read once

One node detail SHALL read which steps to leave out in one query, and every figure read from cAdvisor SHALL leave out the steps it names. A store MAY evaluate that query at an earlier instant than the window's end. The steps SHALL then be read against the window that ends at that instant, and a later step SHALL be left out of every figure.

#### Scenario: Window with a scrape gap

- **WHEN** a node's cAdvisor series have no sample for 20 minutes of a 24-hour window
- **THEN** the body is the one obtained when each figure query determines the steps itself

#### Scenario: Store evaluates a recent window earlier

- **WHEN** a window of 12 steps ends now, the store evaluates it 30 seconds earlier, and the node's first sample is newer than the first step of that earlier window
- **THEN** that step is left out and no divisor counts it

### Requirement: Figures do not depend on the query for the steps

When the stores' answers do not settle every step, including when the query fails or takes more than a third of the time the request has left, each figure query SHALL determine the steps from the series of the store it reads, with the same rule. That failure SHALL NOT fail the request, omit a figure, or appear in `failed_inputs`. A request whose own deadline passed or whose client left meanwhile SHALL fail as such.

#### Scenario: Query for the steps fails

- **WHEN** only the query for the steps to leave out fails upstream
- **THEN** the server returns 200 with every figure, and `failed_inputs` is absent

#### Scenario: Query for the steps never answers

- **WHEN** a request has 15 seconds and the store does not answer the query for the steps
- **THEN** the figure queries start after 5 seconds and the body holds every figure

#### Scenario: Client leaves while the steps are read

- **WHEN** the client disconnects before the steps to leave out are known
- **THEN** no figure query is started

### Requirement: Figures without a sample in the window are unknown

A step near the window's start can count on samples from before the window. When the store that answers holds no sample inside the window of any series summed for pod usage, pod pressure or container pressure, those figures SHALL be omitted.

#### Scenario: Window begins as scraping stops

- **WHEN** a 2-minute window begins at the last cAdvisor sample before a gap that outlasts the window
- **THEN** no pod carries a CPU `usage`

## MODIFIED Requirements

### Requirement: Node detail load is bounded and shared

One node detail SHALL issue at most 13 logical upstream queries for its figures and pod list, one of which reads the steps to leave out, whatever the number of pods or containers or the window length. For Applications it SHALL add at most two rounds of controller reads by name, at most 100 names per query, and none when kube-state-metrics places more than 1000 pods on the node. Every query SHALL be eligible for the query-result cache and for coalescing.

#### Scenario: Many viewers of one node

- **WHEN** 20 clients ask for the same node and equal windows within one end-alignment step and one cache lifetime
- **THEN** each query reaches a store once

#### Scenario: Large node

- **WHEN** the node ran 300 pods owned by 300 ReplicaSets
- **THEN** the figures and the pod list take no more queries than for a node with one pod, and the controller reads stay within two rounds, no query naming more than 100 controllers

### Requirement: Node detail series bound

A node detail SHALL list at most 1000 pods and 5000 containers. When the pod list or any one signal of a read is longer than the bound for its kind, the CFS periods of containers with a CPU limit excepted, or the pod list exceeds the label query's own limit, the server SHALL return 400 with `reason: "too_many_series"` and a message naming the bound and advising a shorter window. It SHALL NOT return a truncated list.

#### Scenario: Pod churn over a long window

- **WHEN** 1200 short-lived pods with CPU usage ran on the node during the window
- **THEN** the server returns 400 with `reason: "too_many_series"`

#### Scenario: More containers than pods

- **WHEN** 600 pods with three containers each ran on the node during the window
- **THEN** the server returns 200 and lists 1800 containers

#### Scenario: Pods only kube-state-metrics saw

- **WHEN** kube-state-metrics lists 10001 pods on the node over a week-long window and few of them have usage series
- **THEN** the server returns 400 with `reason: "too_many_series"`, not 502

#### Scenario: Many containers with a CPU limit

- **WHEN** no container pressure is available and the node ran 900 pods with 5400 containers that have a CPU limit during the window
- **THEN** the server returns 200, because the summary lists no container
