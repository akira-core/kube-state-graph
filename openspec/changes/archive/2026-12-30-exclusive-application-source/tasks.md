## 1. Baseline

- [x] 1.1 Record the queries of the annotation source on the by-reference endpoints, the `application=` root included, before touching production code

## 2. Queries

- [x] 2.1 Write failing tests in `pkg/promql` for the five label queries: rendering, dimensions, family, by-reference restriction, exact-value restriction
- [x] 2.2 Add the five queries to every table, and the baseline lines

## 3. The rule

- [x] 3.1 Write failing tests in `pkg/build`: each of the eight kinds under each source with different values, no fallback in either direction, the hop, the inheritance of a claim
- [x] 3.2 Add the table per source and make the resolvers read the selected source alone
- [x] 3.3 Gate the Job → CronJob hop on the selected source's Job family

## 4. The reads

- [x] 4.1 `/v1/graph`: skip the other source's eight families, with the error classes of decision 3; test 37 and 43 queries under both sources
- [x] 4.2 By-reference controllers and claims on `/v1/storage-graph` and `/v1/k8s-graph`, with unchanged round counts
- [x] 4.3 The `application=` recovery, a claim with two label values included
- [x] 4.4 The lookups and the node detail, a failed `kube_job_labels` read included

## 5. Tests

- [x] 5.1 Give the shared fixtures both sources and run the parity, output-preservation and fan-out suites under both
- [x] 5.2 Repair tests that inject a failure into a query the default source no longer issues
- [x] 5.3 Extend the component and integration tests

## 6. Contract and documentation

- [x] 6.1 Raise `kubegraph.BodyVersion` and record it
- [x] 6.2 Write the `BREAKING.md` entry with the comparison queries
- [x] 6.3 Update the other documents, both READMEs, `CLAUDE.md`, the rule files, the help text and the API annotations, and run `make docs`

## 7. Verification

- [x] 7.1 Run `make ci`, the integration tests and the `embedder-go` checks on Go 1.27.1
- [x] 7.2 Check each scenario of this change against a test
