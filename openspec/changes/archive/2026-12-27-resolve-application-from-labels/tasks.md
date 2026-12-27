## 1. Queries

- [x] 1.1 Write failing tests in `pkg/promql` for the three label queries: rendering, dimensions, family, by-reference restriction, exact-value restriction
- [x] 1.2 Add `QDeploymentLabels`, `QStatefulSetLabels`, `QCronJobLabels` with their entries in `queryDims`, `queryFamily`, `fixedSelector`, `Render`, `ControllerScopedQueries` and `scopedLabel`, and the baseline lines
- [x] 1.3 Add the exact-value renderer for the `application=` root, refusing any family that is not a label family

## 2. The rule

- [x] 2.1 Write failing tests in `pkg/build`: label over annotation when they differ, label only, annotation only, two label values, CronJob label through a Job, Job annotation over CronJob label, DaemonSet
- [x] 2.2 Resolve each source separately and prefer the label per controller, leaving `resolveOwnerApplication` unchanged
- [x] 2.3 Prove the fixed label matcher output-preserving, and add the label slots to the row-order test

## 3. The setting

- [x] 3.1 Add `build.ApplicationSource` on `build.Options` and the lookup request types, rejecting an unknown value as the first step of every build and lookup; test that an unfiltered build then issues no query at all
- [x] 3.2 Add `--application-source` / `KSG_APPLICATION_SOURCE` to `internal/config`, pass it on in `cmd` and in the test servers, and log it at startup
- [x] 3.3 Add it to `kubegraph.Options`, `kubegraph.New` and the node detail request

## 4. `/v1/graph`

- [x] 4.1 Add the three optional legs; test the fan-out (40 and 46), the fallback, the degraded input and caller cancellation
- [x] 4.2 Skip the legs under `annotation` with a new skip map on the local plan; test that the query set is 37 and 43, that the series tally has no key for the three families, and that concurrent requests do not affect each other

## 5. `/v1/storage-graph` and `/v1/k8s-graph`

- [x] 5.1 Read the label families beside the annotation families in both controller stages and in the read-ahead, with unchanged round counts
- [x] 5.2 Extend the `application=` recovery with the label reads and unite the names per kind
- [x] 5.3 Test a Deployment whose label and annotation differ under both roots against the full read, a failed label chunk, and `annotation` against the present fan-out golden
- [x] 5.4 Add label rows to the estate of the output-preservation tests and refresh the fan-out golden

## 6. Lookups

- [x] 6.1 Read the label before the annotation in `ResolvePodApplication`
- [x] 6.2 Carry the source through `ResolvePodApplications` and `ResolveNodePodUsage`; extend the parity, round, self-metric name and fail-closed tests

## 7. Node detail

- [x] 7.1 Write failing tests: Application per controller kind and by both sources, no `owner` in the body, `<none>` and empty labels, several rows of one pod, each failure alone (one label family, and the owner read while label reads are in flight), more than 100 ReplicaSets, more than 1000 pods, a pod seen only in the lookback, ended context
- [x] 7.2 Add `Instant` to `NodeDetailQuerier` and regenerate the mocks
- [x] 7.3 Read the controllers from the discovery rows over the window plus one lookback, with each label family failing separately
- [x] 7.4 Add `application` to the result and the body, and the two `failed_inputs` names
- [x] 7.5 Extend the node detail goldens and the test that compares the route with the engine

## 8. Integration

- [x] 8.1 Add label series to the VictoriaMetrics fixtures and test all four endpoints, the `application=` root by label, and one run under `annotation`

## 9. Contract and documentation

- [x] 9.1 Raise `kubegraph.BodyVersion` and record it
- [x] 9.2 Write the `BREAKING.md` entry with the comparison query, and correct its statement about label tracking
- [x] 9.3 Update the kube-state-metrics preconditions, the metric and query-count tables, the routing and lookup documents, both READMEs, `CLAUDE.md` and the rule files
- [x] 9.4 Name the Application source among the things the cache key leaves out, in the `Engine.CacheKey` comment, the routing document and the `BREAKING.md` entry, with the advice to change the cache namespace
- [x] 9.5 Update the API annotations and run `make docs`

## 10. Verification

- [x] 10.1 Run `make ci`, the integration tests and the `embedder-go` checks on Go 1.27.1
- [x] 10.2 Check each scenario of this change against a test
