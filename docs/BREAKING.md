# BREAKING — /v1/graph asks the store for the labels it reads

*Change: `cheaper-upstream-reads`.*

**What changed.** A `/v1/graph` build reads `kube_pod_info`, `kube_pod_owner`, `kube_replicaset_owner`, `kube_job_owner`, `kube_endpointslice_endpoints` and the ReplicaSet and Job families of the Application source as `group by (cluster, <az label>, <env label>, <labels read>) (last_over_time(…))`, and `kube_pod_container_info` as `max by (…) (tlast_over_time(…))`. The matchers inside are the same.

**Bodies.** Two cases differ, and `kubegraph.BodyVersion` is raised, so bodies stored under the previous one are not read:

- A pod UID that reported two addresses in the window. The store's row order used to decide `data.ipaddress`; it is now the lexically-smallest address, on `/v1/graph`, `/v1/storage-graph` and `/v1/k8s-graph`. A call edge resolved by that pod's address follows it.
- A container image that several backends hold. The latest time any of them saw it now decides `data.containers`, not the first backend's copy.

**Metrics and logs.** For these families `kube_state_graph_upstream_query_result_series`, `largest_leg` and `raw_series_counts` count the rows returned, which can be far fewer than the series the store selects. `-search.maxUniqueTimeseries` counts the selected ones, so an alert that compares the metric with that limit must move to a `count(last_over_time(…))` on the store ([how](upstream-metrics.md#watching-a-leg-approach-an-upstream-series-limit)). The warnings about a missing `cluster` label count rows too.

**For embedders.** `promql.Render` returns the new strings for these queries. A `promql.Querier` that recognises a query by a `last_over_time(kube_pod_info` prefix must match the metric name instead. One that ignores the aggregation and returns whole series builds the same graph. The label names in `kubegraph.Options.LabelKeys` are now part of every `/v1/graph` build, also of one without `az` or `env`, so a name PromQL does not accept (`topology.kubernetes.io/zone`) fails all of them.

**Migration.** Nothing to configure. A proxy that allows only listed query forms must allow the two aggregations.

---

# BREAKING — node detail queries: Go callers of `Router.QueryNodeDetail`

*Change: `cheaper-upstream-reads`.*

**What changed.** The node detail finds out once which steps cAdvisor covered, with a new query, `node_detail_missing_steps`, instead of inside every figure query. The figures and `GET /v1/node-detail` keep their meaning.

**Who is affected.**

- Go code that calls `promql.Router.QueryNodeDetail` itself. `node_detail_cpu_under_pressure` no longer returns one finished `throttled` ratio per pod. It returns the signals `throttled` and `periods` per container (an empty `container` is the pod's own cgroup): divide them and take the pod's highest. `counter_max` no longer implies a counted step; `QueryNodeDetail` drops an answer that holds nothing else.
- Go code with a `build.NodeDetailQuerier` of its own. It must return `throttled` and `periods` per container as above, or `throttled_under_pressure` disappears without an error. It also receives `node_detail_missing_steps`; an empty answer is always correct.
- Dashboards that list the `query` label of the self-metrics: `node_detail_missing_steps` is a new value. A failure of it slows a request down and removes no figure; it is logged and is not in `failed_inputs`.

**Migration.** None for the route, nor for `build.ResolveNodeDetail` and `kubegraph.Engine.NodeDetailFromValues` over a `*promql.Router`. No graph body changes.

---

# BREAKING — the Application source is a choice of one: label or annotation

*Change: `exclusive-application-source`.*

**What changed.** `--application-source` / `KSG_APPLICATION_SOURCE`, and `ApplicationSource` in the Go packages, now select the only source an ArgoCD Application is read from. The values and the default (`label`) are the same; the meaning of `label` is not:

| | `label` before | `label` now | `annotation` |
|---|---|---|---|
| Deployment, StatefulSet, CronJob | label, then annotation | label | annotation |
| DaemonSet, bare ReplicaSet, Job | annotation | label | annotation |
| Service, PersistentVolumeClaim | annotation | label | annotation |

Label is `app.kubernetes.io/instance`, taken verbatim. Annotation is `argocd.argoproj.io/tracking-id` up to its first `:`. The source that is not selected is neither queried nor used, and nothing falls back to it. This holds for `/v1/graph`, `/v1/storage-graph` (the `application=` root included), `/v1/k8s-graph`, `/v1/node-detail` and the Go lookups. The queries and graph bodies of `annotation` do not change.

**Who is affected.** Every deployment on the default source:

- An object with a tracking-id and no instance label loses its Application, as do the pods it controls. That is every DaemonSet, ReplicaSet, Job, Service and claim until kube-state-metrics exports their labels.
- A Job or a claim with an instance label of its own shows that value. Helm charts commonly set it to the release name, on Jobs and volume claim templates too. It decides before the CronJob's label, or before the Application a claim inherits from its pods.
- A failed label query fails a `/v1/graph` build for Deployments, StatefulSets, DaemonSets, CronJobs, Services and claims, as the annotation queries of those kinds always did. For ReplicaSets and Jobs it is logged and named in the build's degraded inputs.
- On `/v1/node-detail`, `application_labels` in `failed_inputs` means the pods that depend on the failed kind have no `application`.

Under either source, a node detail whose Job read failed no longer attributes that Job's pods to its CronJob.

**Upstream.** The default needs eight entries on kube-state-metrics:

```text
--metric-labels-allowlist=deployments=[app.kubernetes.io/instance],statefulsets=[app.kubernetes.io/instance],daemonsets=[app.kubernetes.io/instance],replicasets=[app.kubernetes.io/instance],jobs=[app.kubernetes.io/instance],cronjobs=[app.kubernetes.io/instance],services=[app.kubernetes.io/instance],persistentvolumeclaims=[app.kubernetes.io/instance]
```

Merge them into the flag you already pass: it may carry `nodes=[…]` and `endpointslices=[kubernetes.io/service-name]`. A `--metric-allowlist` or a scrape relabelling that names metrics must let the `kube_*_labels` series through as well. A `/v1/graph` build issues 37 topology queries without a matched volume and 43 with one, under either source; the default issued 40 and 46.

**For embedders.** No signature changes. The zero value of `build.ApplicationSource` still means label. New: `promql.QDaemonSetLabels`, `QReplicaSetLabels`, `QJobLabels`, `QServiceLabels`, `QPVCLabels`. A `promql.Querier` that serves a fixed set of queries must serve these. `kubegraph.BodyVersion` is raised, so bodies stored under the previous one are not read. The source is still not part of `Engine.CacheKey`: change your cache namespace when you change it.

**Migration.** Add the allowlist entries first, wait for a scrape, then list the objects that would lose their Application. Run this for `deployment`, `statefulset`, `daemonset`, `replicaset`, `cronjob`, `service` and `persistentvolumeclaim`, replacing the name in both metrics and in `on (…)`; for Jobs the metrics are `kube_job_*` and the label is `job_name`:

```promql
kube_deployment_annotations{annotation_argocd_argoproj_io_tracking_id!=""}
unless on (az, env, cluster, namespace, deployment)
  kube_deployment_labels{label_app_kubernetes_io_instance!=""}
```

Then list the DaemonSets, ReplicaSets, Jobs, Services and claims whose two names differ, with the first query of [the entry on the instance label](#breaking--a-pods-application-comes-from-its-controllers-instance-label-first) and the same replacements. If either lists objects whose annotation is the right one, set `KSG_APPLICATION_SOURCE=annotation` (in Go, `build.ApplicationSourceAnnotation`). No setting restores label with a fallback to the annotation. Rollback is pinning the previous version.

---

# NOT breaking — queries rejected with `429` are sent again

*Change: `retry-rejected-queries`.*

**What changed.** An upstream query that the store answers with `429 Too Many Requests` is sent again, at most twice, after a random pause of 0.5–1 s and then 1–2 s. Before, it failed at once. No other failure is retried. A retry is sent only while the request's deadline leaves more time than the rejected attempt took plus the pause, and the retries of a read the request can do without take at most a third of the time left. Graph bodies do not change for the same upstream answers.

**Who is affected.** Anyone whose store rejects queries: a request can now succeed or carry data it lacked before, and can take longer to fail. An embedder whose context has no deadline waits for up to three queue times of a permanently full store instead of one. A filtered graph reads the service graph only after the topology, so with a rejected optional query such a build can now time out when its later required reads need more than about two thirds of the deadline. `kube_state_graph_upstream_query_failures_total` still counts every rejected attempt, also when a later one succeeds.

**New.** `--upstream-max-retries` / `KSG_UPSTREAM_MAX_RETRIES`, `kube_state_graph_upstream_retries_total{backend}`, `kubegraph.Options.MaxRetries`, and in `promql`: `WithMaxRetries`, `DefaultMaxRetries`, `IsTooManyRequests`, `OptionalRead` and the optional metrics interface `RetryMetrics`.

**Rollback.** `--upstream-max-retries=0`, `promql.WithMaxRetries(0)`, or `kubegraph.Options{MaxRetries: -1}`.

---

# BREAKING — a pod's Application comes from its controller's instance label first

*Change: `resolve-application-from-labels`.*

**What changed.** A pod's ArgoCD Application is now its controller's `app.kubernetes.io/instance` label (`kube_deployment_labels`, `kube_statefulset_labels`, `kube_cronjob_labels`), and the `argocd.argoproj.io/tracking-id` annotation only where the label gives nothing. The choice is made per controller, before the Job → CronJob hop. It holds for `/v1/graph`, `/v1/storage-graph` (the `application=` root included), `/v1/k8s-graph`, `/v1/node-detail` and the three Go lookups. Where the two names differ, `data.application`, the `application` groups, a claim's inherited Application and the result of an `application=` root change. DaemonSets, Jobs, bare ReplicaSets, Services and PersistentVolumeClaims are read from their annotation as before, so where the names differ a pod can show the label's name and its Service or claim the annotation's.

`/v1/node-detail` now reports `application` on each pod that resolves one, and two new `failed_inputs` names, `application_labels` and `controllers`.

**The new setting.** `--application-source` / `KSG_APPLICATION_SOURCE` takes `label` (default) or `annotation`; any other value stops startup. `annotation` issues no label query, so the queries and graph bodies are those of the previous release.

**Upstream.** A `/v1/graph` build issues three more queries in the existing wave (40 without a matched volume, 46 with one). A failed one is logged, the annotation answers for that kind, and the family is named in the build's degraded inputs. `/v1/storage-graph`, `/v1/k8s-graph` and the lookups read the label families beside the annotation families with no further round, and fail on their errors as on any other. A node detail adds at most two rounds of controller reads. The series need `--metric-labels-allowlist=deployments=[app.kubernetes.io/instance],statefulsets=[app.kubernetes.io/instance],cronjobs=[app.kubernetes.io/instance]` on kube-state-metrics; without it nothing changes. A label series that lacks the `az` / `env` external labels matches no filtered request. A routing table whose `ksm` and `kubelet` series live in one store needs `families: [kubelet, ksm]` on that backend, for the node detail's controller reads.

**For embedders.** New: `build.ApplicationSource` with `build.ApplicationSourceLabel` / `ApplicationSourceAnnotation`, the `ApplicationSource` field on `build.Options`, `kubegraph.Options`, `build.PodApplicationRequest`, `PodApplicationsRequest`, `NodePodUsageRequest` and `NodeDetailRequest`, `build.NodeDetailPod.Application`, `nodedetail.Pod.Application`, `promql.QDeploymentLabels` / `QStatefulSetLabels` / `QCronJobLabels`, `promql.InstanceLabel` and `promql.RenderInstanceLabelScoped`. The zero value of the source means label first. `build.NodeDetailQuerier` also requires `Instant` (a `*promql.Router` has it). `kubegraph.BodyVersion` is raised, so bodies stored under the previous one are not read. The source is **not** part of `Engine.CacheKey`: change your cache namespace when you change it.

**Who is affected.** A deployment whose store carries the instance label with a value other than the Application name. Helm charts commonly set it to the release name, and ArgoCD tracks by annotation by default since 3.0 (`application.resourceTrackingMethod` in `argocd-cm`). A label value also ends at 63 characters, so a longer Application name is cut. A controller with the label and no tracking-id is affected too: its pods had no Application and now get the label's value, for example the release name of a Helm release that ArgoCD does not manage.

**Migration.** Before upgrading, run two queries against your store. Both need the label allowlist entry to be in place. The first lists the Deployments whose tracking-id names another Application than their instance label; repeat it with `statefulset` and `cronjob` in place of `deployment`:

```promql
(
  label_replace(
    kube_deployment_annotations{annotation_argocd_argoproj_io_tracking_id!=""},
    "application", "$1", "annotation_argocd_argoproj_io_tracking_id", "([^:]*).*")
  unless on (az, env, cluster, namespace, deployment, application)
  label_replace(
    kube_deployment_labels{label_app_kubernetes_io_instance!=""},
    "application", "$1", "label_app_kubernetes_io_instance", "(.*)")
)
and on (az, env, cluster, namespace, deployment)
  kube_deployment_labels{label_app_kubernetes_io_instance!=""}
```

The second lists the Deployments with the label and no tracking-id, whose pods gain an Application; repeat it in the same way:

```promql
kube_deployment_labels{label_app_kubernetes_io_instance!=""}
unless on (az, env, cluster, namespace, deployment)
  kube_deployment_annotations{annotation_argocd_argoproj_io_tracking_id!=""}
```

Only when both are empty for all three kinds does no pod's Application change. If either lists objects and the annotation is right, set `KSG_APPLICATION_SOURCE=annotation`. Rollback is that setting, or pinning the previous version.

---

# NOT breaking — node detail summary (`GET /v1/node-detail`) and pressure series

*Change: `add-node-detail-api`.*

**What changed.** A new route, `GET /v1/node-detail`, summarises one Kubernetes node over a window: the node's waiting (kernel pressure stall information), its usage and capacity, and each pod's usage, share, waiting, throttling and per-container waiting. See [`upstream-metrics.md`](upstream-metrics.md#node-detail). It adds the error reasons `missing_node`, `node_not_observed` (404), `no_usage_series` (404) and `too_many_series` (400). For embedders: `build.ResolveNodeDetail` with its request, result and `build.NodeDetailQuerier` types, `build.ErrInvalidNodeDetailRequest`, `build.ErrTooManySeries`, `promql.Router.QueryNodeDetail` and `promql.NodeDetailQuery`, `promql.ErrLabelQueryLimit`, `kubegraph.ParseNodeDetailValues`, `kubegraph.Engine.NodeDetailFromValues`, `kubegraph.ErrNodeDetailNeedsRouter` and the package `pkg/nodedetail`. `build.ResolveNodePodUsage` gains an opt-in, `NodePodUsageRequest.ResolvePressure`, that adds pressure and CPU-throttling time series for the node and each pod through four more range queries; `promql.Router.QueryRange` accepts those four.

**Prerequisites.** Pod pressure needs Kubernetes 1.34 or later, cgroup v2 and a kernel that collects PSI. Node pressure needs node_exporter's `pressure` collector, with `cluster` / `az` / `env` / `node` labels, ingested into the store that serves the `kubelet` family. Several popular charts drop or mislabel these series by default: see [chart defaults](upstream-metrics.md#chart-defaults). Without them the route answers with statuses that say so.

**Unchanged.** No existing route, flag, parameter, response body, golden, `kubegraph.BodyVersion`, self-metric name, routing-table requirement, exported signature or interface moves. No graph build issues a new query. `--build-timeout`, `--max-window` and `--max-inflight-builds` apply to the new route too, and its upstream queries appear under new values of the existing `query` label. With the opt-in off, `ResolveNodePodUsage` issues exactly the queries it did. The message of the label query's over-limit error is the same.

**Who is affected.** Nobody, unless they call the new route or functions. New fields on `NodePodUsageRequest`, `NodePodUsage` and `PodUsage` are zero by default, so keyed literals compile unchanged; `promql.IsNodeUsageQuery` now also reports the four pressure queries.

**Migration.** None. No configuration change is needed. Rollback is pinning the previous version.

---

# BREAKING — Istio v1.32.2 release: module requirements

*Change: dependency bump (`istio.io/istio`, `ClickHouse/clickhouse-go`).*

**What changed.** `istio.io/istio` moves from a commit on Istio's master branch to the v1.32.2 release, so `istio.io/api` no longer needs a manual downgrade. The module now requires:

| module | before | after |
|---|---|---|
| `istio.io/istio` | v0.0.0-20261203004201-f36614deb086 | v1.32.2 |
| `istio.io/api` | v1.32.0-alpha.0.0.20261130232941-0b6d841b7a80 | v1.32.2-0.20261216012523-22190d5fd67f (the commit tagged v1.32.2) |
| `istio.io/client-go` | v1.32.0-alpha.0.0.20261130233341-e4c9ab5d963f | v1.32.2-0.20261216013224-8be4d017b71a |
| `github.com/ClickHouse/clickhouse-go/v2` | v2.52.0 | v2.53.0 |
| `k8s.io/api`, `apimachinery`, `client-go` (and the other `k8s.io/*`) | v0.37.1 | v0.37.2 |
| `google.golang.org/grpc` | v1.85.0 | v1.86.0 |
| `golang.org/x/net` | v0.64.0 | v0.65.0 |
| `go.opentelemetry.io/otel/exporters/prometheus` | v0.69.0 | v0.70.0 |

The release carries the fix of all 17 Istio advisories that led to the master commit, and of four more published on 2026-12-17, after that commit. `govulncheck` cannot show this: the Go vulnerability database records those fixes as `v0.0.0-…` versions, which every release tag sorts above. It was checked against the patched versions in Istio's own advisories and the commits of the release branch.

**Unchanged.** Route outcomes: both Istio versions build the same `RouteConfiguration` for the same Gateway, VirtualServices and Services. No HTTP route, flag, response body, status or self-metric changes, and the `go` directive stays at 1.27.1.

**Who is affected.**

- **An embedder that links `pkg/route`** and followed the v0.6.0 instructions. The downgrade is obsolete, and running it again takes this module back to v0.10.0 or older.
- An embedder that uses `istio.io/api` fields found only on Istio's master branch: `PortTrafficPolicy.RetryBudget`, `JWTRule.OutputPayloadToMetadata`, `JWTRule.FailedStatusMetadataKey`, `JWTRule_PERMISSIVE` and `MeshConfig.CertSignerNamespaceMap` no longer compile.
- An embedder that requires a master commit of `istio.io/istio` itself. Every `v0.0.0-…` version sorts below v1.32.2, so the release replaces it without an error; keeping the commit takes a `replace`.
- An embedder that passes `WithoutUnits` or `WithoutCounterSuffixes` to the OpenTelemetry Prometheus exporter, which v0.70.0 removes.
- A deployment whose `--route-store-dsn` is an `http://` or `https://` URL behind a redirect. The ClickHouse client now rejects redirects, so the server does not start. `clickhouse://` is unaffected.

**Migration.** Upgrade with `go get github.com/akira-core/kube-state-graph@<version>` and `go mod tidy`, with no version for `istio.io/api`. Use `WithTranslationStrategy` instead of the removed exporter options, and point an HTTP route-store DSN at the final endpoint. Rollback is pinning the previous version, which brings the `istio.io/api` downgrade back.

---

# NOT breaking — storing finished graphs outside the engine

*Change: `add-result-cache-support`.*

**What changed.** Additions for embedders that keep finished bodies in a store of their own, none with an HTTP route:

- `kubegraph.Engine.BuildResult(ctx, endpoint, values)` returns the body of the matching `*FromValues` method with the aligned `Start` / `End` and `DegradedInputs`, the sorted names of the inputs whose read failed and was skipped (nil for a complete build). `graph.Graph` carries the same field.
- `kubegraph.Engine.CacheKey(endpoint, values)` returns one key per distinct request without a query. It starts with the new `kubegraph.BodyVersion`, which is raised whenever a body changes for the same request and data. The key does not identify the engine, so a shared store needs your own namespace in front of it. See [`upstream-backend-routing.md`](upstream-backend-routing.md#storing-results-outside-the-engine).
- The self-metric `kube_state_graph_query_cache_oversized_total` counts upstream results that are never cached because one of them costs more than the whole budget. An embedder's recorder gets it by also implementing `promql.CacheOversizedMetrics`.

Three corrections come with them:

- **A build whose context ended is an error.** `Build`, `BuildStorage` and `BuildK8s` could return a graph with parts missing and a nil error when the context ended between two rounds of reads, during route resolution, or while every query was answered from the cache. They now return the `timeout` or `canceled` build error.
- **A storage or k8s build no longer races with itself when its context ends.** A read that gave up waiting could let a later one use rows that were still being written.
- **A negative `kubegraph.Options.QueryCacheTTL` disables the query-result cache**, as documented. It used to run the cache with the default 60 s lifetime.

**Unchanged.** No HTTP route, flag, parameter, response body, status or existing self-metric moves: the server already answered `504` / `499` for an ended context. No signature changes, and a recorder that implements only `promql.CacheMetrics` works as before. No upstream query is added or removed.

**Who is affected.** Nobody through the additions. An embedder that sets a negative `QueryCacheTTL` loses the cache it asked to turn off, so repeated builds query the upstream again. An embedder that used the graph of a build whose context had ended now gets the error.

**Migration.** Use `QueryCacheTTL: 0` for the default lifetime. Rollback is pinning the previous version.

---

# BREAKING — OpenTelemetry v1.48: exporter settings, span names and module requirements

*Change: dependency bump (the OpenTelemetry family).*

**What changed.** The module requires `go.opentelemetry.io/otel` (with `log`, `sdk`, `sdk/log`, `trace` and the OTLP trace exporters) v1.48.0, up from v1.47.0, and `contrib/instrumentation/net/http/otelhttp` v0.73.0, up from v0.72.0. No route, flag, response body or self-metric changes, and a server with no OTLP endpoint is unaffected. With telemetry on:

- **Transport security of traces.** An `http://` or `https://` scheme in the OTLP endpoint now decides plaintext or TLS, and `OTEL_EXPORTER_OTLP_INSECURE` / `OTEL_EXPORTER_OTLP_TRACES_INSECURE` no longer override it. `https://` with `INSECURE=true` used to send plaintext and now uses TLS; `http://` with `INSECURE=false` used to use TLS and **now sends plaintext**. Logs already behaved this way.
- **Outbound span names.** The client span of each upstream request is named `POST` or `GET`, no longer `HTTP POST` / `HTTP GET`. `prometheus.query` and the server spans keep their names.
- **Query string on server spans.** Each `/v1/*` server span carries `url.query`, the request's query string. Every span attribute value is now cut at 2048 characters by default; `OTEL_SPAN_ATTRIBUTE_VALUE_LENGTH_LIMIT` or `OTEL_ATTRIBUTE_VALUE_LENGTH_LIMIT` sets another limit, and a negative value removes it.
- **OTLP over HTTP** (`OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf`). `OTEL_EXPORTER_OTLP_TIMEOUT` (default 10 s) now bounds a whole export including its retries, and the trace exporter also retries a refused connection. If the collector is down at shutdown, the flush can therefore use up the grace period, so the process prints `otlp shutdown timed out` and exits non-zero where it used to exit at once. The gRPC trace exporter already did this.

**Who is affected.** A deployment whose endpoint scheme and `INSECURE` variable disagree, and dashboards, sampling rules or searches keyed on the old client span names. An embedder is also affected if its own code:

- names the type `*otelhttp.Transport`, which is removed (`otelhttp.NewTransport` returns `http.RoundTripper`);
- imports `go.opentelemetry.io/otel/log/global`, now a separate, deprecated module, so the build fails with a missing `go.sum` entry;
- installs a global `MeterProvider`: the `http.client.*` metrics of the upstream transport lose `http.client.request.body.size` and the `url.scheme` attribute by default, and gain `error.type` on 4xx and 5xx answers.

**Migration.** Before upgrading, make the endpoint scheme match the transport you want, and match both span names during the rollout. Embedders: declare the field or return type as `http.RoundTripper`; use `otel.GetLoggerProvider` / `otel.SetLoggerProvider` instead of `log/global`, or run `go mod tidy` to keep it. Rollback is pinning the previous version.

---

# BREAKING — the application-metadata metric is removed

*Change: `remove-app-metadata`.*

**What changed.** The optional application-metadata metric is gone. `--app-metadata-metric` and `--app-metadata-labels` are removed, so passing either stops startup with `flag provided but not defined`. `KSG_APP_METADATA_METRIC` and `KSG_APP_METADATA_LABELS` are no longer read: a server configured only through them starts normally and, with no log line, stops returning the data they produced.

**Response fields.** The six group fields the metric filled are gone: `data.namespace_owner`, `data.namespace_group`, `data.namespace_group_owner` and `data.namespace_alias` on `namespace` groups, and `data.deployed_by` and `data.deployed_at` on `application` groups, on `/v1/graph`, `/v1/storage-graph` and `/v1/k8s-graph`. Every body equals the one the previous release produced with the metric unset. These are response-field removals inside v1: all six were `omitempty` and absent unless an operator configured the metric. `data.application` and the `application` groups are unaffected, because they come from the ArgoCD tracking-id annotations. `ALERTS` is again the only query whose upstream error does not fail a storage or k8s build.

**Routing table.** The `appmeta` upstream query family is removed, leaving six. A table that names it is rejected with `unknown family "appmeta"` and the backend's name: fatal at startup, and on a hot reload the previous table keeps serving. A label query (`Router.QueryLabels`) declaring family `appmeta` fails the same way and issues no query, so a metric read like that has to be declared under another family the table serves.

**Go API.** For embedders, these are removed, so a keyed literal or a read of one no longer compiles: `build.Options.AppMetadata`, `build.Topology.NamespaceMetadata`, `build.Topology.ApplicationMetadata`, `kubegraph.Options.AppMetadata`, `graph.Graph.NamespaceMetadata`, `graph.Graph.ApplicationMetadata`, the types `graph.NamespaceMeta`, `graph.ApplicationMeta`, `graph.NamespaceRef` and `graph.ApplicationRef`, and the six `cytoscape.NodeData` fields `NamespaceOwner`, `NamespaceGroup`, `NamespaceGroupOwner`, `NamespaceAlias`, `DeployedBy` and `DeployedAt`. In `pkg/promql`: `AppMetadataSource`, the eight `DefaultAppMetadata*Label` constants, `RenderAppMetadata`, `RenderAppMetadataByNamespace`, `AppMetadataClusterMatcherCost`, `QAppMetadata`, `FamilyAppMeta`, and `FamilyServer` with `(*Router).Serves`.

**Who is affected.** Any deployment that set either flag or variable or names `appmeta` in its routing table, any client that reads the six fields, and any embedder of the symbols above. A deployment that did none of these sees no change.

**Migration.** In this order, which the release you are running also accepts:

1. Unset `--app-metadata-metric` / `--app-metadata-labels` and `KSG_APP_METADATA_METRIC` / `KSG_APP_METADATA_LABELS`. A forgotten flag stops the upgraded server; a forgotten variable is ignored without a log line.
2. Remove `appmeta` from the routing table, and drop any backend that served only it (a backend with no family is rejected). A hot reload applies it.
3. Upgrade.

A client that needs the six values joins them itself on the `(cluster, namespace)` or `(cluster, namespace, application)` that its groups name. Rollback is pinning the previous version, then restoring the settings and any `appmeta` backend.

---

# NOT breaking — batch pod Application lookup

*Change: `add-node-pod-usage-applications`.*

**What changed.** Two additions for embedders, neither with an HTTP route. `build.ResolvePodApplications(ctx, promql.Querier, build.PodApplicationsRequest)` resolves the ArgoCD Application of up to 1600 `(namespace, pod)` pairs of one cluster identity (`Cluster`, `AZ`, `Env` all required) with the graph build's controller-annotation chain, in one to three rounds of routed `ksm` instant queries, and fails closed on any query error; its validation failures wrap `build.ErrInvalidPodApplicationsRequest`. `build.ResolveNodePodUsage` gains an opt-in, `NodePodUsageRequest.ResolveApplications`, that fills a new `PodUsage.Application` for the discovered pods through the same rounds, issued beside the range queries; an upstream error there leaves every Application empty and sets the new `NodePodUsage.ApplicationsDegraded` instead of failing the request. With the opt-in on, the querier must also be a `promql.Querier` (a `*promql.Router` is) and neither label key may be `namespace` or `pod`. See [`upstream-backend-routing.md`](upstream-backend-routing.md#many-pods-applications).

One graph-build rule is made deterministic. When a ReplicaSet reports several Deployment owners in the window, `data.owner` and `data.application` of its pods now follow the lexically-smallest Deployment, which `build.ResolvePodApplication` already picked; before, the last row the upstream returned won. Kubernetes gives a live ReplicaSet one Deployment owner, so a body changes only in that defensive case, and no golden moves.

**Unchanged.** No HTTP route, flag, parameter, self-metric name, routing-table requirement or existing signature moves. `NodeUsageQuerier` is not widened and no mock is regenerated. With the opt-in off, `ResolveNodePodUsage` issues exactly the queries it did. The new fields are zero by default, so keyed literals compile unchanged.

**Who is affected.** Nobody, unless they call the new function or set the opt-in. An embedder that passes `ResolveNodePodUsage` a querier implementing only `NodeUsageQuerier` gets `ErrInvalidNodePodUsageRequest` once it sets `ResolveApplications`. The lookups also read the controller's `app.kubernetes.io/instance` label, so a cluster that tracks Argo CD by that label resolves its pods' Applications (see [the label source](#breaking--a-pods-application-comes-from-its-controllers-instance-label-first)).

**Migration.** None. Rollback is a revert.

---

# BREAKING — node pod usage no longer reports Cilium `lxc*` interfaces

*Change: `skip-lxc-node-interfaces`.*

**What changed.** `build.ResolveNodePodUsage` leaves every interface whose name starts with `lxc` out of `NodeUsage.Interfaces`. These are Cilium's host-side pod endpoints and `lxc_health`. The two node network queries carry a fixed `interface!~"lxc.*"` matcher, so the upstream store never returns those streams and they no longer count toward `MaxSeries`; the reader drops the same names as well. Physical interfaces, `cilium_host`, `cilium_net`, `cilium_vxlan` and every other CNI's interfaces (Calico `cali*`, for example) are reported as before. No request field, result field, HTTP route or graph build changes.

**Who is affected.** An embedder that reads `lxc*` entries from `NodeUsage.Interfaces` on Cilium nodes. A Cilium node that ran more pod endpoints over the range than `MaxSeries` used to fail on `node_root_network_receive`; it now succeeds. Any other interface named `lxc*`, such as an LXC bridge `lxcbr0`, is left out too.

**Migration.** Read a pod's traffic from its own `PodUsage.NetworkReceiveBytesPerSecond` / `NetworkTransmitBytesPerSecond`; the host end of a pod endpoint carries the same bytes in the opposite direction. No code change is needed otherwise. Rollback is pinning the previous version.

---

# BREAKING — `go 1.27.1` and raised module requirements for the Istio, `x/net` and Go security fixes

*Change: dependency and toolchain bump (`istio.io/istio`, `golang.org/x/net`, `go1.27.5`), clearing every advisory `govulncheck` reported.*

*Applies to v0.6.0 through v0.10.0. Later versions use an Istio release and must not downgrade `istio.io/api`: see the Istio v1.32.2 entry above.*

**What changed.** `govulncheck` reported 23 advisories reachable from this module's code: 17 in the pinned `istio.io/istio` pseudo-version (GO-2026-7078 to GO-2026-7081 and GO-2026-7083 to GO-2026-7095), two in `golang.org/x/net` v0.63.0 that the standard library shares (GO-2026-7051, excessive CPU in IDNA processing, reached from `pkg/promql`'s HTTP client; GO-2026-7052, excessive CPU in `ReverseProxy` trailer forwarding), and four in the go1.27.4 standard library alone (GO-2026-7037, GO-2026-7038, GO-2026-7039, GO-2026-7049). The module now requires:

| module | before | after |
|---|---|---|
| `go` directive | 1.26.0 | **1.27.1** |
| `toolchain` directive (and the server image's builder) | go1.27.4 | go1.27.5 |
| `istio.io/istio` | v0.0.0-20260410004459-189832a289c1 | v0.0.0-20261203004201-f36614deb086 |
| `istio.io/api` | v1.32.1 | v1.32.0-alpha.0.0.20261130232941-0b6d841b7a80 |
| `istio.io/client-go` | v1.29.0-alpha (pseudo-version) | v1.32.0-alpha.0.0.20261130233341-e4c9ab5d963f |
| `k8s.io/api`, `apimachinery`, `client-go` (and the other `k8s.io/*`) | v0.35.3 | v0.37.1 |
| `github.com/envoyproxy/go-control-plane/envoy` | v1.40.0 | v1.40.1-0.20261121235324-cf54211a9308 |
| `google.golang.org/grpc` | v1.84.0 | v1.85.0 |
| `golang.org/x/net` | v0.63.0 | v0.64.0 |
| `sigs.k8s.io/gateway-api` | v1.5.1 | v1.7.0 |

The `go` directive rises because the fixed `istio.io/istio` declares `go 1.27.1`, and `pkg/` still builds, vets and tests on Go 1.27.1 (CI job `embedder-go`). The `toolchain` line moves to go1.27.5, the release carrying the six standard-library fixes; it binds this module only, so an embedder's own toolchain decides whether its binary has them. The `istio.io/istio` commit is on Istio's master branch and is the earliest that carries every fix: each fix commit the Go vulnerability database names for the 17 advisories is an ancestor of it, and two name it directly. The `release-1.32` branch, which builds against the released `istio.io/api` v1.32.1, descended from only one of those commits when this change was made, so it is not used.

`istio.io/api` moves to the pseudo-version that `istio.io/istio` commit is built against. It sorts BELOW every v1.32.0 pre-release and release tag (v1.32.0-beta.0 through v1.32.1) although it is newer code: the Istio master commit reads fields those tags lack (`PortTrafficPolicy.RetryBudget`, `JWTRule.OutputPayloadToMetadata`), so with any of them `istio.io/istio` does not compile. This repository's Dependabot ignores `istio.io/api` for that reason; it moves only together with `istio.io/istio`.

`pkg/route` follows two istiod changes. The in-memory config store is built by `memory.NewController(schemas, skipValidation)`. A gateway proxy's sidecar scope is now set AFTER its gateways, istiod's own order, because a router's scope carries the VirtualServices bound to its gateway set; scoping first left every gateway RouteConfiguration without virtual hosts. Route outcomes are unchanged (the `pkg/route` suites, the route e2e and the oracle sweep pass).

**Who is affected.**

- An embedder on Go older than 1.27.1. With `GOTOOLCHAIN=local` the build fails, because this module requires `go >= 1.27.1`. With the default `GOTOOLCHAIN=auto`, Go downloads a newer toolchain.
- **Every embedder that links `pkg/route`.** Its `go.mod` already requires `istio.io/api` v1.32.0 or newer, because v0.4.0 of this module required v1.32.0 and `go mod tidy` recorded it as `// indirect`. Minimum-version selection keeps that version, `go mod tidy` does not lower it, and `istio.io/istio` then fails to compile (`t.RetryBudget undefined`, `rule.OutputPayloadToMetadata undefined`). An embedder that does not link `pkg/route` compiles no Istio package; it only inherits the higher floors above.
- Every importer inherits the higher `k8s.io/*`, `grpc` and `x/net` floors, whether or not it asks for them.

**Migration.** Build with Go 1.27.1 or newer; go1.27.5 or newer also carries the standard-library fixes above. An embedder that links `pkg/route` must downgrade `istio.io/api` explicitly, in the same step as the upgrade: `go get github.com/akira-core/kube-state-graph@<version> istio.io/api@v1.32.0-alpha.0.0.20261130232941-0b6d841b7a80`. Rollback is a revert, which brings the advisories back.

---

# NOT breaking — node pod usage lookup (`build.ResolveNodePodUsage`)

*Change: `add-node-pod-usage`.*

**What changed.** A Go-only lookup for embedders: given one node (raw `cluster`, `az`, `env`, `node`) and an aligned range and step, `build.ResolveNodePodUsage` returns every pod on that node over the range with its CPU, memory and network trend, plus the node's own root-cgroup CPU, memory and per-interface network. It reads cAdvisor through a new routed range path, `promql.Router.QueryRange`, and discovers pods with one `kube_pod_info` label query. New exported API: `promql.Range`, `promql.RangeQuery`, `promql.RangeQuerier`, `promql.ErrRangeUnsupported`, `promql.RenderNodeUsage`, `promql.IsNodeUsageQuery`, `promql.ValidateLabelValue`, `promql.IsLabelName`, `(*promql.Client).QueryRange`, eight `Query` constants in the `kubelet` family, and in `pkg/build` the request and result types, `NodeUsageQuerier`, four limit and default constants and three error sentinels. See [`upstream-backend-routing.md`](upstream-backend-routing.md#range-query) and [`upstream-metrics.md`](upstream-metrics.md#cadvisor-and-node_exporter).

**Unchanged.** No HTTP route, flag, parameter, response body, self-metric name or existing signature moves, and no graph build issues the new queries. The routing table needs no edit: the queries ride the already-required `kubelet` family. Instant queries keep their guard order (cache → coalescing → slot); a range query takes only the slot.

**Who is affected.** Nobody, unless they call the new lookup. A caller needs cAdvisor series in the `kubelet` store carrying `cluster`, the configured `az` / `env` labels and `node`. An embedder that implements `promql.Querier` with its own client and wants range queries implements `promql.RangeQuerier` too; without it the range path fails with `promql.ErrRangeUnsupported`.

**Migration.** None. Rollback is a revert.

---

# BREAKING — the application-metadata metric no longer supplies a pod's Application

*Change: `remove-app-metadata-pod-field`.*

**What changed.** The metric no longer supplies a pod's Application: the metric's `pod` label carries a static value in real deployments, so a per-pod join either missed every pod or attached an Application to the wrong one. A pod's `data.application` now comes only from the controller-annotation chain on every endpoint (`/v1/graph`, `/v1/storage-graph`, `/v1/k8s-graph`), and an Application-less PVC inherits only controller-chain values from its mounting pods. Application groups follow. The metric keeps supplying the six group fields (`namespace_owner`, `namespace_group`, `namespace_group_owner`, `namespace_alias`, `deployed_by`, `deployed_at`) by the same rules, and rows are still read whatever their `pod` label holds.

**The `application=` seed is removed.** `/v1/storage-graph` with an `application=` root no longer issues the application-metadata seed: candidate pods come only from the three-stage tracking-id recovery, and the seed's separate chunk cap goes with it. A root set that only that cap rejected (400 `invalid_scope`) is now admitted; the tracking-id cap is the only root cap left.

**The pod Application lookup no longer reads the metric.** `build.ResolvePodApplication` never issues an `appmeta` query: zone and environment pinning come only from the pod-owner rows, and an ownerless pod resolves an empty Application after the pod-owner query (it no longer pins from, or fails `ErrAmbiguousPod` on, metric rows). **Go API:** `build.PodApplicationRequest.AppMetadata` is removed, with no deprecated shim; the compiler finds each use.

**The `pod` field is removed from the source.** `--app-metadata-labels` / `KSG_APP_METADATA_LABELS` naming `pod` fails startup with `app-metadata-labels: field "pod" was removed`; the label name `pod` is no longer reserved, so another field may bind it, and the metric keeps eight fields. **Go API removed, no deprecated shim:** `promql.AppMetadataSource.Pod`, `promql.DefaultAppMetadataPodLabel`, `promql.RenderAppMetadataByApp` and `promql.AppMetadataMatcherCost` (used only by the removed seed). **Migration:** drop `pod=…` from the labels setting before upgrading; an embedder drops the field and the two functions, and the compiler finds each use.

**The application-metadata read now degrades on `/v1/storage-graph` and `/v1/k8s-graph`.** It used to fail those two requests with 502 `upstream query failed: app_metadata`. The metric feeds only the six group fields, so a failure of any chunk now discards the whole vector, logs one Warn and answers 200 with the metric-unset body, as `/v1/graph` already did. **Log change on all three endpoints:** the Warn `optional topology query failed; continuing with empty vector` for `query=app_metadata` no longer carries an `error` attribute (the error chain embeds the backend URL and, on a bad query, the configured metric name; the client has already logged the full error). A caller cancel or build timeout still gives 499 / 504, and a failing required sibling still gives its own reason. **Who is affected:** a client that retried or alerted on that 502, and a log alert that matched the `error` attribute. **Migration:** alert on the Warn message and `query=app_metadata`.

**Rows without a namespace no longer reach the group maps.** A metric row with an empty namespace label used to leave `{cluster, ""}` entries in `Graph.NamespaceMetadata` / `Graph.ApplicationMetadata`; it now feeds no pick. No wire body changes (no node carries an empty namespace), but an embedder that ranges over those maps no longer sees the empty-namespace keys. Two new diagnostics ship with it: a Warn once per `Builder` when a configured label is absent from every row read (field and label, never the metric name), and a per-build Debug `app_metadata_rows_skipped`.

**Who is affected.** A deployment that enabled `--app-metadata-metric` and whose rows' `pod` label happened to equal real pod names: those pods now carry their controller-chain Application or none, and the `application` compound groups and PVC inheritance follow. Nothing changes for a deployment with the metric unset.

**Migration.** Annotate a pod's controller with the ArgoCD tracking id to restore its Application. Rollback is a revert.

---

# BREAKING — module requirements raised: `client_golang` v1.25, `otel` v1.47, `istio.io/api` v1.32

*Change: dependency bumps (`prometheus/client_golang`, `prometheus/common`, the OpenTelemetry family, `istio.io/api`).*

**What changed.** The module's `go.mod` now requires:

| module | before | after |
|---|---|---|
| `github.com/prometheus/client_golang` | v1.23.2 | **v1.25.0** |
| `github.com/prometheus/common` | v0.67.5 | v0.73.1 |
| `go.opentelemetry.io/otel` (and `sdk`, `trace`, the OTLP exporters) | v1.46.0 | v1.47.0 |
| `go.opentelemetry.io/otel/log`, `sdk/log` | v0.22.0 | v1.47.0 |
| `istio.io/api` | v1.29.0-alpha (pseudo-version) | v1.32.0 |
| `golang.org/x/net` | v0.61.0 | v0.62.0 |

Go's minimum-version selection raises an importing module to at least these, whether or not it asks for them. The `go` directive is unchanged (`go 1.26.0`); only the `toolchain` line moved (`go1.27.3` to `go1.27.4`) and it binds this module alone. `pkg/` still builds, vets and tests on Go 1.27.1 (CI job `embedder-go`).

The one source-incompatible step is `client_golang` v1.25: every method of `api/prometheus/v1.API` that returned `(value, Warnings, error)` now returns `(value, Warnings, Infos, error)` — `Query`, `QueryRange`, `LabelNames`, `LabelValues` and `Series`. `Infos` are advisory notes, not truncation; this module drops them, and `Warnings` remains its only partial-result signal.

**Who is affected.** An in-process embedder whose OWN code calls those `v1.API` methods, or implements `v1.API` (a test fake, a wrapper), and so cannot compile once it resolves `client_golang` v1.25. An embedder that only uses `pkg/kubegraph`, `pkg/build`, `pkg/promql` or `pkg/graph` through this module's own API is not affected by the signature change; it only inherits the higher version floors above. `go.opentelemetry.io/otel/log/global`, which an embedder may use to install its own logger provider, is deprecated in v1.47 but still works and shares the provider that `otel.GetLoggerProvider` / `otel.SetLoggerProvider` use.

**Migration.** Add the extra return to each call (`val, warns, _, err := api.Query(...)`) and to any `v1.API` fake, or stay on this module's previous release until you can. `go get github.com/prometheus/client_golang@v1.25.0` in the embedding module to make the floor explicit. Rollback is a revert.

---

# BREAKING — `translate.Translator.Translate` takes a context

*Change: `route-engine-memo-and-cache`.*

**What changed.** `pkg/route/translate`'s `(*Translator).Translate(in ScopedInput)` is now `Translate(ctx context.Context, in ScopedInput)`. An ended context returns its cause before any istiod world is built, and ends the wait for the world's config controllers to synchronise, which now backs off from 100 µs to 2 ms instead of polling every 100 µs. The returned RouteConfiguration is unchanged. The HTTP API, flag names and response bodies are unchanged; only the scope of `--route-resolve-timeout` moves, below.

`--route-resolve-timeout` / `KSG_ROUTE_RESOLVE_TIMEOUT` now bounds each route-engine CALL rather than each endpoint's resolution: a key's preparation gets one budget, and each batched `router_check_tool` run gets one, shared by every key in that batch. The default (`5s`) and `0` (inherit the build deadline) are unchanged. A deployment that lowered the value to fit a single endpoint should re-check it: a batch that exceeds it marks its keys `route_engine_error`.

**Who is affected.** In-process embedders that call the istiod translation stage directly (the `Translate` signature), and operators who tuned `--route-resolve-timeout` (its scope, above). `pkg/route` is linked only by `cmd/kube-state-graph` and by embedders that opt into route resolution; a plain `pkg/kubegraph` embedder never sees the package.

**Migration.** Pass the caller's context: `tr.Translate(ctx, in)`. Rollback is a revert.

---

# BREAKING — connection-string external nodes drop URL userinfo

*Change: `redact-connection-string-userinfo`.*

**What changed.** An unresolvable `"://"` service-graph label still becomes an `external` node. Its `id` and `name` no longer carry the URL userinfo (`user:password@`, or a bare `user@`). `mongodb://app:pw@mongo.example:27017/db` is now `external/mongodb://mongo.example:27017/db`. Every other byte of the label is unchanged, and a label without userinfo is byte-identical. Labels that differ only in their credentials now share one node and one edge. The per-series Debug records of the service-graph parse carry the same stripped form.

**Who is affected.** Only a client that pinned the `id` of such a node, or of one of its edges, which are UUIDv5 over the endpoint ids. Every other node and edge is unchanged.

**Migration.** Re-read the id from a fresh body. Rollback is a revert.

---

# BREAKING — graph requests are admission-controlled and selector values are capped

*Change: `bound-request-admission`.*

**What changed.**

- At most `--max-inflight-builds` / `KSG_MAX_INFLIGHT_BUILDS` `/v1/*` requests (default **32**) run at once per replica. The next one is answered at once with `503 Service Unavailable`, `reason: "overloaded"`, `Retry-After: 1`, and issues no upstream query. Before, every request was admitted and queued on the per-store upstream slot until `--build-timeout` turned it into a 504. `/livez`, `/readyz`, `/metrics`, `/docs` and `/openapi.*` are never limited. New self-metrics: `kube_state_graph_inflight_builds`, `kube_state_graph_admission_rejected_total`.
- Each of `cluster`, `namespace`, `az` and `env` accepts at most 100 distinct values on every graph endpoint; more is `400 invalid_scope` before any query.
- A `pod=` root set is `400 invalid_scope` on `/v1/storage-graph` and `/v1/k8s-graph` when it holds more than 1600 distinct `(namespace, name)` pairs or its pairs take more than 16 chunks; an admitted set's seed is now issued as one query per pair chunk, at most 100 namespaces and 100 names each.
- `http.Server.MaxHeaderBytes` is 256 KiB (was net/http's 1 MiB default): a longer request line is `431`. At the default byte budget every request with bare roots, and every `pod=` root set in a Kubernetes-legal (≤63-byte) namespace, fits; a root set whose repeated prefix (namespace, ONTAP cluster) is far longer than any real name can exceed it.
- The `--build-timeout` deadline now also bounds projection, serialisation and encoding, so a request that finished building just inside the deadline but encoded past it is `504` instead of `200`.

**Who is affected.** A deployment that runs more than 32 concurrent graph requests per replica (it starts seeing 503s under load), a client sending more than 100 distinct values of one selector parameter, and a client relying on a request line above 256 KiB.

**Migration.** Raise `--max-inflight-builds` to the replica's real capacity, or set it to `0` to restore the unbounded behaviour; alert on `kube_state_graph_admission_rejected_total`. Clients retry a 503 after `Retry-After`. Split a request with more than 100 values of one selector parameter into several. Rollback is `KSG_MAX_INFLIGHT_BUILDS=0` for admission, a revert for the rest.

---

# BREAKING — upstream guard hardening

*Change: `harden-upstream-guard`.*

**What changed.** Response bodies are unchanged. Behaviour an operator or embedder can observe:

- **Upstream response size bound.** Every upstream response body is bounded by `--upstream-max-response-bytes` / `KSG_UPSTREAM_MAX_RESPONSE_BYTES` (default 512 MiB). A larger answer fails its query like any upstream error: a required leg fails the build with `502`, an optional leg degrades. Embedders get the same default from `promql.New`; `promql.WithMaxResponseBytes(0)` disables it.
- **Evaluation timeout sent upstream.** Every query issued under a deadline carries the Prometheus API `timeout` parameter (time left less 500 ms, whole seconds). A store that rejects the parameter would fail those queries; Prometheus and VictoriaMetrics accept it.
- **Readiness probe is `count(up)`** instead of `up`, and concurrent `/readyz` calls share one probe of each backend whose outcome is reused for up to one second.
- **Basic auth follows scheme as well as host.** A same-host `http`→`https` (or reverse) redirect no longer carries credentials.
- **Query-cache budget charges query length.** An entry costs its series plus one unit per KiB of rendered query, so a budget holds slightly fewer long-query entries than before; `kube_state_graph_query_cache_series` still reports series.
- **Embedders:** `backendsfile.ReloaderOptions` gains `Content`; without it the first reload tick re-parses and swaps once instead of trusting a second read of the file. `promql.DefaultClientFactory` takes optional `...promql.Option`.

**Restoring the previous behaviour.** `--upstream-max-response-bytes=0` removes the size bound. The others are not configurable; rollback is a revert.

---

# BREAKING — root sets are capped by value count as well as bytes

*Change: `cap-alternation-values`.*

**What changed.** Every literal alternation the builder renders from data or from request roots now holds at most 100 values (`promql.MaxAlternationValues`), in addition to the `--netapp-qos-scope-batch-bytes` byte budget. VictoriaMetrics resolves such an alternation by exact value lookup only up to 100 values; past that it evaluates the regex against every value of the label, which made a `/v1/k8s-graph` node root with 100+ pods slow. Response bodies are unchanged; only the number of upstream queries grows for large scopes.

The request-derived root caps count these chunks (16 per root kind's first read). A root set therefore admits at most about 1600 values of one kind — fewer when the byte budget binds first.

**Who is affected.** A `/v1/storage-graph` or `/v1/k8s-graph` request carrying more than about 1600 short values of one root kind (`node=`, `pod=`, `aggr=`, `svm=`, `ontap_cluster=`, `ontap_node=`, `pvc=`, `pv=`, `application=`). It was a 200 when the values fit 16 byte-chunks; it is now 400 `invalid_scope`, still before any upstream query. In-process embedders calling `promql.ChunkScope`, `ChunkScopeWithOverhead`, `ChunkQoSVolumeScope`, `ChunkHarvestPairs` or `ChunkNamePairs` directly receive more, smaller chunks for sets above 100 values, including when the budget is non-positive (previously one chunk holding everything).

**Migration.** Split such a request into several requests of at most about 1600 roots each. Embedders that need a byte-only split of `.*`-prefixed suffix tokens use the new `promql.ChunkSuffixTokenScope`. Rollback is a revert.

---

# BREAKING — application-metadata group maps are structs

**What changed.** The HTTP body is unchanged. In-process embedders that read the group-metadata maps now read struct values.

| | before | after |
|---|---|---|
| `graph.Graph` | `NamespaceOwners map[NamespaceRef]string` | `NamespaceMetadata map[NamespaceRef]NamespaceMeta` |
| `graph.Graph` | `ApplicationDeployers map[ApplicationRef]string` | `ApplicationMetadata map[ApplicationRef]ApplicationMeta` |
| `build.Topology` | `NamespaceOwners map[graph.NamespaceRef]string` | `NamespaceMetadata map[graph.NamespaceRef]graph.NamespaceMeta` |
| `build.Topology` | `ApplicationDeployers map[graph.ApplicationRef]string` | `ApplicationMetadata map[graph.ApplicationRef]graph.ApplicationMeta` |

`NamespaceMeta` is `{Owner, Group, GroupOwner, Alias string}`. `ApplicationMeta` is `{DeployedBy string, DeployedAt time.Time}`. `Owner` and `DeployedBy` carry the values the previous string maps held. A zero `DeployedAt` means the deploy time did not resolve. Nil still means the metric was unset or its vector was not read. An entry exists only when at least one field resolved.

**Operators.** An `--app-metadata-labels` / `KSG_APP_METADATA_LABELS` override that binds an existing field to one of the new default labels (`deploy_time`, `namespace_group`, `namespace_group_owner`, `namespace_alias`) fails startup. `user=namespace_alias` is rejected because that label is the default of `ns_alias`. Rebind the new field in the same list: `user=namespace_alias,ns_alias=ns_display`.

**In-process embedders.** A directly built `promql.AppMetadataSource` that binds an existing field to a new default label now fails `Validate`, including the source passed to `build.ResolvePodApplication`. Leave the new fields empty so they take their defaults, or rebind the new field the same way an operator does.

**Who is affected.** Embedders that read the previous string maps, and any deployment or embedder whose label binding collides with a new default. A metric that does not carry the new labels keeps the previous response body.

**Migration.** Read `Owner` and `DeployedBy` off the struct maps. No flag was renamed. Rollback is a revert.

---

# BREAKING — NetApp Harvest queries carry no `az` / `env` matcher

*Supersedes "NetApp Harvest queries carry the request's `az` / `env`" below.*

**What changed.** Every NetApp Harvest query — `volume_labels`, the `qos_*`
families, `qos_policy_fixed_max_throughput_*`, `aggr_*` and the controller
families, including every restricted `volume_labels` / `qos_*` / `aggr_*` /
`node_*` read — is zone-routed and carries no request matcher. `?az=` still
selects which `harvest` backends are asked. `?env=`, `?cluster=` and
`?namespace=` do not reach Harvest as matchers. A claim prefers `volume_labels`
series of its own zone and falls back to every matched series when none agree.
QoS workload series that differ only by `(az, env)` are counted once: each
workload keeps one zone's rows (the claim's own, else rows with no pair, else
the lexically-smallest pair).

**In-process embedders.** `Router.QueryLabels` with family `harvest` and an
`AZ` still routes by that zone but no longer renders an `az` matcher, so against
a catch-all `harvest` backend it returns every zone's rows. The restricted
renderers (`RenderVolumeLabels*`, `RenderQoSVolumeScoped`, the Harvest pair
renderers) keep their `(keys, sel)` signatures and render no request matcher.
Filter the returned rows on `az` / `env` in the caller if one zone is needed.

**Who is affected.** A catch-all or multi-environment `harvest` store. It now
answers every Harvest query with all of its rows, so a filer labelled with
another `(az, env)` can join a claim of the requested zone when no series of
the claim's own zone exists. An estate whose Harvest labels agree with
kube-state-metrics produces the same bodies as before.

**Migration.** Operators who relied on the matcher to keep a shared store from
answering with another environment's filers give that environment its own
`harvest` backend with `zones`. No flag and no persisted state. Rollback is a
revert.

---

# BREAKING — a storage-graph request carries exactly one root kind

`GET /v1/storage-graph` no longer serves the whole selected estate and no
longer combines root kinds.

- A request with no root is **400 `missing_root`**. A bare `?aggr=` (every
  value empty) is the same.
- Two or more root kinds — `aggr=` with `pod=`, or `ontap_cluster=` beside
  `aggr=` / `svm=` — are **400 `invalid_scope`**, and the message names the
  parameters. `ontap_cluster=` is its own root (every controller, aggregate
  and SVM of that filer). A bare `aggr=` or `svm=` matches that name on every
  filer of the zone.
- `node=` names a **Kubernetes node only**. An ONTAP controller is
  `ontap_node=`. A client that still sends a controller name as `node=`
  receives an **empty 200**.
- `graph.StorageRoots` is one kind plus its values (`Pods` as `PodRef` when
  the kind is `pod`). `kubegraph.Engine.BuildStorage` /
  `BuildStorageFromValues` and `build.Builder.BuildStorage` take that shape.
  `graph.NewStorageScope` is `(clusters, namespaces, kind, values)`.

`cluster=` and `namespace=` stay optional filters and combine with any one
root kind. `az` and `env` stay required, and are checked before the root
(they became repeatable afterwards — see "`/v1/storage-graph` accepts several
zones and qualified `aggr=` / `svm=` roots" below).

---

# BREAKING — the volume comparison is suffix-only

The claim-to-FlexVol join always requires the Harvest `volume` value to end
with the derived token, on both `GET /v1/graph` and `GET /v1/storage-graph`.
`exact`, `contains` and `regex` are gone. The flag `--netapp-volume-match-mode`
and the variable `KSG_NETAPP_VOLUME_MATCH_MODE` are deleted: passing the flag
fails startup as an unknown flag, and the variable is not read. The rewrite
rules (`--netapp-volume-key-rewrite`) stay.

No known deployment set a comparison other than the default suffix. Migration
for a deployment that did:

- **exact** — no body change. A FlexVol named exactly the token also ends with
  it, including a backend whose storage prefix is empty.
- **contains** — a clone or snapshot whose name extends past the token
  (`trident_pvc_x_clone`) no longer attributes its aggregate or its I/O to the
  claim. That rejection is the point of the suffix comparison.
- **regex** — express the naming through `--netapp-volume-key-rewrite` so the
  derived token is a suffix of the FlexVol name, or the claim stops joining.

`build.VolumeMatchMode` and its constants are removed, and
`build.NewVolumeKeyRewriter` no longer takes a comparison argument. An
embedder passes the rewrite rules alone.

---

# BREAKING changes — harden the topology read against upstream series limits

A `/v1/storage-graph` build no longer reads what its body cannot carry, and it
reads pods by reference. `/v1/graph` bodies are unchanged; one of their legs
now degrades instead of failing the build.


## Upstream queries are limited, cached and end-aligned by default

*upstream-backend-routing — Per-backend-store concurrency limit; Embedded engine enables limit, cache and alignment by default. upstream-query-cache (new). graph-api — Time-window passthrough; Deterministic response body. storage-graph-api — Storage-graph end-time alignment.*

**What changed.** Three load controls are on by default, for the server and
for an embedder of `pkg/kubegraph` / `pkg/promql` alike:

- **End alignment** (`--end-align=30s`). `/v1/graph` and `/v1/storage-graph`
  floor `end` to a 30-second grid (Unix-epoch anchored) and shift `start` by
  the same amount, so the window LENGTH is unchanged. Upstream PromQL is no
  longer evaluated at the caller's exact `end`: a body may describe data up to
  one grid step older than requested. Validation still runs on the caller's
  values, so no request newly fails.
- **Query-result cache** (`--query-cache-max-series=100000`,
  `--query-cache-ttl=60s`). An identical upstream query at the same instant is
  answered in process for up to the TTL. Bodies are byte-identical to an
  uncached build over the same upstream data; data written for an
  already-queried instant after the first read is not seen until the entry
  expires.
- **Per-store concurrency limit** (`--upstream-max-concurrency=32`). Excess
  queries queue in the server instead of overflowing VictoriaMetrics' own
  search queue. An overloaded upstream now surfaces as `504 timeout` more
  often and as `502 upstream` (a VictoriaMetrics `429`, or `503` before 2024) less often.

**Restoring the previous behaviour.** Operators:
`--end-align=0 --query-cache-max-series=0 --upstream-max-concurrency=0`
(or `KSG_END_ALIGN=0`, `KSG_QUERY_CACHE_MAX_SERIES=0`,
`KSG_UPSTREAM_MAX_CONCURRENCY=0`). Embedders:
`promql.NewRouter(t, m, f, promql.WithMaxConcurrency(0), promql.WithQueryCache(0, 0))`
and `kubegraph.Options{EndAlign: -1}` — plus `MaxConcurrency: -1,
QueryCacheMaxSeries: -1` when handing `kubegraph.New` a plain `Querier`.
`pkg/build.New` is unchanged and unguarded.
## `/v1/storage-graph` reads a rooted filer's claims through the volume hub

*storage-graph-api — Storage-side roots read the claim chain through the volume hub; Storage-side roots narrow the Harvest topology read per component; Storage build reads only what it draws. cluster-topology-source — Topology series consumed. netapp-storage-graph — Harvest legs under request-scoped selectors. alert-overlay — Label-set matching to graph nodes.*

**What changed.** A `/v1/storage-graph` request carrying an `ontap_cluster=`,
`aggr=` or `svm=` root — a storage-EXCLUSIVE root — is now read in **hub
mode**: the build reads the claim chain FROM the rooted `volume_labels` rows
instead of scanning the zone. Every suffix of a FlexVol name that starts with
`pvc_` (at the start of the name or after a `_`) yields a candidate PV name
(`trident_pvc_ab12_cd34` → `pvc-ab12-cd34`); `kube_persistentvolumeclaim_info`
is read restricted to those names, and the claim-binding family,
`kube_persistentvolumeclaim_annotations` and the two kubelet volume-stats
families restricted to the claims that read returned. The pod, Kubernetes-node
and controller reads follow from there as before. Which aggregate, SVM and
controller a claim lands on is still decided by the configured forward
derivation alone. The storage seed reads from the same backends, under the same `az` /
`env` / `cluster` / `namespace` matchers, as every other storage request: a
filer shared across zones is drawn with the requested zone's claims only, and
the body describes one zone and environment, as before.

Three things a client can see:

- **An alert attaches only to a node of its own zone.** A Kubernetes object's
  zone is its cluster identity's; a NetApp aggregate's or controller's is the
  `az` / `env` its Harvest series carry. An alert whose `az` / `env` disagrees
  with a known zone no longer attaches (it used to), and a no-`cluster` alert
  on a pod whose name another zone reuses now resolves by zone instead of being
  dropped as ambiguous. Applies on every endpoint; an unknown zone on either
  side matches as before.
- **Statically provisioned PVs are not reached from a storage root.** A claim
  bound to a PV whose name embeds no `pvc_` (a static PV, a provisioner with a
  custom volume-name prefix or a Trident `nameTemplate`) draws no path in a
  storage-graph body, even though the forward join would match it. `/v1/graph`,
  rootless storage requests and requests rooted only at `pod=`, `pvc=`, `pv=`,
  `application=` or `node=` still join it — `pv=` / `pvc=` is the way to root
  at such a claim. Size it with
  `count(kube_persistentvolumeclaim_info{volumename!~"pvc-.+", volumename!=""})`.
- **`svm=` restricts the Harvest read, and `node=` no longer disables it.**
  Phase 1 of the `volume_labels` read gains an `{svm=~…}` query group
  (AND-ed with `ontap_cluster=`), unioned with the aggregate group, followed by
  an owner-completion read that re-reads whole every aggregate an SVM touched,
  so the owning-controller vote is unchanged. A `node=` root beside a
  storage-exclusive root composes like `pod=`. A request whose only storage-side
  root is `node=` reads exactly as before. Bodies are byte-identical.

Operators may also notice: a hub build's critical path is one round-trip longer
(six, against five for the restricted read before it), while its Kubernetes
reads shrink from zone-wide to claim-proportional; a new aggregated warning
`storage_root_claim_miss` (`reason` = `no_pv_candidate` / `no_claim`) reports
a hub that found no claim; and a claim scope too large for sixteen chunks is
read once unrestricted and filtered in the reader, with the same body. Every
hub read fails the build on a query error, like every other storage leg.

**Migration.** A deployment whose FlexVol names do not embed the PV name
(`storage_root_claim_miss` with `reason="no_pv_candidate"`) gets no path from a
storage root; root at the workload side instead. Rollback is a revert — there is
no flag and no persisted state.

### In-process embedders

`promql.ClaimScopedQueries`, `promql.VolumeNameLabel`, `promql.ClaimLabel`,
`promql.RenderVolumeLabelsSVMRooted`, `promql.RenderVolumeLabelsOwnerCompletion`
and `promql.OwnerCompletionClusterCost` are new; `promql.RenderScoped` now
accepts the five claim-keyed families. The Harvest renderer signatures change
with the entry below.

## NetApp Harvest queries carry the request's `az` / `env`

*netapp-storage-graph — Harvest legs carry the request zone and environment (replaces Harvest legs under request-scoped selectors). cluster-topology-source — Request-scoped upstream selectors; Backend routing composes with request-scoped selectors.*

**What changed.** Every NetApp Harvest query — `volume_labels`, the `qos_*`
families, `qos_policy_fixed_max_throughput_*`, `aggr_*` and the controller
families, including every restricted `volume_labels` / `qos_*` read — now
carries the request's `az` and `env` matchers, exactly as a kube-state-metrics
query does. Before, `?az=` only picked which `harvest` backend was asked and
`?env=` did not reach Harvest at all, so a catch-all `harvest` backend or a
store holding several environments answered with other zones' and
environments' filers. `cluster` and `namespace` still never reach Harvest.

**Who is affected.** A deployment whose Harvest series do not carry the
configured `az` / `env` labels: its NetApp side is now empty under every
filtered request, and `/v1/storage-graph` is always filtered. Nothing errors
and no warning fires — an empty Harvest read is also what a deployment without
NetApp storage returns. Unfiltered `/v1/graph` requests are unchanged.

**Migration.** Stamp the labels on every Harvest series (Harvest's per-poller
`labels`, or the collector that ships the series), using the same label names
as kube-state-metrics (`--az-label` / `--env-label`). Find unlabelled series
with `count by (__name__) ({__name__=~"volume_labels|aggr_.*|node_.*|qos_.*", az=""})`.
For in-process embedders, `promql.RenderVolumeLabelsRooted`,
`RenderVolumeLabelsTokenScoped` and `RenderQoSVolumeScoped` take `(keys, sel)`
after the window, and `promql.RequestMatcherCost` is new.

## `/v1/storage-graph` fails on any upstream query error

*storage-graph-api — Storage build fails closed on upstream query errors; Storage build reads only what the body draws; Application roots recover their pods before the pod read; Storage-side roots restrict the Harvest topology read. cluster-topology-source — Topology series consumed.*

**What changed.** A `/v1/storage-graph` build used to degrade on a query error
of any NetApp Harvest family, either kubelet volume-stats family,
`kube_replicaset_annotations` or `kube_job_annotations`: the error was logged,
the family read as empty, and the request returned 200 with a smaller body — a
rooted filer with no path through it, or paths with no I/O. It now fails: the
response is HTTP 502 with `reason: "upstream"` and
`message: "upstream query failed: <family>"`. `ALERTS` is the one family that
still degrades. An empty vector (a family not exported, an annotation not
allowlisted) is not an error and still returns 200.

`/v1/graph` keeps every error class. Its 502 `message` now also names the
failed family; `reason` and status are unchanged, and the message still never
carries an upstream URL, host or address.

**Migration.** Frontends that treated a storage 200 with no flow as "no
traffic" should surface the 502 message instead. Operators who relied on the
storage view surviving a Harvest or kubelet store outage lose that: the view
now reports the outage.

## Non-breaking: `/v1/storage-graph` accepts `pvc=` and `pv=` roots

*storage-graph-api — One root kind per request; Every root kind is tracked from its own tier to its claims; Roots are always materialised when the upstream knows them; Flow weights on every tier; Storage-reachability projection.*

Not a compatibility break on the wire. `pvc=<namespace>/<claim>` roots a
PersistentVolumeClaim in every cluster of the selected estate, and `pv=<name>`
roots the claim(s) bound to a PersistentVolume by its bare name, matched on the
`volumename` of `kube_persistentvolumeclaim_info`. Both are repeatable, count as
one root kind (a request mixing them with another kind is the existing 400
`invalid_scope`, the message naming the parameters in the order `… pod, pvc,
pv, application`), and a malformed `pvc` — anything but exactly one `/` between
two non-empty segments — is 400 `invalid_scope`. A request that sends neither
issues the same queries and returns a byte-identical body.

- **Static PVs are reachable.** The seed reads `kube_persistentvolumeclaim_info`
  directly instead of deriving PV candidates from a FlexVol name, so a claim
  bound to a statically provisioned PV is found; whether it lands on a FlexVol
  is still decided by the forward join, exactly as on `/v1/graph`.
- **An unmounted root claim keeps its storage-side path.** Every other root kind
  drops a claim no pod mounts. A claim that is itself a `pvc=` / `pv=` root
  keeps `node-aggr → aggr-svm → svm-pvc` and ends at the claim: its whole
  measurement is summed onto its `svm-pvc` edge and every hop above it, with no
  `pvc-pod` edge below. An unmounted claim that is not a root stays dropped.
- **The seed is one read.** It is the
  `kube_persistentvolumeclaim_info` read itself, one query per namespace for
  `pvc=`; a root set past sixteen queries is 400 `invalid_scope` before any
  query. See [upstream-metrics.md](upstream-metrics.md) for the fan-out.

### In-process embedders

`graph.StorageRootKinds` gains `pvc` and `pv`; `graph.ClaimRef` and
`graph.StorageRoots.Claims` are new (`pv` values ride in `Names`). Code that
switches exhaustively on `StorageRootKind` must handle both.
`promql.RenderPodsInNamespace` is **replaced** by
`promql.RenderNamesInNamespace(q, window, keys, sel, namespace, label, names)`;
pass `promql.PodLabel` for the pod-keyed families it accepted before.
`graph.StorageRoots.HasName` and `HasPod` are **removed**: nothing in the engine
called them. Test membership directly on the fields, for example
`slices.Contains(roots.Pods, ref)`. `build.Topology` and the rendered queries of
every existing request are unchanged.

## `/v1/storage-graph` accepts several zones and qualified `aggr=` / `svm=` roots

*storage-graph-api — Storage-flow graph endpoint; One root kind per request; Every root kind is tracked from its own tier to its claims; Roots are always materialised when the upstream knows them; Storage build reads every family by reference. netapp-storage-graph — PVC-to-NetApp-aggregate edge join; Harvest legs carry the request zone and environment.*

Additive on the wire, with one narrow body change on the shared join.

- **`az` and `env` are repeatable.** Both stay required (`missing_az` /
  `missing_env` are unchanged, and are still checked after the window and before
  the root). A request that repeated either used to be **400 `invalid_scope`**
  (`… must be single-valued`); it is now accepted. The selected zones are the
  Cartesian product of the two value sets, and a combination the estate does not
  hold contributes nothing. Values are pushed upstream as on `/v1/graph` — sorted
  and de-duplicated, a single value as `key="v"`, several as one anchored
  `key=~"a|b"` — on every kube-state-metrics, kubelet, Harvest and `ALERTS`
  query, and the `az` set selects the zone-routed backends. A request carrying
  one value of each issues the same queries and returns a byte-identical body.
- **The body is the union of its zones.** For a fixed root, filters and window,
  the body of a multi-zone request equals the union of the single-zone bodies:
  no node merges across zones, no flow weight sums claims of different zones,
  and `clusters` lists every identity. The operator guarantees ONTAP cluster and
  controller names are unique across the estate
  ([netapp-harvest-preconditions.md](netapp-harvest-preconditions.md)); a
  cluster name reused in two zones stays two clusters.
- **`aggr=` and `svm=` accept `<ontap_cluster>/<name>`.** The qualified form
  roots exactly one filer's component; the bare form still roots that name on
  every filer of the selected zones. The two mix within the one root kind, and a
  bare value subsumes a qualified one of its name. A value containing `/` used
  to be an ordinary bare name that matched nothing (a 200 with an empty body);
  it is now the qualified form, and one that does not split into two non-empty
  segments (`ontap-prod/`, `/aggr1`, `a/b/c`) is **400 `invalid_scope`**. A
  qualified set is read one `volume_labels` query per ONTAP cluster, so a root
  set spanning more ONTAP clusters than the chunk cap (sixteen queries in
  total, bare groups included) is 400 `invalid_scope` before any query.
- **A claim's `volume_labels` candidates were confined to its own zone.**
  Superseded by "NetApp Harvest queries carry no `az` / `env` matcher" above:
  the claim now prefers series of its own zone and falls back to every match
  when none agree. At the time of this entry the candidates were restricted to
  series whose `az` / `env` agree with the claim's (an unknown zone on either
  side never excludes). That preference is what makes the union hold for a
  claim that has a series of its own zone, and it is part of the SHARED join,
  so it applies to every build path.
  **Body change:** an estate in which the same FlexVol token — a clone, or a
  hand-chosen naming scheme — appears on filers of two zones used to attach a
  claim to the lexically-smallest `(ontap_cluster, aggr)` across both; it now
  attaches to the smallest within its own zone. An unfiltered `/v1/graph`
  changes only in such an estate. UUID-derived Trident volume names do not
  collide, and a Harvest series carrying no `az` / `env` still competes for
  every claim, exactly as before.

### In-process embedders

`graph.ONTAPRef` and `graph.StorageRoots.Qualified` are new; `StorageRoots.Names`
holds the bare `aggr` / `svm` values only, and `StorageRoots.Any()` counts both.
`graph.NewStorageScope` returns an error for a malformed qualified value.
`kubegraph.ParseStorageValues` returns the full sorted `az` / `env` value sets in
`StorageRequest.Selector`. Code that reads `StorageRoots.Names` for an `aggr` /
`svm` root must also read `Qualified`. `pkg/build`'s exported surface is
unchanged.

## Non-breaking: `/v1/storage-graph` accepts an `application=` root

*storage-graph-api — Root selectors from either end of the flow; Roots are always materialised when the upstream knows them; Storage-reachability projection; Storage build reads only what it draws; Pod-only roots narrow the upstream read; Deterministic storage-graph body. cluster-topology-source — Application-rooted recovery reads of the owner and annotation families.*

Not a compatibility break on the wire. `application=<argo-app>` is an optional,
repeatable workload root. A value is the ArgoCD Application name exactly as
`data.application` carries it (the controller's instance label, or the
tracking-id segment before the first `:`).
A path is retained when its pod or its claim carries that Application. Every
loaded pod that resolves it is materialised, including a pod that mounts no
claim; a claim is never materialised on its own. A request that does not send
`application=` issues the same queries and returns a byte-identical body.

The build recovers those pods before it reads them: controller-annotation
families restricted by tracking-id prefix, then `kube_replicaset_owner` /
`kube_job_owner`, then `kube_pod_owner`. The recovery only supplies pod names.
Under an application root the claim-binding half of the pod scope narrows to
related claims, and `application=` suppresses the pod-only namespace derivation.

### In-process embedders

`graph.NewStorageScope` gains an `applications []string` parameter.
`graph.StorageRoots` gains `Applications map[string]struct{}`. Pass `nil` for
a request with no application root. `ParseStorageValues` fills the field from
`application=`.

## Non-breaking: a storage-rooted request restricts the `volume_labels` read

*storage-graph-api — Storage-side roots narrow the Harvest topology read*

Not a compatibility break: every `/v1/storage-graph` body is byte-identical to
today's for an estate whose aggregates and controllers are each named by their
own Harvest gauge families (the stock `aggr_*` and `node_*` templates). What
changes is one upstream query.

Previously `volume_labels` — the largest leg in a NetApp estate, and the one leg
no request parameter narrowed — was read for the WHOLE filer on every request,
including a request that named a single aggregate. It is now read restricted to
the rooted components when the request carries `ontap_cluster=` and/or `aggr=`
and carries no `svm=` and no `node=`: phase 1 issues
`volume_labels{cluster=…,aggr=…}` (the two matchers AND-combined), and phase 2
re-reads it for the derived tokens of exactly the claims phase 1 matched, so each
claim's aggregate and SVM are still picked over its whole candidate set. Nothing
inverts a FlexVol name back to a PV name; phase 2 renders the derivation the join
already computes, forward.

What operators may notice:

- A rooted build issues one more sequential Harvest hop (phase 2), and — when a
  claim matched — more `volume_labels` queries under the one family name. The
  per-family series-count histogram and the `raw_series_counts` Debug log for
  `volume_labels` now track the rooted components rather than the filer.
- **`netapp_volume_join_miss` counts differently on a storage-rooted request.**
  There it counts only claims that matched at least one volume-label series, so
  a FlexGroup still reports while a claim off the rooted components does not. A
  derivation that fits no claim at all therefore reports nothing on a rooted
  request — alert on it from an unrooted one.
- **The restriction is capped and falls back.** `ontap_cluster=` and `aggr=` are
  repeatable and nothing bounds how many values a request may carry, so a
  restriction that would take more than sixteen queries is not applied: the leg
  reads unrestricted, logs `storage roots did not yield a bounded volume-label
  restriction`, and returns the same body.
- `--netapp-qos-scope-batch-bytes` now also bounds the rooted read's
  alternations, and phase 1 charges its repeated matcher at rendered length.
- An `svm=` or `node=` root and `/v1/graph` read `volume_labels` exactly as
  before this restriction.

One body-changing corner is documented, not hidden: an aggregate or controller
named by `volume_labels` alone — no `aggr_*` / `node_*` series — outside the
rooted components is not materialised by a restricted read, which can change
whether an alert without a `cluster` label matches a unique entity. The stock
Harvest templates name every one.

## Non-breaking: storage build reads Kubernetes nodes and controllers by reference

*storage-graph-api — Storage build reads only what it draws*

Not a compatibility break: every `/v1/storage-graph` body is byte-identical to
today's. What changes is which upstream queries the build issues and how they
are shaped.

Previously the four `kube_node_*` families and the eight controller-owner /
controller-annotation families (`kube_replicaset_owner`,
`kube_replicaset_annotations`, `kube_job_owner`, `kube_job_annotations`,
`kube_deployment_annotations`, `kube_statefulset_annotations`,
`kube_daemonset_annotations`, `kube_cronjob_annotations`) were read
UNRESTRICTED — across the whole estate — even though the storage body only
ever consults them for the Kubernetes nodes and controllers the pods it draws
actually name. Four of the eight accumulate one series per RETAINED object
rather than per LIVE one (`kube_replicaset_owner`, `kube_replicaset_annotations`
by ReplicaSet history, `kube_job_owner`, `kube_job_annotations` by Job
history), so a CronJob-heavy estate could exceed an upstream series limit on
`kube_job_owner` — a REQUIRED leg — regardless of the request window.

All twelve now read BY REFERENCE, in three waves gated on the pod wave: nodes
restricted to the Kubernetes nodes the loaded pods are scheduled on plus the
request's `node=` roots, and controllers restricted (in two stages, since a
Deployment or CronJob name is only known one hop after ReplicaSet / Job) to
the owner names those pods' resolved owners carry. `RawSeriesCount` for these
twelve families now counts only the series a build's OWN scope matched, and is
absent (never `0`) when that build's scope for the family was empty —
operators reading the per-family series-count histogram or the `raw_series_counts`
Debug log should expect these twelve to track the loaded pod count, not the
estate size. A `node=` root now reaches the build as an input to the node
wave, alongside the `pod=` root the pod wave already used.

## `kube_pod_container_info` no longer fails the build

*cluster-topology-source — Topology series consumed*

A query error on `kube_pod_container_info` — typically VictoriaMetrics'
`the number of matching timeseries exceeds …; either narrow down the search or
increase -search.maxUniqueTimeseries` — used to fail every build with a mapped
HTTP 5xx. It now logs `optional topology query failed` and returns **200** with
`data.containers` absent on every pod. Nothing else in the body moves. Caller
cancellation (build timeout, client disconnect) still fails the request.

The family's cardinality multiplies with the live object count — one series per
container per image variant, and, read over the whole window, one per pod that
existed at any instant of it — so it is the leg a memory-derived series limit
rejects first. If you alert on `/v1/graph` 5xx for it, alert instead on
`kube_state_graph_upstream_query_failures_total{query="kube_pod_container_info"}`.

## `/v1/storage-graph` pods carry no `data.containers`

*storage-graph-api — Attributes and compound groups carry over; Storage build
reads only what it draws*

The storage build never issues `kube_pod_container_info`, so a storage-graph pod
node has no `containers` field. Every other attribute and every compound group
is unchanged, and the Sankey reads none of it. Read containers from `/v1/graph`.

The storage build also no longer issues `kube_service_info`,
`kube_endpointslice_endpoints`, `kube_endpointslice_labels` or
`kube_service_annotations`, and reads `kube_pod_info` / `kube_pod_owner` only
for the pods a claim binding names plus the request's `pod=` roots — no query
at all when that set is empty. Those change the queries, not the body. A
failed pod chunk fails the build, as an unscoped `kube_pod_info` error does.

## Pod-only roots narrow the upstream read

*storage-graph-api — Pod-only roots narrow the upstream read*

A `/v1/storage-graph` request whose roots are all `pod=<ns>/<name>` and that
carries no `namespace` now renders the roots' namespaces as a `namespace`
matcher on every namespaced kube-state-metrics, kubelet and `ALERTS` query. The
body is identical; the queries — and anything inspecting them, such as upstream
query logs or recording tests — differ. An explicit `namespace` always wins, and
any storage-side or `node` root suppresses the derivation.

## In-process embedder (`pkg/`) signature changes

| Before | After |
|---|---|
| `build.Builder.BuildStorage(ctx, window, end, sel)` | `build.Builder.BuildStorage(ctx, window, end, sel, roots graph.StorageRoots)` |
| `kubegraph.Engine.BuildStorage(ctx, window, end, sel)` | `kubegraph.Engine.BuildStorage(ctx, window, end, sel, roots graph.StorageRoots)` |

A pod root that mounts no claim is drawable only if the build reads its pod, so
the roots must reach the build; a compile error is the honest failure, where a
roots-less sibling would silently drop every claimless root. Pass
`graph.StorageRoots{}` for a request with no roots, and pass the SAME roots you
hand `graph.ProjectStorage`. `kubegraph.Engine.BuildStorageFromValues`,
`kubegraph.ParseStorageValues` and every `/v1/graph` signature are unchanged.

## New self-metric (additive)

*graph-api — Self-metrics endpoint*

`kube_state_graph_upstream_query_result_series{query}` — a histogram of the
series each successful upstream query returned (buckets 1024 … 1048576; no
`backend` label). An embedder's `promql.Metrics` opts in through the optional
`promql.SeriesMetrics` upgrade; an implementation without it is unaffected.

## `RawSeriesCount` (debug log only)

`Topology.RawSeriesCount` now carries a key only for a family the build issued.
A family the storage plan skips, and a second-wave family whose scope came out
empty — the QoS workload legs with no matched FlexVol, the storage pod legs
with no binding and no root — are absent rather than `0`.

# BREAKING changes — remove the edge-type catalogue and the `edge_type` filter

A declared v1 break. No compatibility shim, no redirect, no deprecation window.

## Removed endpoint

`GET /v1/edge-types` is gone. A client still calling the route receives `404`
with the standard error body (`{"apiVersion":"v1","error":{"reason":"not_found",…}}`)
and no `Cache-Control` header — the same shape the removed `GET /v1/clusters`
returns. The route no longer appears in the served OpenAPI document, and no
`GET /v1/edge-types` server span is emitted.

The catalogue existed to populate and validate the `edge_type` filter below.
With that filter withdrawn it described nothing a caller could act on: the set
of edge types a body can carry is fixed by the API contract —
`pod-mounts-pvc`, `pod-calls-pod`, `pod-calls-service`, `service-selects-pod`,
`pod-to-node`, `pvc-to-netapp-aggr` on `/v1/graph`, and `storage-flow` on
`/v1/storage-graph` — and every edge already carries its own `data.type`.

## Withdrawn `/v1/graph` parameter

`edge_type` is withdrawn. Like `name`, `root`, `depth` and `direction` before
it, it is now an unknown parameter: **ignored without error**, and its VALUE is
never inspected. Two consequences are invisible in the response shape, so check
callers rather than status codes:

- `?edge_type=pod-calls-pod` returns the **full** projection. The parameter was
  a projection-level gate over the edge list only — node admission never
  consulted it — so a filtered request already returned every node of the
  default view with the edges that justified them stripped out. It now returns
  those edges too, and the body is byte-identical to the same request without
  the parameter.
- `?edge_type=pod-calls-pods` (any unregistered value) is now `200`, not the
  `400 invalid_scope` the registry-backed validation produced.

**Replacement:** filter client-side on each edge's `data.type`, which every
edge has always carried. A consumer doing so keeps the infrastructure nodes it
drops edges for, which is the thing the server-side filter could not express.

The `/v1/graph` request surface is now exactly `start`, `end`, `cluster`,
`namespace`, `az`, `env`, `prune`. `/v1/storage-graph` is unchanged: it already
ignored `edge_type`.

## In-process embedder (`pkg/`) signature changes

In-process embedders must update call sites — a silently-ignored argument would
reproduce in Go the inert control this removal exists to prevent:

| Before | After |
|---|---|
| `graph.NewScope(clusters, namespaces, edgeTypes, inventory) (Scope, error)` | `graph.NewScope(clusters, namespaces, inventory) Scope` |
| `graph.Scope{Clusters, Namespaces, EdgeTypes, Inventory}` | `graph.Scope{Clusters, Namespaces, Inventory}` |
| `graph.ValidEdgeType(t)` | removed |

`NewScope` no longer returns an error: edge-type validation was its only
failure mode, and every remaining dimension is an opaque string set the request
parser has already validated. `kubegraph.ParseValues`,
`kubegraph.Engine.BuildFromValues` and every other `pkg/` signature are
unchanged, so an embedder that goes through the facade needs no edit.

**Retained:** `graph.EdgeTypes` and `graph.EdgeTypeDefinition`. The registry is
the builder's single in-code declaration of each edge type — its
`may_cross_cluster` bit buckets the cross-cluster edge count, and the
`pod-service-graph` specification pins the `pod-calls-service` declaration. It
is no longer serialised to any HTTP response.

## Self-metrics

`kube_state_graph_http_requests_total{path="/v1/edge-types"}` and the matching
duration series stop being produced; a request to the old path counts under
`path="<unmatched>"` like any 404. This is a label VALUE disappearing, not a
metric or label contract change — but a dashboard or alert keyed on that path
goes stale.

## NOT changed

No node type, edge type, `labels` key, `data.*` attribute, edge id, or
`/v1/graph` body for any request that did not send `edge_type`. The
connectivity prune, `prune`, the edge retention and partner re-add rules, and
the cluster / namespace projection are untouched. Every golden fixture is
byte-identical.

# BREAKING changes — replace StorageClass nodes with NetApp nodes

This release is a declared v1 break. There is no compatibility shim.

## Removed from `/v1/graph` and `/v1/edge-types`

- Node type `storageclass` (ids `<cluster>/storageclass/<name>`).
- Edge type `pvc-to-storageclass`.
- Attributes `data.provisioner` / `data.parameters` that lived on StorageClass nodes.

The claim's StorageClass **name** survives as the PVC's own `data.storageclass`
(omitempty). Physical backend identity is the `pvc-to-netapp-aggr` edge to a
`netapp-aggr` node nested under a `netapp-node`.

## Removed configuration

`--metric-prefix` / `KSG_METRIC_PREFIX` / `kubegraph.Options.MetricPrefix` /
`build.Options.MetricPrefix` are gone. Every kube-state-metrics-shaped series
is queried at its bare name.

A deployment whose KSM series **are** published under an organisational prefix
will silently return an empty graph after upgrade. Re-publish those series at
their bare `kube_*` names (drop the prefixing relabel/fork) **before**
upgrading. Embedders must drop `Options.MetricPrefix` in
the same version bump.

## `data.metrics.rate` is schema-optional

The wire `metrics` object is now a union of the RED family (`rate`,
`error_rate`, `p90_server_ms`) and the I/O family (`read_ops`, `write_ops`,
`read_latency_us`, `write_latency_us`, `read_bytes_per_sec`,
`write_bytes_per_sec`, plus the declared QoS ceiling `max_iops` and
`max_bytes_per_sec`). At the OpenAPI schema level every field
is optional. RED behaviour is unchanged: a RED-family object always carries a
positive `rate`.

An absent ceiling field means the volume has **no declared ceiling** — it is
never emitted as `0` or an "unlimited" sentinel — and neither ceiling field can
appear without at least one measurement field.

## Removed upstream queries

`kube_storageclass_info`, `kube_tridentvolume_info`, and
`kube_tridentbackend_info` are no longer read. The KSM custom-resource-state
config that exported the Trident CRs is now removable. PVC `labels.svm` is
re-sourced from the Harvest `volume_labels` series (see
`docs/netapp-harvest-preconditions.md`).

## New upstream requirements — NetApp Harvest

The storage join reads three Harvest families. It reads them at their **stock**
labels — see "The Harvest `volume_name` relabel is no longer read" below:

| Series | Hop | Effect if missing |
|---|---|---|
| `volume_labels` | A — topology | No `netapp-aggr` / `netapp-node` nodes, no `pvc-to-netapp-aggr` edges, no PVC `svm` |
| `qos_{read,write}_{ops,latency,data}` | B — I/O | Edge is still emitted, carrying no `metrics` key |
| `qos_policy_fixed_max_throughput_{iops,mbps}` | C — ceiling | No `max_iops` / `max_bytes_per_sec` |

Required Harvest templates: volume instance labels, QoS workload, QoS fixed
policy. The QoS legs carry the `volume` scope and no `lun` matcher: a LUN
workload, which carries its FlexVol's `volume`, is fetched (on a SAN backend it
is the only series naming the QoS policy) and discarded by the reader before any
I/O sum, so it is never added to the volume's own traffic.

Two aggregated coverage warnings replace the single one:
`netapp_volume_join_miss` (hop A) and `netapp_qos_join_miss` (hop B), each gated
on its own family having been read.

---

# BREAKING — the Harvest `volume_name` relabel is no longer read

The PVC → ONTAP aggregate join no longer reads `volume_name`, a label stock
Harvest does not emit and that every deployment had to synthesise with a
Prometheus relabel rule. Both the volume-object family and the six QoS workload
families are now read at their **stock `volume` label** (the ONTAP FlexVol
name), and the bridge to Kubernetes is built in the backend: the PVC's bound PV
name is rewritten into a match token and matched against `volume`.

## What to do

1. Upgrade with **no configuration change**. The defaults — replace `-` with
   `_`, match as a suffix — resolve a stock Trident estate without the
   deployment declaring its `storagePrefix`.
2. Read `netapp_volume_join_miss` from the build logs. Zero means the derivation
   covers the estate.
3. If non-zero, compare `count by (volume) (volume_labels)` with a claim's
   `volumename` and set `--netapp-volume-key-rewrite` accordingly.
   [`netapp-harvest-preconditions.md`](netapp-harvest-preconditions.md) has the
   full table.
4. Once step 2 reports zero, the `volume_name` relabel rule may be deleted.
   Leaving it installed is harmless — the label is simply not read.

## Who this breaks

A deployment whose relabel rule encoded an **arbitrary** mapping — a
hand-maintained table for pre-existing volumes, say — rather than a
transformation of the PV name. Regular expressions can express a
transformation, not a lookup table. Such a deployment loses its storage chain
and must either express the mapping through the rewrite rules or accept the
miss. The loss is reported by `netapp_volume_join_miss`, never silent.

## Rollback is asymmetric

The previous version reads `volume_name`. A deployment that already deleted its
relabel rule must **restore the rule before rolling back**, or the older binary
resolves no storage chain at all.

## Other changes in the same release

- **The six `qos_*` workload families are read scoped.** They are issued after
  the volume-object family, restricted to the FlexVol names the loaded claims
  actually matched, and split across several queries when that set exceeds
  `--netapp-qos-scope-batch-bytes` (default 8192). A build whose claims matched
  nothing issues **no QoS query at all**. Each chunk degrades on its own.
- **`build.ReadTopology`'s signature changed** (embedders only): its
  `keys promql.LabelKeys` parameter is now `opts build.Options`, which carries
  `LabelKeys` alongside the new `VolumeKey` and `QoSScopeBatchBytes` fields. A
  zero `Options` behaves exactly as `promql.LabelKeys{}` did.
- **New configuration**: `--netapp-volume-key-rewrite` /
  `KSG_NETAPP_VOLUME_KEY_REWRITE`, `--netapp-qos-scope-batch-bytes` /
  `KSG_NETAPP_QOS_SCOPE_BATCH_BYTES`. An uncompilable rewrite pattern is a
  startup failure, never a silent fallback. The comparison is always a suffix;
  the flag that used to select another comparison has since been deleted (see
  the section above).
- The `/v1/edge-types` **description** of `pvc-to-netapp-aggr` now says
  derive-then-match. The edge `id`, `type`, endpoints and `data.metrics` fields
  are unchanged.
- **The hop-C ceiling triple is anchored on hop A.** Its `ontap_cluster` and
  `svm` components now come from the topology hop — the picked aggregate's
  ONTAP cluster and the SVM the `volume_labels` match resolved — instead of
  from the workload series; only `policy_group` is still read from hop B. This
  is **additive** for the resolved value: a workload series carrying a
  `policy_group` but no `svm` label of its own now resolves a ceiling where it
  previously could not, and under a cross-filer FlexVol-name collision the key
  follows the filer the edge points at. A volume in no QoS policy group still
  carries no ceiling — an incomplete key is ignored, never widened to an
  SVM-wide figure.

---

# BREAKING changes — push request filters into upstream PromQL

A second declared v1 break, shipped in the same release train. No compatibility
shim.

## Removed endpoint

`GET /v1/clusters` is gone, together with its `cluster_discovery` query and the
fixed one-hour discovery lookback. The cluster list is the `clusters` field of
any `/v1/graph` response, which now reflects the clusters present in the
PROJECTED view. A client still calling the route receives `404`.

## Withdrawn `/v1/graph` parameters

`name`, `root`, `depth`, and `direction` are withdrawn along with the bounded
BFS behind them. Like any unknown parameter they are now **ignored without
error**, so an old client receives the unanchored view instead of a 400 — check
callers that relied on anchoring rather than on the error. The `invalid_depth`
and `depth_too_large` 400 reasons no longer occur.

Replacement for the "surface one specific element" use case: `?prune=false`
(new, boolean, default `true`) turns the connectivity prune off and returns the
inventory, optionally narrowed by `cluster` / `namespace` / `az` / `env`.

## New `/v1/graph` parameters

`az` and `env` (repeatable, OR-combined) join `cluster` and `namespace` as
**selector-level** filters: they are rendered into the upstream queries as label
matchers instead of being applied over the built graph. The upstream label each
one binds to is configurable with `--az-label` / `KSG_AZ_LABEL` and
`--env-label` / `KSG_ENV_LABEL` (defaults `az` / `env`, validated as PromQL
label names, required to differ); the request parameter names never change.

**Operator precondition:** every topology family the request narrows must carry
the configured labels. A family that does not carry them vanishes under an
`az` / `env` filter, and the connectivity prune can then empty the graph. A
`selector_family_empty` Warn fires when kube-state-metrics matched but a family
a live dimension reaches returned nothing.

## Behaviour changes under a filter

- A filtered build **never synthesises a pod**. An endpoint whose pod the
  request did not load renders as `external/<label>`, so under `?cluster=` the
  cross-cluster partner is an `external` node, not a real pod — cross-cluster
  edge representation now requires BOTH clusters loaded.
- A service-graph series that touches no loaded workload contributes nothing.
- `?cluster=unknown` addresses the missing-cluster-label bucket and now renders
  `cluster=~"unknown|"` rather than `cluster=""`, so a series whose `cluster`
  label is literally `unknown` — which the parse layer buckets identically and
  the projection filter already accepted — is loaded too.
- A filtered request that matches no topology at all issues no
  `traces_service_graph_*` queries: no series could survive admission, so the
  read is skipped rather than scanning the whole estate for an empty answer.
- An empty filtered result is a `200` with `elements: []` and `clusters: []`,
  never `outside_retention` (which stays an unfiltered-build classification).

## In-process embedder (`pkg/`) signature changes

In-process embedders must update call sites:

| Before | After |
|---|---|
| `kubegraph.ParseValues(v) (start, end, scope, err)` | `kubegraph.ParseValues(v) (Request, error)` |
| `Engine.Build(ctx, window, end)` | `Engine.Build(ctx, window, end, promql.Selector{})` |
| `build.Builder.Build(ctx, window, end)` | `Build(ctx, window, end, promql.Selector{})` |
| `build.ReadTopology(ctx, q, window, end)` | `ReadTopology(ctx, q, window, end, promql.LabelKeys{}, promql.Selector{})` |
| `promql.Render(q, window)` | `Render(q, window, promql.LabelKeys{}, promql.Selector{})` |

`graph.Graph` no longer carries the `Forward` / `Reverse` adjacency maps. They
existed only for the withdrawn `?root=&depth=` traversal; every surviving
consumer scans `Edges` once, so building them was two allocations and 2×|E|
appends per request that nothing read. An embedder that needs adjacency builds
it from `Edges` itself.

`graph.Scope` is now `{Clusters, Namespaces, EdgeTypes, Inventory}`;
`graph.NewScope(clusters, namespaces, edgeTypes, inventory)` takes four
arguments. `Names`, `Root`, `Depth`, `Direction`, `MaxTraversalDepth`,
`graph.Direction` and `Scope.NameFilterActive` are removed. The zero values of
`promql.Selector` / `promql.LabelKeys` reproduce every pre-change query string
byte-for-byte, so an embedder that wants the old behaviour passes them and
changes nothing else.

# BREAKING changes — resolve pod ArgoCD Application from the controller

## Withdrawn upstream source: `argocd_tracking_id` on `kube_pod_owner`

The pod `data.application` attribute is no longer read from an
`argocd_tracking_id` label on `kube_pod_owner`. That label has no
kube-state-metrics producer — ArgoCD stamps `argocd.argoproj.io/tracking-id` on
the workload objects it applies, never on the pods a controller spawns, and
neither `--metric-labels-allowlist` nor `--metric-annotations-allowlist` can
enrich `kube_pod_owner` from another resource's annotations. A deployment that
synthesised the label (a customised exporter, or a recording rule joining
`kube_pod_labels`' `label_app_kubernetes_io_instance`) loses pod Applications
until it configures the controller-annotation families below. The label is
ignored, not rejected: the build never fails and nothing else changes.

## New upstream requirements — controller annotations

Pod `data.application` is now joined on `(cluster, namespace, owner_kind,
owner_name)` — the controller owner already resolved for `data.owner`, with the
ReplicaSet skipped to its Deployment — against one annotation family per
controller kind:

| Pod's resolved owner kind | Series | Identity label |
|---|---|---|
| `Deployment` | `kube_deployment_annotations` | `deployment` |
| `StatefulSet` | `kube_statefulset_annotations` | `statefulset` |
| `DaemonSet` | `kube_daemonset_annotations` | `daemonset` |
| `ReplicaSet` (bare) | `kube_replicaset_annotations` | `replicaset` |
| `Job` | `kube_job_annotations` | `job_name` |
| `CronJob` (via `kube_job_owner`) | `kube_cronjob_annotations` | `cronjob` |

Each family needs
`--metric-annotations-allowlist=<plural-resource>=[argocd.argoproj.io/tracking-id]`
and its collector. The flag is per-resource, so the degradation is per-family:
enable `deployments` alone and only Deployment-managed pods gain Applications.
`kube_job_owner` is added for the Job → CronJob hop — the Kubernetes CronJob
controller copies only `spec.jobTemplate.metadata` annotations onto the Jobs it
creates, so ArgoCD's tracking-id never reaches a Job. Full install-side detail,
including the widened ClusterRole and the cardinality guidance for the
ReplicaSet / Job families, is in `docs/kube-state-metrics-preconditions.md`.

The topology fan-out grows from 30 to 37 legs. `ReplicationController`, `Node`
(static / mirror pods) and CRD controllers such as argo-rollouts `Rollout` have
no kube-state-metrics annotation family and resolve no Application.

## Controller-annotation legs: tighter upstream selector, two now degrade

Two changes to the seven controller-annotation / owner legs above.

**1. Fixed selectors are pushed upstream.** `kube_job_owner` is now read as
`kube_job_owner{owner_kind="CronJob",owner_is_controller="true"}` and the six
`kube_*_annotations` families as
`kube_*_annotations{annotation_argocd_argoproj_io_tracking_id!=""}`. Both mirror
a discard the Go reader already performed, so **no graph output changes**. What
changes is the upstream contract: a series that does not match is never
fetched. An exporter that spells `owner_is_controller` differently, or one whose
tracking-id label is not exactly `annotation_argocd_argoproj_io_tracking_id`,
now yields an empty family instead of rows the reader silently dropped.
`Topology.RawSeriesCount` for those seven legs likewise counts matched
(annotated / CronJob-controlled) objects, not every object of that kind — a
`0` there no longer means "the collector is off".

**2. `kube_replicaset_annotations` and `kube_job_annotations` no longer fail the
build.** Their cardinality accumulates with history (`revisionHistoryLimit`,
Job history limits) rather than live object count, so they moved from
abort-on-error `fetch` to log-and-continue `fetchOptional` — the same semantics
the Harvest and kubelet legs already had. The other four families and
`kube_job_owner` still abort.

**This is an operator-visible outcome change.** An upstream error on those two
legs (for example `search.maxUniqueTimeseries exceeded`) previously returned a
mapped HTTP 5xx; it now returns **200** with `data.application` silently absent
for bare-ReplicaSet-owned and Job-owned pods. The absence itself is
subtractive — never a substituted value — but it still moves the graph:
affected pods reparent in the Cytoscape compound hierarchy, a sole-member
`application` group node disappears, and a PVC that inherited its Application
from such a pod re-inherits from a different mounter.

A degraded `kube_job_annotations` additionally **suppresses the Job → CronJob
hop for that build**. The hop's precondition is "this Job carries no annotation
of its own", which a family that was never read cannot establish — so following
it would attribute a directly-managed Job's pod to its CronJob's Application, a
wrong value rather than a missing one. The cost is that a genuinely
annotation-less Job under an annotated CronJob also loses `data.application`
while the leg is degraded.

If you alert on `/v1/graph` 5xx for these families, move the alert to the
self-metric
`kube_state_graph_upstream_query_failures_total{query="kube_replicaset_annotations"}`
(and `{query="kube_job_annotations"}`), which is incremented for every failed
query regardless of which fetch helper issued it, or to the
`optional topology query failed; continuing with empty vector` Warn. Caller
cancellation (build timeout / client disconnect) still fails the request.

## NOT changed

`data.owner` and the `controller` compound group are untouched: the Job → CronJob
hop is resolution-only, so a CronJob-managed pod still reports
`owner={kind:"Job", …}`. `data.application`'s wire shape, `omitempty` semantics,
`<app>:<group>/<kind>:<ns>/<name>` parse and determinism rules are unchanged, as
are the service and PVC Application sources and the PVC inheritance rule. No
node type, edge type, `labels` key, request parameter, or HTTP route changes.

---

# NOT breaking — upstream backend routing

Multi-backend query routing lets one process assemble a graph from several
Prometheus-compatible installations, selected by availability zone and by metric
family. It is recorded here because it changes how the upstream is *configured*
and adds one operational behaviour change — but **no client-visible contract
moves**. See [`upstream-backend-routing.md`](upstream-backend-routing.md) for
the full configuration reference.

## Unchanged

- **Request surface.** No new parameter, none withdrawn. `?az=` keeps its exact
  current meaning as a PromQL label matcher and *additionally* selects which
  stores are asked; the two compose, and the rendered query string for a given
  query is identical across every backend it is issued to.
- **Response body.** No node type, edge type, `labels` key, or `data.*`
  attribute changes. The determinism contract is unchanged: the fan-out merge
  is a pure function of the value sets returned, ordered by backend name, so it
  cannot depend on which store answered first.
- **Self-metric contracts.** `kube_state_graph_upstream_query_duration_seconds`
  and `kube_state_graph_upstream_query_failures_total` keep their `query`-only
  label sets. Per-backend detail lives on three NEW metrics —
  `kube_state_graph_upstream_backends`,
  `kube_state_graph_backend_config_reload_total{result}`, and
  `kube_state_graph_backend_query_failures_total{backend}`.
- **`--prom-url` and `KSG_PROM_USERNAME` / `KSG_PROM_PASSWORD`.** Retained. With
  no routing file configured, an implicit backend named `default` at
  `--prom-url` serves every family with no zones, carrying the global
  credentials.
- **Embedding API.** No exported signature in `pkg/promql`, `pkg/build`, or
  `pkg/kubegraph` changed. Routing is an OPTIONAL upgrade interface
  (`promql.QuerierSource`) that `build.New` type-asserts, so a consumer passing
  a plain `promql.Querier` — a `*promql.Client`, a mock, an embedder's own
  implementation — behaves exactly as before.

## What a deployment that configures nothing gets

Byte-identical output. Every existing unit, component, golden, and integration
test runs through the router in its degenerate single-backend configuration —
the compatibility mode is a one-entry routing table, not a separate code path,
precisely so that the claim is exercised rather than asserted.

## The one operational behaviour change

**A single unreachable backend now fails builds that a one-backend deployment
would have served.** When a query is fanned out and any backend errors, the
query fails and the error names that backend; a partial result is never
returned in its place.

This is deliberate. A partial fan-out is indistinguishable from a smaller
estate: missing pods lose their edges, the connectivity prune then removes their
nodes, claims and aggregates, and the response is a plausible, smaller, wrong
graph — the failure mode this repository's "invariants that fail silently" list
exists to prevent.

Blast radius is unchanged for a single-backend deployment (one store down was
already a 502). It grows with the number of backends, which is why:

- `/readyz` probes **every** backend within the one `--api-timeout` budget and
  names the ones that did not answer, and
- `kube_state_graph_backend_query_failures_total{backend}` is materialised at
  zero for every configured backend, so a healthy store is a visible zero series
  rather than an absent one.

Legs the builder already treats as optional (Harvest, kubelet,
`kube_replicaset_annotations`, `kube_job_annotations`) keep degrading exactly as
they do for any other upstream error.

## Two configuration rules that fail loudly on purpose

- **A family served by no backend is a validation error**, not a degrade. Its
  queries would have nowhere to go, and the empty vector that produced would be
  indistinguishable from an estate that genuinely holds nothing.
- **A backend naming a credential environment variable that is unset or empty is
  a load failure**, not a quiet fallback to the global pair or to no
  credentials. A typo'd variable name would otherwise become 401s from one
  store, which — since a backend failure fails the whole query — surfaces as an
  error pointing at the wrong thing.

An invalid routing file at **startup** is fatal. An invalid file at **reload**
is rejected wholesale: the previous table keeps serving and the failure is
counted every tick until it is fixed.

## New configuration

- `--backends-file` / `KSG_BACKENDS_FILE` — path to the routing table (YAML or
  JSON). Unset keeps the implicit single backend.
- `--backends-reload-interval` / `KSG_BACKENDS_RELOAD_INTERVAL` — default `30s`,
  matching the API-key reloader. `0` disables reloading.

## New dependency

`sigs.k8s.io/yaml` is promoted from an indirect to a direct dependency. It was
already in the module graph (via `istio.io/istio`), so **no new module enters
the build**; it is imported from `internal/config` only, never from `pkg/`, so
an embedder inherits nothing.

# BREAKING changes — cluster identity is `<az>-<env>-<cluster>`

A Kubernetes cluster is now identified by the composite `<az>-<env>-<cluster>`,
composed from the zone and environment external labels the `?az=` / `?env=`
filters already match on (under the `--az-label` / `--env-label` keys). The raw
`cluster` label alone was never unique: `c1` in `us`/`dev` and `c1` in
`eu`/`prod` collapsed into ONE graph cluster — one `c1/worker-0` node, one
`cluster/c1` compound group, one service index — silently merging two unrelated
estates.

**A deployment whose series carry no `az`/`env` pair is completely unaffected:
every id, label, group and `clusters[]` entry is byte-identical to before.**

## What carries the identity now

- Node ids: pods `<az>-<env>-<cluster>/<uid>`, K8s nodes
  `<az>-<env>-<cluster>/<node>`, PVCs and services
  `<az>-<env>-<cluster>/<namespace>/<name>`.
- `labels.cluster` on pod / node / PVC / service nodes, and the pod's
  `labels.node` reference.
- The `type="cluster"` compound group (`id` AND `name`) and every group id
  nested under it (`<identity>/namespace/<ns>`, …).
- The top-level `clusters[]` array.
- The `cluster` label VALUE of `kube_state_graph_graph_node_count` and
  `..._graph_edge_count` (the label SETS are unchanged).

NetApp `netapp-aggr` / `netapp-node` nodes are untouched: their `ontap_cluster`
is a filer, not a Kubernetes cluster.

## `?cluster=` still takes the RAW name — `clusters[]` no longer round-trips

`?cluster=` is matched upstream against the raw `cluster` label and is compared
at projection against the identity's raw component, so it keeps its old
meaning:

- `?cluster=c1` selects **every** zone's and environment's `c1`.
- `?az=us&env=dev&cluster=c1` pins exactly one — the three request dimensions
  ARE the identity's three components.
- `?cluster=unknown` still addresses the missing-label bucket, whose identities
  spell `<az>-<env>-unknown`.

**Migration:** a client that fed a value from `clusters[]` back into
`?cluster=` now gets an empty 200. Send the three components instead, or read
the raw name from a node id prefix's last segment.

## Edge `labels.cluster` is the client pod's identity

A `pod-calls-pod` / `pod-calls-service` edge whose client side resolves to a
topology pod now carries that pod's identity rather than the verbatim
service-graph `cluster` label. The label was frequently missing or disagreed
with topology, so an edge could name a cluster that appeared on no node of the
response. A synthesised or non-pod client still falls back to the trace label,
resolved through the ladder below.

## Same name in two zones is now a cross-cluster edge

Cross-cluster status compares the endpoints' `labels.cluster`, so a call
between `us-dev-c1` and `eu-prod-c1` is cross-cluster where it previously
looked intra-cluster. The cluster-family rule (digit runs → `0`) now runs over
the identity, so a family is scoped to one zone and one environment:
`us-dev-c1` ~ `us-dev-c2`, but `us-dev-c1` ≁ `eu-prod-c1`. Service-mesh
`service-selects-pod` fan-out narrows accordingly.

Caveat: the rule normalises digit runs anywhere in the string, so a zone value
containing digits widens the family (`us-east-1-prod-c1` and
`us-east-2-prod-c1` share a family key).

## Upstream requirement: stamp both labels on every cluster-keyed family

Every cluster name meets one ladder:

1. **compose** — the series carries both labels → `<az>-<env>-<cluster>`;
2. **adopt** — it does not, but the raw name maps to exactly ONE identity in
   the build → that identity;
3. **verbatim** — otherwise the raw name stands as its own cluster and the
   build logs one aggregated `cluster_identity_unresolved` per metric.

Step 2 keeps a partially-stamped estate whole. Step 3 is the visible failure: a
kubelet, owner or annotation family with no pair whose raw name is ambiguous
becomes an orphan cluster and joins nothing. Stamp `az` and `env` on every
kube-state-metrics and kubelet family — the same precondition the filters
already required.

## Route store: write the identity in the `cluster` column

`RouteRequest.CallerCluster` is now the caller pod's identity, and a
destination's `cluster` is resolved through steps 2–3 before the topology
lookup. A store writing raw names still resolves while a name is unambiguous in
the build and otherwise degrades through the existing
`route_engine_dest_cluster_lacks_service` path — no new outcome. The metadata
exporter should write the identity string.

## In-process embedder (`pkg/`)

No signature moved. `graph.Graph` gains `ClusterIdentities
map[string]ClusterIdentity` (nil-safe) and `Graph.ClusterRawName(id)`; a graph
built without the table compares raw labels exactly as before.
