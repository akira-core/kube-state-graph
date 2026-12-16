# Proposal

## Why

On a Cilium node, `build.ResolveNodePodUsage` (v0.6.0) lists one `lxc*` interface per pod endpoint in the node's per-interface network. Those interfaces carry traffic that each pod's own network series already report. The list also grows with pod churn, and every entry counts toward the series bound, so a busy Cilium node can fail the whole request on its node network query alone.

## What Changes

- **BREAKING: Cilium `lxc*` interfaces are no longer reported.**
  - The node receive and transmit queries carry a fixed `interface!~"lxc.*"` matcher.
  - The reader drops any `lxc*` interface as well.
  - Covered: the host ends of pod endpoints, plus `lxc_health`.
  - Still reported: physical interfaces, and `cilium_host`, `cilium_net`, `cilium_vxlan`.
  - Unchanged: other CNIs' per-pod interfaces, such as Calico `cali*`.
- v0.6.0 left every exclusion to the caller, because the right set depends on the CNI. This change makes one exception, for `lxc*`, a prefix that no physical or shared interface uses.
- The pod-level network queries, the node CPU and memory queries, the request type and the result type are unchanged.
- No change to any HTTP route, response body or graph build.
- Node CPU and memory capacity was considered with this change and deferred to a later one.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `node-pod-usage`:
  - A new requirement leaves out `lxc*` interfaces, at the source and in the result.
  - The per-interface network requirement and the series-bound requirement are updated to match.

## Impact

- **Code:**
  - `pkg/promql/nodeusage.go`: a separate fixed selector for the two node network queries.
  - `pkg/build/nodepodusage_assemble.go`: the `lxc*` discard in the interface reader.
  - `pkg/build/nodepodusage.go`: the doc comments that name `lxc*`.
- **Tests:**
  - render strings in `pkg/promql`;
  - a reader unit test in `pkg/build`;
  - an integration case in which the matcher is what keeps the request under its series bound.
- **Docs:** `docs/upstream-metrics.md`, `docs/BREAKING.md`, `.claude/rules/upstream-queries.md`.
- **Release:** a behaviour change for Cilium consumers, so the next tag is a minor bump.
- **Dependencies:** none added.
