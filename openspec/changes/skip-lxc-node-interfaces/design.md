# Design

## Context

The two node network queries share the root-cgroup selector `id="/"` with the node CPU and memory queries. Both aggregate with `sum by (node,interface)`, so the `interface` label reaches the Go reader, `seriesByInterface`. After every leg returns, the series bound counts the streams of each merged matrix, before any reader runs.

The repository rule for fixed selectors applies: a fixed matcher must mirror a discard its Go reader already performs, and must never be stricter. The one exception is the node usage aggregation-population matchers (`container`, `id`), which this change does not extend.

See `proposal.md` for the motivation.

## Goals / Non-Goals

**Goals:**
- `lxc*` streams never leave the store, so they neither reach the wire nor count toward the series bound.
- The reader mirrors the matcher, so the reported interface list does not depend on the matcher alone.
- No new knob, query constant or family.

**Non-Goals:**
- Excluding any other CNI's per-pod interfaces (`cali*`, `eni*`, `gke*`, and so on).
- Node capacity, which is deferred to a separate change.

## Decisions

### D1. A fixed matcher on the two node network queries, mirrored by the reader

`nodeusage.go` gets a second root-cgroup selector, `id="/",interface!~"lxc.*"`, used only by `QNodeRootNetworkReceive` and `QNodeRootNetworkTransmit`. The node CPU and memory queries keep `id="/"`. `seriesByInterface` skips any name with the `lxc` prefix before keying.

- **The matcher and the reader drop the same names.** PromQL regex matchers are fully anchored and case-sensitive, so `!~"lxc.*"` drops exactly the names for which `strings.HasPrefix(name, "lxc")` is true.
- **It is an ordinary pushdown.** `sum by (node,interface)` keeps `interface`, so the reader can mirror the matcher. This is a pushdown of a reader discard under the existing rule, not a new exception.
- **The matcher still matters.** The reported interfaces would be the same without it, but the series bound would not: the bound counts the merged matrix before the reader runs, so the matcher is what keeps `lxc*` streams out of that count. A test of the reader alone cannot show this, which is why the integration suite carries the bound case (D2).
- **No interface matcher on the pod network queries.** A pod sandbox names the interfaces inside the pod's own namespace (`eth0`), never a host-side `lxc*`. A host-network pod's sandbox does read the host interfaces, but its network series are already withheld, and `sum by (namespace,pod)` gives it one stream whatever the interface count.

Alternatives considered:
- **A request field listing prefixes to exclude.** The user chose a fixed rule, and it would be the first caller-supplied matcher fragment on this path.
- **Filtering in Go only.** The upstream would still return one stream per pod endpoint, and those streams count toward `MaxSeries`, which is the failure this change removes.
- **Also excluding `cali*`.** Out of scope by the user's decision. The spec says no other name is excluded, so this stays a deliberate, testable boundary.

### D2. Testing

- **`pkg/promql`:** the two node network renders carry `interface!~"lxc.*"`, and the other six usage renders carry no `interface` matcher.
- **`pkg/build` (unit):** the mock returns `eth0`, `cilium_host`, `lxc_health` and an `lxc<hash>` stream, which bypasses the matcher, and only `cilium_host` and `eth0` are listed.
- **`internal/integration` (real router, VictoriaMetrics):**
  - A dedicated node with one pod and root network on `eth0`, `cilium_host`, `lxc_health` and four `lxc<hash>` interfaces, requested with `MaxSeries` 3. The request succeeds and lists `cilium_host` and `eth0`.
  - Without the matcher, the node receive query would return 7 streams and fail the bound.
- **Mutation checks:**
  - Removing the reader discard alone fails the unit test.
  - Removing the matcher alone fails both the render test and the integration case.

## Risks / Trade-offs

- **[A non-Cilium interface named `lxc*` is hidden]** For example, the LXC bridge `lxcbr0` on a node that also runs LXC containers. → This is rare on Kubernetes nodes. The spec and `docs/upstream-metrics.md` state the rule as a name prefix, so the effect is predictable.
- **[Interfaces disappear from the output on Cilium nodes]** → Recorded in `docs/BREAKING.md`. Pod traffic is still in each pod's own network series.

## Migration Plan

1. Merge with the `docs/BREAKING.md` entry, then tag the next minor version.
2. Embedders need no code change. A consumer that read `lxc*` entries from `NodeUsage.Interfaces` uses the pods' network series instead.
3. Rollback: pin v0.6.0. Nothing is persisted, and no HTTP surface or server configuration changes.
