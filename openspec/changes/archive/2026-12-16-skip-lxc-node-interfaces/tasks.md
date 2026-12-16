# Tasks

## 1. Node network leaves out `lxc*`

- [x] 1.1 In `pkg/promql/nodeusage.go` add the root-cgroup interface selector `id="/",interface!~"lxc.*"` and use it for `QNodeRootNetworkReceive` / `QNodeRootNetworkTransmit` only; verify `nodeusage_test.go` pins both rendered strings with the matcher and asserts the other six usage renders carry no `interface` matcher
- [x] 1.2 In `pkg/build/nodepodusage_assemble.go` make `seriesByInterface` skip names with the `lxc` prefix before keying, and update the `lxc*` wording in the `NodePodUsageRequest.MaxSeries`, `NodeUsage.Interfaces` and `readNodeUsage` doc comments; verify a unit test feeding `eth0`, `cilium_host`, `lxc_health` and `lxc<hash>` streams through the mock (past the matcher) lists only `cilium_host` and `eth0`, and fails when the discard is removed
- [x] 1.3 Add an integration case to `internal/integration/node_pod_usage_test.go`: a dedicated node with one pod and root network on `eth0`, `cilium_host`, `lxc_health` and four `lxc<hash>` interfaces, requested with `MaxSeries` 3; verify `go test ./internal/integration/ -run NodePodUsage` passes with Docker, lists `cilium_host` and `eth0`, and fails with the series-bound error when the matcher alone is removed

## 2. Docs

- [x] 2.1 Document the `lxc*` rule in `docs/upstream-metrics.md` (the node network query rows and the per-interface bullet), add the node network matcher to the fixed-selector paragraph of `.claude/rules/upstream-queries.md`, and add a `docs/BREAKING.md` entry (what changed, who is affected, that pod traffic stays in each pod's own series); verify `make check-docs` passes and `grep -rn 'lxc' docs README.md README.zh-tw.md` shows no statement that `lxc*` interfaces are reported

## 3. Verification

- [x] 3.1 Run `make ci` (lint, vuln, tests with Docker, docs drift, mocks drift, route and parser containment); verify every target passes
- [x] 3.2 Run `openspec validate skip-lxc-node-interfaces --strict`; verify it reports the change valid

## Workflow follow-up

- Run `/opsx:verify skip-lxc-node-interfaces` before archiving.
- Archive the change in its own `docs: sync specs and archive` PR after the implementation merges, then tag the next minor version.
