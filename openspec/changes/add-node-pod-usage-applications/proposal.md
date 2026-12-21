# Proposal

## Why

A node-detail view built on `build.ResolveNodePodUsage` lists every pod that ran on a node, but cannot say which ArgoCD Application each pod belongs to. The only on-demand answer today is `build.ResolvePodApplication`, which resolves one pod with two to five sequential label queries. For a node running about 110 pods that means hundreds of round trips. `/v1/k8s-graph` already resolves Applications in batch, but it keeps only pods whose newest incarnation is on the node, so pods that moved away mid-range are missing, and it returns a Cytoscape body the caller has to join back by name.

## What Changes

- New Go-only function in `pkg/build`: `ResolvePodApplications(ctx, q, PodApplicationsRequest) (map[promql.NamePair]string, error)`.
  - **Input:** one raw cluster, a required `AZ` and `Env`, a list of `(namespace, pod)` pairs, an evaluation instant `At`, a positive `Window` and optional label keys.
  - **Output:** the ArgoCD Application name of every requested pod that resolves one. A pod that resolves none is absent from the map.
  - Resolves through the same controller-annotation chain as the graph build:
    - the controller owner from `kube_pod_owner`;
    - a ReplicaSet collapsed to its Deployment;
    - the tracking-id annotation of the controller's kind;
    - the Job → CronJob hop, only when the Job has no tracking-id of its own.
  - Reads with the k8s-graph's `(namespace, pod)` pair-chunked instant reads and its two-stage controller read, then applies the build's own index resolvers. That is one to three sequential rounds whatever the pod count (one when no pod has a controller owner, three when the Deployment or CronJob read-ahead misses), instead of one lookup per pod.
  - Fails closed on any upstream error. Never reads the application-metadata metric.
  - The request is validated before any query, and the pod list is capped like the `/v1/k8s-graph` pod root.
- `ResolveNodePodUsage` gains an opt-in:
  - **Request:** a new `NodePodUsageRequest.ResolveApplications` field, off by default.
  - **Per pod:** each `PodUsage` gains an `Application` string.
  - **On the result:** `NodePodUsage` gains an `ApplicationsDegraded` marker.
  - **Timing:** the application rounds start as soon as pod discovery returns, concurrently with the eight cAdvisor range legs. They use discovery's own window, `End - Start + lookback`, ending at `End`.
  - **Errors:** an upstream query error in the application reads degrades the whole wave. Every `Application` stays empty and the marker is set; the usage itself is still returned. A cancelled context, an expired deadline, or a failure that is not an upstream query error (such as a recovered panic) still fails the request.
  - **Pods seen only through cAdvisor** carry no Application.
  - **Opt-in off:** no extra query is issued and the result is unchanged except for the zero-valued new fields.
- The opt-in needs an instant querier. `NodeUsageQuerier` is not widened: with the opt-in set, a querier that does not implement `promql.Querier` fails validation before any query. When it also implements `promql.QuerierSource`, the zone is bound once through it. `*promql.Router` satisfies both. Not breaking.
- With the opt-in set, the `az` / `env` label keys may also not be `namespace` or `pod`, the rule the batch lookup applies.
- The graph build's ReplicaSet → Deployment collapse picks the lexically smallest Deployment when one ReplicaSet reports several Deployment owners. Today the last row in vector order wins, which is input-order dependent. That differs from `ResolvePodApplication`'s pick, and both lookups must give the build's answer for the same data. Every response body is unchanged except in this defensive case.
- No HTTP route, no new `Query` constant, family or self-metric label. The two new functions change no existing route's response body; only the ReplicaSet tie-break above can, in its defensive case.

## Capabilities

### New Capabilities

- `pod-application-batch-lookup`: the embedder-facing batch resolution of many pods' ArgoCD Applications for one composed cluster identity. It owns:
  - the request contract, its validation and the pod-list cap;
  - the queries it issues;
  - the resolution rules it shares with the graph build;
  - the result shape;
  - its window semantics;
  - fail-closed error handling.

### Modified Capabilities

- `node-pod-usage`:
  - Adds the `ResolveApplications` opt-in, the per-pod `Application` and the `ApplicationsDegraded` marker.
  - Adds the instant-querier requirement, the opt-in's label-key rule and when the application rounds start.
  - Adds the treatment of usage-only pods and the whole-wave degrade.
  - Changes "Self-metric cardinality stays bounded" so that, with the opt-in on, it also allows the fixed names of the nine controller-chain queries.
  - Changes "Any query failure fails the request" so that it excludes a degraded application read.
  - Changes "Outcomes are checked in a fixed order" so that it places the application wave's context error and the degraded success.
- `cluster-topology-source`: "Pod controller-owner attribute with ReplicaSet skip" gains a deterministic pick among several Deployment owners of one ReplicaSet.

## Impact

- **Code:**
  - `pkg/build`:
    - a new `podapplications.go` holding the batch function and its helper;
    - `nodepodusage.go` and `nodepodusage_assemble.go` for the opt-in;
    - `topology_owners.go` for the `resolvePodOwners` tie-break.
  - No change to `pkg/promql`, `.mockery.yaml` or any generated mock.
- **APIs:** additive only. `NodeUsageQuerier`, `LabelQuerier` and `ResolvePodApplication` keep their signatures. A keyed `PodUsage` / `NodePodUsage` literal still compiles.
- **Upstream load:**
  - The batch issues `kube_pod_owner` pair reads, then up to eight controller-family name reads, then at most two more. Each is chunked under the existing byte budget and 100-value cap, with 16 chunks in flight.
  - With the opt-in on, a node pod usage request adds that load to the eight range legs and the discovery query.
  - The reads go through the router's per-store guard (cache, coalescing, slot) like every instant query.
- **Docs:**
  - `README.md` and `README.zh-tw.md` embedding sections;
  - `docs/upstream-backend-routing.md`, the pod Application and node pod usage sections;
  - `docs/pod-application-lookup.zh-tw.md`;
  - a `# NOT breaking —` entry in `docs/BREAKING.md`;
  - `docs/upstream-metrics.md`, the node pod usage introduction and outcome text, and the annotation allowlist the opt-in relies on;
  - the `ResolveNodePodUsage` doc comment;
  - the pod Application paragraph of `.claude/rules/graph-model.md`.
- **Tests:**
  - `pkg/build` unit tests on the mockery mocks, including a parity test: batch == single-pod lookup == build index.
  - A VictoriaMetrics integration test with owner and annotation fixtures for the node pod usage opt-in.
  - No golden changes.
