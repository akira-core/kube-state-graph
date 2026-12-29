## Context

See `proposal.md` for the motivation. This change supersedes decisions 1 to 4 of the archived change `resolve-application-from-labels`, which shipped in v0.11.0.

- One function, `resolveOwnerApplication` (`pkg/build/topology_owners.go`), states the controller chain for the builds and all lookups. It does not change.
- `/v1/graph` reads every family in one wave from the table `topologyLegs`. The other endpoints and the lookups read controllers and claims by name through lists of their own, which do not consult that table.
- The user's store had no `kube_daemonset_labels` when the previous change was written, and its Service and claim labels were unconfirmed. The user chose to read labels for every kind nevertheless.

## Goals / Non-Goals

**Goals:**

- A value of `application` always comes from the selected source.
- `annotation` issues exactly the queries it did and gives the same bodies.
- No additional round on any endpoint.

**Non-Goals:**

- A third value that keeps the fallback.
- A choice per request, or per kind.
- A configurable label key.
- A warning when no label family returns a row. An estate without ArgoCD looks the same.

## Decisions

### 1. One table per source

`pkg/build/applicationsource.go` holds, for each source, the six controller families, the Service family, the claim family, the Job query, the reader of a row's value and the renderer of the `application=` restriction. Every place that issues, scopes, tallies or parses an Application family asks that table. The alternative, a condition at each place, is how one place comes to be missed: the plan's skip map stops only the first wave, and seven other lists would still read the other source.

### 2. The parse takes the source

The resolvers read only the selected source's vectors and take the source as a parameter, so the compiler finds every caller. Pooling both vectors would give the same bodies in production, where the other source is never issued, but it would keep the fallback in the code and let tests pass that rely on it.

### 3. A label query has the error class of its annotation counterpart

ReplicaSets and Jobs degrade on `/v1/graph`, because their size grows with history; every other family fails the build. The three label legs were optional only because the annotation answered. A lost claim family would also substitute a value, since a claim with no Application of its own inherits one from its pods. A family that is not on the allowlist is an empty answer and not an error, so it never fails a build.

### 4. A lost Job family suppresses the hop, whatever the source

The hop needs to know that the Job has no Application of its own. `/v1/graph` checks the degraded state of the selected source's Job query. The node detail loses one label family at a time, so it passes on whether that family was the Job one. The other lookups and endpoints fail on any error and need no check.

### 5. The nearest object decides, for labels as for annotations

A Job's own label is used before its CronJob's, and a claim's before that of its pods. Kubernetes copies `jobTemplate` labels to Jobs and a StatefulSet's selector labels to its claims, so such an object has a label where it had no annotation. The value then differs from the Application only where the chart's release name does. Alternative: ignore the label of controlled Jobs. It would give the two sources different chains. The effect is documented.

### 6. The new families carry the fixed `label_app_kubernetes_io_instance!=""` selector

The reader discards an empty value before it keys or tallies a row, so the selector changes no output. The Service and claim annotation families have none and stay so, because `annotation` must not move.

### 7. The `application=` recovery reads one source

Stage 1 reads the six controller families and the claim family of the selected source. The bound on root values keeps the reserve of the tracking-id wrapper under both sources, so the 400 limit does not depend on the setting; a label split is never finer than the checked one.

### 8. The scoped lists in `pkg/promql` stay unions

`ControllerScopedQueries` and `ClaimScopedQueries` say which families can be scoped. Which of them a build issues is the decision of `pkg/build`.

### 9. `BodyVersion` is raised

Version 2 shipped with the fallback. The goldens are built by hand and do not move, so no test forces it. The source stays out of `CacheKey`, like the label keys.

## Risks / Trade-offs

- [A store with only the annotation silently shows no Application by default] → `BREAKING.md` leads with it and gives a query that lists the objects affected.
- [A `metricAllowlist` on kube-state-metrics drops the new series although the label allowlist names them] → stated in the preconditions.
- [A failed `kube_deployment_labels` query, tolerated in v0.11.0, now fails `/v1/graph`] → stated in `BREAKING.md`.
- [Tests written with annotations pass vacuously under the default source] → the suites run under both sources, `TestParseTopology_SelectedSourceAloneDecides` gives every kind different values in the two, and `TestSourcesAreExclusiveUpstream` checks the queries of every endpoint and lookup.
- [`annotation` changes by accident] → its queries on the by-reference endpoints were recorded before the code was touched (`pkg/build/testdata/annotation_fanout.golden`).

## Migration Plan

1. Add the instance label of the eight resources to `--metric-labels-allowlist`, and to a `metricAllowlist` if one is set.
2. Run the comparison queries of `BREAKING.md`.
3. If the annotation is right, set `annotation` instead. Embedders who change the setting change their cache namespace.

Rollback: pin the previous version. No setting restores the fallback.

## Open Questions

None that block the work.
