# Spec Delta

## ADDED Requirements

### Requirement: Cilium pod endpoint interfaces are not reported

A node network interface whose name starts with `lxc` SHALL NOT be reported, and the node receive and transmit queries SHALL NOT return it from the upstream store, so it never counts toward the series bound. These are Cilium's host-side pod endpoints and its `lxc_health` endpoint, whose traffic each pod's own network series already carry. No other interface SHALL be left out on account of its name.

#### Scenario: Cilium pod endpoints left out

- **WHEN** the root cgroup reports `eth0`, `cilium_host`, `cilium_net`, `cilium_vxlan`, `lxc_health`, `lxc1a2b3c4d5e6f` and `lxc0f1e2d3c4b5a`
- **THEN** the node's network lists `cilium_host`, `cilium_net`, `cilium_vxlan` and `eth0`, and no interface whose name starts with `lxc`

#### Scenario: Filtered at the source

- **WHEN** a request is issued
- **THEN** the node receive and node transmit queries each carry a matcher excluding interfaces whose name starts with `lxc`
- **AND** no other usage query carries an interface matcher

#### Scenario: Other CNIs unchanged

- **WHEN** the root cgroup reports `eth0`, `tunl0` and `cali1234`
- **THEN** the node's network lists all three

## MODIFIED Requirements

### Requirement: Node network is reported per interface

The result SHALL carry, for each host network interface the root-cgroup series names, except `lxc*`, that interface's receive and transmit bytes-per-second series. The result SHALL NOT carry a sum over interfaces: CNI virtual interfaces in the host namespace carry the same pod traffic a physical interface does, so any sum would double count. Interfaces SHALL be ordered by name, and an interface that appears in only one direction SHALL carry an empty series for the other.

#### Scenario: Two interfaces reported separately

- **WHEN** the root cgroup reports 1000 B/s received on `eth0` and 400 B/s on `cali1234`
- **THEN** the node's network lists `cali1234` and then `eth0`, with receive points 400 and 1000 respectively
- **AND** no field reads 1400

#### Scenario: Interface seen in one direction only

- **WHEN** the root cgroup reports a receive series for `tunl0` and no transmit series for it
- **THEN** the node's network lists `tunl0` with its receive points and an empty transmit series

### Requirement: The series bound is checked in a fixed order

The bound SHALL be checked after every query returned, in the order pod CPU, pod memory, pod receive, pod transmit, node CPU, node memory, node receive, node transmit, and the error SHALL name the first query over it, whichever query returned first. The node network queries count one stream per interface, and a CNI that gives each pod its own host-side interface (Calico `cali*`) adds one per pod name.

#### Scenario: Two queries over the bound

- **WHEN** the pod CPU query returns 1001 series and the node receive query returns 1002
- **THEN** the request fails naming the pod CPU query and the count 1001, on every run

#### Scenario: Per-pod CNI interfaces count toward the bound

- **WHEN** a Calico node ran 999 pod names over the range and the node receive query returns their 999 `cali*` interfaces plus `eth0`, `tunl0` and `vxlan.calico`
- **THEN** the request fails naming the node receive query, the 1000 bound and the count 1002

#### Scenario: Cilium pod endpoints do not count toward the bound

- **WHEN** a request sets a series bound of 3, the node ran one pod, and its root cgroup reports `eth0`, `cilium_host`, `lxc_health` and four `lxc<hash>` interfaces
- **THEN** the node receive and node transmit queries each return 2 streams and the request succeeds
