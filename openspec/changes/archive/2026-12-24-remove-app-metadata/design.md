# Design

## Context

See `proposal.md` for the motivation and `specs/` for the requirements. Four facts about the current code shape this design:

- **The unset path already exists and is tested.** A nil `build.Options.AppMetadata` adds no leg to `topologyLegs`, leaves the group maps nil and makes the serialiser omit the six fields. Removal keeps that path and deletes the other one, so every body with the metric unset must stay byte-identical, and most goldens must not move.
- **The feature enters at three read sites and leaves at one parse point.** `/v1/graph` reads it as the last first-wave leg (`fetchAppMetadata` in `topology_read.go`), `/v1/storage-graph` in `readScopedAppMetadata`, `/v1/k8s-graph` as one member of `k8sRead.fanOut`'s round. `parseTopology` is the only consumer of the vector, and `Builder.freeze` copies the two maps onto the graph.
- **Some exported symbols serve only this feature.** `promql.FamilyServer`, `Router.Serves` and `fanoutQuerier.Serves` were added for `appMetadataServed`. `refuseHarvest` wraps a second type (`harvestRefuserServer`) only to pass that upgrade through. `familyServed`, `Table.Unserved`, `Family.Optional` and the `render` / `budgetReserve` hooks of `scopedFamily` have other users.
- **Look-alikes that stay.** `resolvePodApplications`, the controller-annotation families, the `application=` root recovery and the pod Application lookups read the ArgoCD tracking-id annotation, not this metric.

## Goals / Non-Goals

**Goals:**

- The body of every build equals today's body of the same build with the metric unset.
- No exported or unexported symbol, test helper, log line or comment survives only to describe the removed feature.
- The module compiles and its unit tests pass after every task group.

**Non-Goals:**

- Replacing the six fields with another source.
- Changing ArgoCD Application resolution, compound groups, or how `ALERTS` degrades.
- Updating `kube-state-graph-demo`. It is a separate repository that pins this one by submodule.

## Decisions

### D1. Remove the response fields in v1

`CLAUDE.md` says schema changes that are not additive are v2, and this removes six response fields. It is taken in v1 because all six are `omitempty` and absent unless an operator opted in, so a client already has to handle their absence, and because the same call was made before for a withdrawn endpoint (`GET /v1/clusters`), withdrawn parameters and replaced node types, each recorded in `docs/BREAKING.md`.

*Alternatives:* keep the fields in the schema and never fill them, which leaves the OpenAPI document advertising fields no server can produce; or open `/v2`, which costs a second route set to drop six optional strings.

### D2. Removed settings get no tombstone

The flags are deleted, so Go's flag parser rejects them (`flag provided but not defined`). The variables are not read. This is what the repository did for `--netapp-volume-match-mode` / `KSG_NETAPP_VOLUME_MATCH_MODE`, and `internal/config` already has a test table for removed flags to extend.

The consequence is uneven: a deployment configured by flag stops at startup, while one configured only by variable starts and silently loses the fields. *Alternative:* fail startup, or warn, when either variable is set. Rejected because it would be the only removed variable treated that way and the check would itself need removing later. The `docs/BREAKING.md` entry says so in its first migration step.

### D3. `appmeta` becomes an unknown family, not an ignored one

`ParseFamily` stops knowing the name, so `backendsfile` rejects a table that uses it with the existing `backend %q: unknown family %q` error, at startup and on reload. *Alternative:* accept and ignore the name. Rejected because a backend declared only for `appmeta` would then have no family at all, and "an unknown name is never a silent no-op" is the documented rule of that boundary.

This gives a safe order for operators, because today's release accepts both halves separately: unset the two settings, remove `appmeta` from the table, then upgrade.

### D4. Delete `FamilyServer` with its only consumer

After removal nothing in production asks a querier which families it serves. Keeping the interface would leave an exported symbol that only its own tests call. `refuseHarvest` then returns a plain `harvestRefuser`. `Table.Unserved` and `Family.Optional` stay: the alerts Info log and `warnSelectorFamilyEmpty` use them.

*Alternative:* keep `Router.Serves` for embedders. Rejected: `Router.Table()` with `Table.Select` answers the same question, and this release breaks the Go API anyway.

### D5. Remove from the outside in

Each group leaves a module that compiles:

1. Settings and facade: nothing can construct a source any more, so the feature is unreachable from the server.
2. Wire: the serialiser stops reading the graph maps.
3. `pkg/build`: the three reads, the parse and `Options.AppMetadata`.
4. `pkg/graph`: the maps and their key and value types, now unreferenced.
5. `pkg/promql`: the source type, the query, the family, `FamilyServer`.

*Alternative:* start from `pkg/promql`. Rejected: every other package fails to compile until the last step.

### D6. The proof is what does not move

- Goldens: only `with-app-metadata-cytoscape.json` (deleted) and the two `k8s-graph-*-root` goldens (six fields fewer) may change. Any other golden that moves is a defect.
- `pkg/build/testdata/storage_fanout.golden` may lose its eight `app_metadata|` lines and nothing else. `TestBuildK8s_PlanIsOutputPreserving` and `TestBuildStorage_PlanIsOutputPreserving` must pass without edits.
- `pkg/promql/testdata/render-baseline.txt` may lose only the comment that names `app_metadata`.
- The fan-out counts become constants again: 37 queries, or 43 with a matched FlexVol. The "38 / 44" wording goes.

### D7. Spec deltas keep obsolete scenario headings until archive

`openspec validate` rejects a MODIFIED requirement that omits a scenario the main spec still has. Requirements that stay therefore keep their obsolete scenario headings here, with a body that is true after the removal, and `tasks.md` lists the headings to delete from the main specs after archive. The previous change to this capability worked the same way. *Alternative:* remove each requirement and add it back under a new name, which expresses the deletion but renames fourteen requirements, moves them to the end of their files and breaks references to them by name.

`app-metadata-source` loses every requirement, so `.openspec.yaml` sets `retire_capabilities: true` and archive deletes the spec file.

## Risks / Trade-offs

- [An operator sets only the environment variables] → the server starts and the fields disappear without a log line. Mitigation: `docs/BREAKING.md` leads with it (D2).
- [An operator upgrades before editing the routing table] → startup fails, or a reload is rejected and the old table stays live. The error names the backend and the family. Mitigation: the migration order in D3.
- [An embedder routes its own metric through `QueryLabels` with family `appmeta`] → it must declare another family that its table serves. No in-repository caller does this; embedders outside it are not visible to us.
- [Tests that covered shared behaviour through this feature are deleted with it] → `appscope_test.go`, `build_k8s_test.go`, `topology_order_test.go`, `podapplication_test.go` and `failclosed_test.go` borrow its helpers. They are edited, not deleted, and keep every assertion about the controller chain, ordering and failing closed.
- [`kube-state-graph-demo` breaks on its next submodule bump] → recorded in `proposal.md` as downstream work.

## Migration Plan

1. On the running release, unset `--app-metadata-metric` / `--app-metadata-labels` and their variables. Bodies lose the six fields and nothing else.
2. Remove `appmeta` from the routing table and drop any backend that served only it. A hot reload applies it.
3. Upgrade.

Embedders drop `Options.AppMetadata` and any use of the removed symbols; the compiler finds each one. Rollback is pinning the previous release and restoring the settings and the table entry. No stored data is involved.
