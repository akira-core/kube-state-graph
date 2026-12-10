package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/akira-core/kube-state-graph/internal/telemetry"
	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/cytoscape"
	"github.com/akira-core/kube-state-graph/pkg/graph"
	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// ----- /v1/graph (Cytoscape.js) ---------------------------------------------

// handleGraph returns the multi-cluster pod / node / PVC graph for [start,end].
//
//	@Summary		Get multi-cluster graph (Cytoscape.js)
//	@Description	Returns the joined multi-cluster pod / node / PVC graph for the supplied `[start, end]` window in Cytoscape.js JSON shape (`{ elements: { nodes:[…], edges:[…] } }`).
//	@Description
//	@Description	**Window**: `start`/`end` accept RFC 3339 or Unix seconds. `end > start` is enforced on the values as sent, and, only when the server runs with `--max-window`, a maximum `end - start` (400 `invalid_range`, checked after every other parameter on all three graph endpoints). The server then floors `end` to its `--end-align` grid (default 30s; 0 = verbatim) and shifts `start` by the same amount, keeping the window length, so requests within one grid step evaluate at one instant. Upstream query results are cached in process per (store, query, instant) for `--query-cache-ttl`; every request still builds its own graph. Bounded query cost is delegated to upstream VictoriaMetrics search limits (`-search.maxQueryDuration`, `-search.maxSamplesPerQuery`). Each of `cluster`, `namespace`, `az` and `env` accepts at most 100 distinct values (400 `invalid_scope`).
//	@Description
//	@Description	**Filters** (all repeatable; AND across param names, OR within a single name): `cluster`, `namespace`, `az`, `env`. The withdrawn `name`, `root`, `depth`, `direction` and `edge_type` parameters are ignored without error, whatever value they carry.
//	@Description
//	@Description	**Node types**: `pod`, `node`, `pvc`, `service`, `external`, `netapp-aggr`, `netapp-node`, plus the presentation-only `cluster`, `storage-cluster`, `namespace`, `application` and `controller` compound group nodes synthesised by the Cytoscape serialiser (`cluster > namespace > application > controller > pod`, with absent levels skipped; `cluster > namespace > [application >] {service, pvc}`; `cluster > node`; `storage-cluster > netapp-node > netapp-aggr`, where the real `netapp-node` is the compound parent of its aggregates). **Edge types**: `pod-mounts-pvc`, `pod-calls-pod`, `pod-calls-service`, `service-selects-pod`, `pod-to-node`, `pvc-to-netapp-aggr`. An ingress entry-point `service` node additionally carries `labels.role` — `ingress-gateway` (a routed hit's chain entry; gateway pods and a synthesized `pod-calls-service` hop to the backend exist behind it) or `ingress-lb` (the ingress LB fallback destination; no routed backend). The key is absent on every other service node.
//	@Description
//	@Description	**Group metadata** (`namespace_owner`, `namespace_group`, `namespace_group_owner`, `namespace_alias`, `deployed_by`, `deployed_at`): omitempty strings, never inside `labels` (which stay `{}` on every compound group). `namespace_owner`, `namespace_group`, `namespace_group_owner` and `namespace_alias` appear only on a synthesised `namespace` group; `deployed_by` and `deployed_at` only on a synthesised `application` group. `deployed_at` is RFC 3339 UTC with whole seconds and a `Z` suffix, omitted when unresolved. All six come from the optional application-metadata metric and are omitted when it is unset or did not resolve a value, so a deployment without the metric keeps the previous body shape. No pod, service, PVC, node, external or NetApp node carries any of them.
//	@Description
//	@Description	**Edge `data.metrics`**: a union of two disjoint families. RED (trace-derived call edges): `rate` (req/s, required within the family), `error_rate`, `p90_server_ms`. I/O (`pvc-to-netapp-aggr` edges): `read_ops`, `write_ops`, `read_latency_us`, `write_latency_us`, `read_bytes_per_sec`, `write_bytes_per_sec` from Harvest, verbatim. Schema-level every field is optional (rate moved off `required`); a RED object always carries a positive `rate`. All values are JSON numbers rounded to 6 significant digits and MAY appear in exponent form. The key is omitted entirely when the edge has no measurements.
//	@Description
//	@Description	**Endpoint resolution**: for a call endpoint whose pod UID is empty, the `client`/`server` label is inspected for a `://` connection string (no operator knob — detection is hardcoded). When present, the URL host is parsed (an optional `.svc.<domain>` suffix is stripped): both a `<service>.<namespace>` host and a headless `<pod>.<service>.<namespace>` host resolve to the addressed `(namespace, service)`. Resolution is anchored on ONE cluster — the UID-recovered client-pod cluster when available, else the trace-source label — and succeeds only when that cluster itself holds the same-named Service; a family sibling holding it is not enough, and there is no cross-family fallback, so this path is always intra-cluster. It materialises a single `service` node (`<cluster>/<ns>/<service>`) and one `pod-calls-service` edge. From that node, on-demand `service-selects-pod` edges fan out to the backing pods of EVERY same-family cluster holding the same-named Service (cluster names equal after normalising digit runs), so those edges MAY cross clusters; there is no endpoint-backed pruning — a sibling with zero endpoints simply contributes none. A `server="unknown"` endpoint whose client resolved to a real pod is instead classified from its peer address (in-cluster DNS name, bare short Service name in the client pod's namespace, or a ClusterIP literal looked up in the client's own cluster) and resolves under the same anchor rule. When the optional Istio route engine is configured, a global/ingress FQDN that would otherwise fall through resolves to the Service the selected ingress cluster's Gateway + VirtualService config routed it to — that cluster may be a family sibling of the caller's, so the resulting `pod-calls-service` edge MAY cross clusters, and the ingress entry point's own fan-out is locked to the selected cluster's endpoints. Anything unresolved yields an `external` node (`external/<value>`), as does a non-URL missing-UID label. Calls whose target is not a service stay typed `pod-calls-pod`.
//	@Description
//	@Description	Example: `GET /v1/graph?start=2026-05-05T11:00:00Z&end=2026-05-05T12:00:00Z&cluster=prod-eu&namespace=payments`
//	@Description
//	@Description	<details><summary><b>Sample response</b></summary>
//	@Description
//	@Description	```json
//	@Description	{
//	@Description	  "apiVersion": "v1",
//	@Description	  "clusters": ["prod-eu", "prod-us"],
//	@Description	  "elements": {
//	@Description	    "nodes": [
//	@Description	      { "data": { "id": "prod-eu/8f8d4f1a-...-89ab", "type": "pod",  "name": "checkout-7d9f6c8b8-abcde", "owner": { "kind": "Deployment", "name": "checkout" }, "application": "checkout", "containers": [ { "name": "app", "image": "reg.example/checkout:1.4" }, { "name": "istio-proxy", "image": "reg.example/proxy:0.9" } ], "labels": { "cluster": "prod-eu", "namespace": "payments" } } },
//	@Description	      { "data": { "id": "prod-eu/ip-10-0-1-23",     "type": "node", "name": "ip-10-0-1-23.ec2.internal", "labels": { "cluster": "prod-eu" } } }
//	@Description	    ],
//	@Description	    "edges": [
//	@Description	      { "data": { "id": "...uuidv5...", "type": "pod-calls-pod",   "source": "prod-eu/8f8d4f1a-...-89ab", "target": "prod-us/a1b2c3d4-...-7654", "labels": { "cluster": "prod-eu" }, "metrics": { "rate": 5, "error_rate": 0.1, "p90_server_ms": 12.5 } } }
//	@Description	    ]
//	@Description	  }
//	@Description	}
//	@Description	```
//	@Description
//	@Description	</details>
//	@Tags			graph
//	@Produce		json
//	@Param			start		query		string		true	"Window start. RFC 3339 (`2026-05-05T11:00:00Z`) or Unix seconds (`1746442800`)."	example(2026-05-05T11:00:00Z)
//	@Param			end			query		string		true	"Window end. RFC 3339 or Unix seconds. Must be > start. Floored to the server's --end-align grid (default 30s), start shifted equally."	example(2026-05-05T12:00:00Z)
//	@Param			cluster		query		[]string	false	"Restrict to listed clusters (repeatable, OR-combined). Pushed into every cluster-labelled upstream query. The value `unknown` addresses series carrying no `cluster` label."	collectionFormat(multi)	example(prod-eu)
//	@Param			namespace	query		[]string	false	"Restrict to listed Kubernetes namespaces (repeatable, OR-combined). Pushed into every namespace-labelled upstream query; nodes and NetApp aggregates follow by reference."	collectionFormat(multi)	example(payments)
//	@Param			az			query		[]string	false	"Restrict to listed availability zones (repeatable, OR-combined). Pushed into every topology query as a matcher on the deployment's configured zone label (default `az`, see --az-label)."	collectionFormat(multi)	example(eu-west-1a)
//	@Param			env			query		[]string	false	"Restrict to listed environments (repeatable, OR-combined). Pushed into every topology query as a matcher on the deployment's configured environment label (default `env`, see --env-label)."	collectionFormat(multi)	example(prod)
//	@Param			prune		query		boolean		false	"Keep only workload on a connectivity edge (the default). `false` returns the inventory instead: every loaded pod with its node / PVC / NetApp chain, plus unreferenced infrastructure when no cluster or namespace filter narrows it."	default(true)	example(true)
//	@Param			X-API-Key	header		string		false	"API key. Required when the server is started with API keys configured."
//	@Success		200			{object}	cytoscape.Body
//	@Failure		400			{object}	errorBody	"Invalid parameters (missing/invalid start|end, invalid_range, invalid_scope, outside_retention)"
//	@Failure		401			{object}	errorBody	"Missing or invalid `X-API-Key` (only when API key auth is configured)"
//	@Failure		502			{object}	errorBody	"A required upstream query returned an error (RFC 9110 §15.6.3); the message names the family (`upstream query failed: <family>`). Optional families — Harvest, kubelet, ALERTS and the degrading annotation / container families — log and continue instead"
//	@Failure		503			{object}	errorBody	"Overloaded: the server already runs --max-inflight-builds graph requests (default 32). Answered at once, before any upstream query, with reason `overloaded` and `Retry-After: 1`"
//	@Header		503			{string}	Retry-After	"Seconds to wait before retrying (always 1)"
//	@Failure		504			{object}	errorBody	"Build exceeded --build-timeout (RFC 9110 §15.6.5)"
//	@Security		ApiKeyAuth
//	@Router			/v1/graph [get]
func (s *Server) handleGraph(c *gin.Context) {
	req, errBody := s.parseGraphRequest(c)
	if errBody != nil {
		return
	}
	s.serveGraph(c, req.start, req.end, req.sel, s.builder.Build, "kube-state-graph.project",
		func(g *graph.Graph) graph.View { return graph.Project(g, req.scope) })
}

// handleStorageGraph returns the storage-flow graph for [start,end].
//
//	@Summary		Get storage-flow graph (Cytoscape.js)
//	@Description	Returns a storage-rooted flow graph — NetApp controller → aggregate → SVM → PVC → pod → Kubernetes node — for the supplied `[start, end]` window, in the same `{apiVersion, clusters, elements}` Cytoscape.js shape as `/v1/graph`.
//	@Description
//	@Description	**Required**: `start`, `end` (same validation as `/v1/graph`), plus `az` and `env`, each at least once and repeatable (400 `missing_az` / `missing_env` when absent), plus exactly one root kind (400 `missing_root` when none; 400 `invalid_scope` naming the parameters when two or more). `az` and `env` are checked before the root. The selected zones are the Cartesian product of the two value sets: every Kubernetes and `ALERTS` query is narrowed to them. Harvest is routed by `az` and carries no request matcher; every query is still sent only to the backends serving the selected `az` values. The body is the union of the single-zone bodies: no node merges across zones, and a claim prefers FlexVols of its own zone, falling back to every matched series when none agree.
//	@Description
//	@Description	**Roots** (exactly one kind, repeatable values OR-combined): `ontap_cluster` (every controller, aggregate and SVM of a filer), `ontap_node` (an ONTAP controller; the claims on the aggregates it owns), `aggr` and `svm` (the bare form roots that name on every filer of the selected zones; `<ontap_cluster>/<name>` roots exactly one filer's component; the two forms may be mixed, and `ontap_cluster=` does not qualify them — it is a separate root kind), `node` (a Kubernetes node only; an ONTAP controller name sent here is an empty 200), `pod=<namespace>/<name>`, `pvc=<namespace>/<claim-name>` (a PersistentVolumeClaim, in every cluster of the estate), `pv` (a PersistentVolume by its bare name, matched on the `volumename` of the claim bound to it — a statically provisioned volume included), `application` (ArgoCD Application name, as `data.application` carries it). A root the upstream names is always drawn, even with no flow; a root no series names is simply absent. An `application` root keeps a path whose pod or claim carries it, and every pod that resolves it is drawn even when it mounts nothing. A claim hit is not materialised on its own. A `pvc` / `pv` root claim that no pod mounts keeps its storage-side path (controller → aggregate → SVM → claim) and its whole measurement rides that path with no `pvc-pod` edge; an unmounted claim that is not a root stays dropped under every root kind.
//	@Description
//	@Description	**Group metadata**: when the optional application-metadata metric is configured, `namespace` and `application` groups carry `namespace_owner`, `namespace_group`, `namespace_group_owner`, `namespace_alias`, `deployed_by` and `deployed_at` exactly as on `/v1/graph` (omitempty, never inside `labels`). The metric is read per loaded cluster, restricted to the namespaces of the loaded pods and claims; a failure of that read is logged and the request still answers 200 with no group metadata, exactly as when the metric is unset.
//	@Description
//	@Description	`cluster` / `namespace` remain optional narrowing filters. `io_rollup` (`last`, `max` or `avg`; default `last`) reduces each of the six QoS workload series over the window before claims are summed, and is validated after the root (400 `invalid_scope` for an unrecognised value or two different values). `prune` and every unknown parameter — including the withdrawn `edge_type` — are ignored. `io_delta` (`true` or `false`; default `false`) adds, beside the measurements, the signed change of each figure from the window start to its end (`read_ops_delta` …), is validated after `io_rollup` (400 `invalid_scope` for an unrecognised value or two different values), and costs six more QoS queries per delta chunk. `/v1/graph` and `/v1/k8s-graph` ignore both. Auth, timeout (504) and upstream error mapping match `/v1/graph`.
//	@Tags			graph
//	@Produce		json
//	@Param			start			query		string		true	"Window start. RFC 3339 or Unix seconds."	example(2026-05-01T12:00:00Z)
//	@Param			end				query		string		true	"Window end. Must be > start. Floored to the server's --end-align grid, start shifted equally."	example(2026-05-01T12:05:00Z)
//	@Param			az				query		[]string	true	"Availability zone (required, repeatable). Narrows every Kubernetes and ALERTS query and selects the backends every query is sent to. Several values are OR-combined and form a Cartesian product with `env`."	collectionFormat(multi)	example(zone-a)
//	@Param			env				query		[]string	true	"Environment (required, repeatable). Narrows every Kubernetes and ALERTS query. Several values are OR-combined and form a Cartesian product with `az`."	collectionFormat(multi)	example(prod)
//	@Param			cluster			query		[]string	false	"Restrict to listed Kubernetes clusters (repeatable, OR-combined)."	collectionFormat(multi)
//	@Param			namespace		query		[]string	false	"Restrict to listed namespaces (repeatable, OR-combined)."	collectionFormat(multi)
//	@Param			ontap_cluster	query		[]string	false	"Root kind: ONTAP cluster name. Every controller, aggregate and SVM in it is a root. Not combinable with another root kind."	collectionFormat(multi)
//	@Param			ontap_node		query		[]string	false	"Root kind: ONTAP controller name. Retains the claims on the aggregates that controller owns."	collectionFormat(multi)
//	@Param			node			query		[]string	false	"Root kind: Kubernetes node name only. An ONTAP controller name is ontap_node and draws nothing here."	collectionFormat(multi)
//	@Param			aggr			query		[]string	false	"Root kind: ONTAP aggregate. A bare `<name>` roots that name on every filer of the selected zones; `<ontap_cluster>/<name>` roots exactly one filer's aggregate. Bare and qualified values may be mixed; a value with a `/` must have two non-empty segments (else 400 `invalid_scope`)."	collectionFormat(multi)	example(ontap-prod/aggr1)
//	@Param			svm				query		[]string	false	"Root kind: SVM. A bare `<name>` roots that name on every filer of the selected zones; `<ontap_cluster>/<name>` roots exactly one filer's SVM. Bare and qualified values may be mixed; a value with a `/` must have two non-empty segments (else 400 `invalid_scope`)."	collectionFormat(multi)	example(ontap-prod/svm0)
//	@Param			pod				query		[]string	false	"Root kind: `<namespace>/<pod-name>`."	collectionFormat(multi)	example(shop/orders-0)
//	@Param			pvc				query		[]string	false	"Root kind: `<namespace>/<claim-name>` — a PersistentVolumeClaim, matched in every Kubernetes cluster of the estate. Keeps its storage-side path even when no pod mounts it."	collectionFormat(multi)	example(shop/orders-data)
//	@Param			pv				query		[]string	false	"Root kind: PersistentVolume name (cluster-scoped, bare), matched on the `volumename` of the claim bound to it; roots that claim. A volume bound to no claim roots nothing."	collectionFormat(multi)	example(pvc-ab12-cd34)
//	@Param			application		query		[]string	false	"Root kind: ArgoCD Application name, as `data.application` carries it (the tracking-id segment before the first `:` of the pod's controller annotation); matches a path whose pod or claim carries it; every pod resolving it is drawn even with no claim"	collectionFormat(multi)	example(checkout)
//	@Param			io_rollup		query		string		false	"Per-series rollup of each of the six QoS workload measurements over the window, applied before claims are summed. `last` (the default) is the sample at the window end. `max` is that series' own peak, so a tier total is the sum of per-claim peaks and not the tier's own peak. `avg` is the unweighted mean of the samples the series has. Ceilings and gauges stay at the window end. `/v1/graph` ignores this parameter."	Enums(last,max,avg)	default(last)
//	@Param			io_delta		query		string		false	"When `true`, every storage-flow edge that carries a measurement also carries its signed change over the window in `data.metrics`: `read_ops_delta`, `write_ops_delta`, `read_bytes_per_sec_delta`, `write_bytes_per_sec_delta` on every tier (summed and split like the flow weights) and `read_latency_us_delta`, `write_latency_us_delta` on the claim-level svm-pvc edge only. Each is the value at the window end minus the value at its start, in the unit of its base field (positive up, negative down, 0 unchanged). Independent of `io_rollup`: it is always the last value at the end minus the last value at the start. A field is absent, never 0, when the start value is unknown (no sample in the window-length span before `start`, a series created inside the window, labels that changed, or a poller that started scraping the workload inside the window). A tier change sums only the claims that carry one. Reads each series over twice the window; retention must cover `start` minus the window length. `/v1/graph` and `/v1/k8s-graph` ignore this parameter."	Enums(true,false)	default(false)
//	@Param			X-API-Key		header		string		false	"API key. Required when the server is started with API keys configured."
//	@Success		200				{object}	cytoscape.Body
//	@Failure		400				{object}	errorBody	"Invalid parameters (missing/invalid start|end, missing_az, missing_env, missing_root, invalid_scope, invalid_range)"
//	@Failure		401				{object}	errorBody	"Missing or invalid `X-API-Key` (only when API key auth is configured)"
//	@Failure		502				{object}	errorBody	"An upstream query of ANY family except ALERTS and the optional application-metadata metric returned an error — Harvest, kubelet and annotation families included; the message names the family (`upstream query failed: <family>`)"
//	@Failure		503				{object}	errorBody	"Overloaded: the server already runs --max-inflight-builds graph requests (default 32). Answered at once, before any upstream query, with reason `overloaded` and `Retry-After: 1`"
//	@Header		503				{string}	Retry-After	"Seconds to wait before retrying (always 1)"
//	@Failure		504				{object}	errorBody	"Build exceeded --build-timeout"
//	@Security		ApiKeyAuth
//	@Router			/v1/storage-graph [get]
func (s *Server) handleStorageGraph(c *gin.Context) {
	req, errBody := s.parseStorageGraphRequest(c)
	if errBody != nil {
		return
	}
	s.serveGraph(c, req.Start, req.End, req.Selector,
		func(ctx context.Context, window time.Duration, end time.Time, sel promql.Selector) (*graph.Graph, error) {
			// The roots reach the build: a pod root's name joins the pod scope.
			// io_rollup changes only the six QoS workload range functions; io_delta
			// adds the six end-minus-start reads to the same wave.
			return s.builder.BuildStorageWith(ctx, window, end, sel, req.Scope.Roots, build.StorageOptions{IORollup: req.IORollup, IODelta: req.IODelta})
		},
		"kube-state-graph.project_storage",
		func(g *graph.Graph) graph.View { return graph.ProjectStorage(g, req.Scope) })
}

// handleK8sGraph returns the Kubernetes-only graph around a pod or node root
// for [start,end].
//
//	@Summary		Get Kubernetes graph around a pod or node (Cytoscape.js)
//	@Description	Returns the Kubernetes neighbourhood of one or more pods or nodes — the pods, the node they run on and the claims they mount, with their namespace and ArgoCD Application grouping — for the supplied `[start, end]` window, in the same `{apiVersion, clusters, elements}` Cytoscape.js shape as `/v1/graph`. No NetApp (Harvest), service or call data is read or drawn.
//	@Description
//	@Description	**Required**: `start`, `end` (same validation as `/v1/graph`), plus `cluster`, `az` and `env`, each at least once and repeatable (400 `missing_cluster` / `missing_az` / `missing_env` when absent, checked in that order before the root), plus exactly one root kind, `pod` or `node` (400 `missing_root` when none; 400 `invalid_scope` naming both when both). The selected cluster identities `<az>-<env>-<cluster>` are the Cartesian product of the three value sets, so `az=a&az=b&cluster=c1&cluster=c2` selects four; to select fewer, send one request per combination. `cluster` is the RAW cluster name, as on `/v1/graph`: a `clusters[]` identity sent back as `cluster` selects nothing and returns an empty 200.
//	@Description
//	@Description	**Roots** (exactly one kind, repeatable values OR-combined): `pod=<namespace>/<name>` and `node` (a Kubernetes node). Only what a root reaches is drawn: a pod iff it is a root or runs on a root node; a claim iff a drawn pod mounts it (an unmounted claim is never drawn); a node iff a drawn pod runs on it or it is a root. A root the upstream names is drawn even when it reaches nothing else (an unscheduled pod, a node no pod runs on); a root no series names is simply absent, and an unmatched request is an empty 200. The other mounters of a shared claim are read, so the claim carries the same `data.application` as on `/v1/graph`, but are not drawn.
//	@Description
//	@Description	`namespace` is an optional repeatable filter narrowing the drawn pods and claims. The body carries `pod`, `node` and `pvc` nodes, `pod-to-node` and `pod-mounts-pvc` edges and the `cluster` / `namespace` / `application` / `controller` groups, with the attributes `/v1/storage-graph` gives them, including `namespace_owner`, `namespace_group`, `namespace_group_owner`, `namespace_alias`, `deployed_by` and `deployed_at` on the synthesised groups; no `data.containers`, `data.qos`, or PVC `labels.aggr` / `labels.svm`. `prune` and every other parameter are ignored.
//	@Description
//	@Description	**Fails closed**: a query of any family except `ALERTS` and the optional application-metadata metric that errors fails the request (502 `upstream query failed: <family>`); an `ALERTS` error yields an alert-less body. A root set that would take more queries than the cap is 400 `invalid_scope` before any query. Auth and timeout (504) match `/v1/graph`.
//	@Tags			graph
//	@Produce		json
//	@Param			start		query		string		true	"Window start. RFC 3339 or Unix seconds."	example(2026-05-01T12:00:00Z)
//	@Param			end			query		string		true	"Window end. Must be > start. Floored to the server's --end-align grid, start shifted equally."	example(2026-05-01T12:05:00Z)
//	@Param			cluster		query		[]string	true	"RAW Kubernetes cluster name (required, repeatable). Not a `clusters[]` identity. Several values are OR-combined and form a Cartesian product with `az` and `env`."	collectionFormat(multi)	example(c1)
//	@Param			az			query		[]string	true	"Availability zone (required, repeatable). Narrows every query and selects the backends each is sent to."	collectionFormat(multi)	example(zone-a)
//	@Param			env			query		[]string	true	"Environment (required, repeatable). Narrows every query."	collectionFormat(multi)	example(prod)
//	@Param			namespace	query		[]string	false	"Restrict the drawn pods and claims to the listed namespaces (repeatable, OR-combined)."	collectionFormat(multi)
//	@Param			pod			query		[]string	false	"Root kind: `<namespace>/<pod-name>`. Not combinable with `node`."	collectionFormat(multi)	example(shop/orders-0)
//	@Param			node		query		[]string	false	"Root kind: Kubernetes node name. Every pod running on it is drawn. Not combinable with `pod`."	collectionFormat(multi)	example(worker-1)
//	@Param			X-API-Key	header		string		false	"API key. Required when the server is started with API keys configured."
//	@Success		200			{object}	cytoscape.Body
//	@Failure		400			{object}	errorBody	"Invalid parameters (missing/invalid start|end, missing_cluster, missing_az, missing_env, missing_root, invalid_scope, invalid_range)"
//	@Failure		401			{object}	errorBody	"Missing or invalid `X-API-Key` (only when API key auth is configured)"
//	@Failure		502			{object}	errorBody	"An upstream query of ANY family except ALERTS and the optional application-metadata metric returned an error; the message names the family (`upstream query failed: <family>`)"
//	@Failure		503			{object}	errorBody	"Overloaded: the server already runs --max-inflight-builds graph requests (default 32). Answered at once, before any upstream query, with reason `overloaded` and `Retry-After: 1`"
//	@Header		503			{string}	Retry-After	"Seconds to wait before retrying (always 1)"
//	@Failure		504			{object}	errorBody	"Build exceeded --build-timeout"
//	@Security		ApiKeyAuth
//	@Router			/v1/k8s-graph [get]
func (s *Server) handleK8sGraph(c *gin.Context) {
	req, errBody := s.parseK8sGraphRequest(c)
	if errBody != nil {
		return
	}
	s.serveGraph(c, req.Start, req.End, req.Selector,
		func(ctx context.Context, window time.Duration, end time.Time, sel promql.Selector) (*graph.Graph, error) {
			return s.builder.BuildK8s(ctx, window, end, sel, req.Scope.Roots)
		},
		"kube-state-graph.project_k8s",
		func(g *graph.Graph) graph.View { return graph.ProjectK8s(g, req.Scope) })
}

// serveGraph is everything a graph endpoint does after parsing its request:
// the build under runBuild, the projection in a span named projectSpan, the
// Cytoscape serialisation and the write. The endpoints differ only in their
// build and projection, so the error mapping, spans and metrics cannot drift
// between them.
func (s *Server) serveGraph(c *gin.Context, start, end time.Time, sel promql.Selector, run buildFunc,
	projectSpan string, project func(*graph.Graph) graph.View) {
	if !s.windowWithinCap(c, start, end) {
		return
	}
	// One --build-timeout deadline bounds every stage — build, projection,
	// serialisation and encoding — and the context is checked between them, so
	// a client that has gone or a deadline that has passed stops the CPU work
	// instead of finishing a body nobody will read. The stages themselves are
	// pure and are not interrupted mid-way.
	ctx, cancel := context.WithTimeoutCause(c.Request.Context(), s.cfg.BuildTimeout, errBuildTimeout)
	defer cancel()

	g, err := s.runBuild(ctx, start, end, sel, run)
	if err != nil {
		s.mapBuildError(c, err)
		return
	}
	if err := s.stageErr(ctx); err != nil {
		s.mapBuildError(c, err)
		return
	}
	view := s.projectWithSpan(ctx, projectSpan, func() graph.View {
		return project(g)
	})
	if err := s.stageErr(ctx); err != nil {
		s.mapBuildError(c, err)
		return
	}
	body := s.serialiseWithSpan(ctx, "cytoscape", func() any {
		return cytoscape.Serialise(g, view)
	}, view)
	if err := s.stageErr(ctx); err != nil {
		s.mapBuildError(c, err)
		return
	}
	s.writeJSON(c, body, "cytoscape")
}

// stageErr classifies a graph request's context between two stages: nil while
// it is live, ReasonTimeout (504, counted like a build timeout) once the
// --build-timeout deadline has passed, ReasonCanceled (499) once the client has
// gone. The messages are the static ones runBuild and the builder use.
func (s *Server) stageErr(ctx context.Context) error {
	err := ctx.Err()
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.DeadlineExceeded):
		s.metrics.BuildRejected.WithLabelValues("timeout").Inc()
		return build.NewError(build.ReasonTimeout, "build timeout", fmt.Errorf("%w: %w", context.Cause(ctx), err))
	default:
		return build.NewError(build.ReasonCanceled, "request canceled", err)
	}
}

// windowWithinCap enforces --max-window on the caller's own start / end, after
// the endpoint's parser accepted the request (so every parse error wins) and
// before any query. Alignment preserves the window length, so checking before
// it is exact. A window equal to the cap passes. It writes the 400 and returns
// false when the window is too long. The parsers stay config-free, which is why
// the check lives here and not in kubegraph.
func (s *Server) windowWithinCap(c *gin.Context, start, end time.Time) bool {
	if s.cfg.MaxWindow <= 0 || end.Sub(start) <= s.cfg.MaxWindow {
		return true
	}
	writeError(c, http.StatusBadRequest, "invalid_range",
		"window (end - start) exceeds the maximum of "+s.cfg.MaxWindow.String())
	return false
}

// projectWithSpan wraps a projection callback (graph.Project, ProjectStorage
// or ProjectK8s) in a span of the given name, timing it into the shared
// ProjectDuration histogram.
func (s *Server) projectWithSpan(ctx context.Context, spanName string, project func() graph.View) graph.View {
	_, span := telemetry.Tracer().Start(ctx, spanName)
	defer span.End()
	ptStart := time.Now()
	view := project()
	s.metrics.ProjectDuration.Observe(time.Since(ptStart).Seconds())
	span.SetAttributes(
		attribute.Int("graph.node.count", len(view.Nodes)),
		attribute.Int("graph.edge.count", len(view.Edges)),
	)
	return view
}

// serialiseWithSpan wraps a serialiser callback in a `kube-state-graph.serialise`
// span carrying the chosen format and resulting node/edge counts.
func (s *Server) serialiseWithSpan(ctx context.Context, format string, fn func() any, view graph.View) any {
	_, span := telemetry.Tracer().Start(ctx, "kube-state-graph.serialise",
		trace.WithAttributes(
			attribute.String("kube_state_graph.serialiser", format),
			attribute.Int("graph.node.count", len(view.Nodes)),
			attribute.Int("graph.edge.count", len(view.Edges)),
		),
	)
	defer span.End()
	return fn()
}

// buildFunc is the shape shared by Builder.Build and a closure binding the
// request's roots into Builder.BuildStorage / BuildK8s, so one runBuild serves
// every graph endpoint and the timeout normalisation cannot drift between them.
type buildFunc func(ctx context.Context, window time.Duration, end time.Time, sel promql.Selector) (*graph.Graph, error)

// runBuild runs a build under buildCtx, which serveGraph bounds by the
// request's --build-timeout deadline. On context.DeadlineExceeded the error is
// normalised to ReasonTimeout (504) so the handler-side mapBuildError surfaces
// the RFC 9110 §15.6.5 status.
//
// start/end arrive already validated; they are aligned to --end-align HERE, the
// one point every graph endpoint passes through, so validation errors always
// name the caller's own values and the endpoints cannot align differently.
func (s *Server) runBuild(buildCtx context.Context, start, end time.Time, sel promql.Selector, run buildFunc) (*graph.Graph, error) {
	start, end = kubegraph.AlignWindow(start, end, s.cfg.EndAlign)

	began := time.Now()
	g, err := run(buildCtx, end.Sub(start), end, sel)
	s.metrics.BuildDuration.Observe(time.Since(began).Seconds())
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			s.metrics.BuildRejected.WithLabelValues("timeout").Inc()
			// Every nested deadline surfaces as DeadlineExceeded; the cause
			// names the budget that ran out in the server-side log. The
			// response still carries only the static message.
			if cause := context.Cause(buildCtx); cause != nil && !errors.Is(err, cause) {
				err = fmt.Errorf("%w: %w", cause, err)
			}
			return nil, build.NewError(build.ReasonTimeout, "build timeout", err)
		}
		return nil, err
	}
	return g, nil
}

// Causes stamped on this package's own timeout contexts.
var (
	errBuildTimeout  = errors.New("build exceeded --build-timeout")
	errReadyzTimeout = errors.New("readiness probe exceeded --api-timeout")
)

// parseStorageGraphRequest delegates to the shared kubegraph.ParseStorageValues
// and maps a *kubegraph.ParseError to the HTTP 400 response exactly as
// parseGraphRequest does.
func (s *Server) parseStorageGraphRequest(c *gin.Context) (kubegraph.StorageRequest, error) {
	req, err := kubegraph.ParseStorageValues(c.Request.URL.Query())
	if err != nil {
		writeParseError(c, err)
		return kubegraph.StorageRequest{}, err
	}
	return req, nil
}

// parseK8sGraphRequest delegates to the shared kubegraph.ParseK8sValues and
// maps a *kubegraph.ParseError to the HTTP 400 response exactly as
// parseGraphRequest does.
func (s *Server) parseK8sGraphRequest(c *gin.Context) (kubegraph.K8sRequest, error) {
	req, err := kubegraph.ParseK8sValues(c.Request.URL.Query())
	if err != nil {
		writeParseError(c, err)
		return kubegraph.K8sRequest{}, err
	}
	return req, nil
}

// ----- /livez, /readyz ------------------------------------------------------

// handleLivez is the liveness probe.
//
//	@Summary	Liveness
//	@Tags		health
//	@Produce	plain
//	@Success	200	{string}	string	"ok"
//	@Router		/livez [get]
func (s *Server) handleLivez(c *gin.Context) {
	c.String(http.StatusOK, "ok")
}

// handleReadyz is the readiness probe — issues an upstream `up{}` query under
// --api-timeout. Probe failure → 503 Service Unavailable (k8s probe convention).
//
//	@Summary	Readiness
//	@Description	Returns 200 only when an `up{}` probe against every configured upstream backend succeeds within --api-timeout. With no routing table configured there is exactly one implicit backend, so the behaviour is unchanged.
//	@Tags		health
//	@Produce	plain
//	@Success	200	{string}	string	"ok"
//	@Failure	503	{object}	errorBody
//	@Router		/readyz [get]
func (s *Server) handleReadyz(c *gin.Context) {
	probeCtx, cancel := context.WithTimeoutCause(c.Request.Context(), s.cfg.APITimeout, errReadyzTimeout)
	defer cancel()

	err := s.probeUpstream(probeCtx)
	if err != nil {
		// /readyz is unauthenticated; the raw upstream error embeds the internal
		// VictoriaMetrics URL/host/IP. Return a static message and keep the
		// detail server-side (the promql client already logs it at Error level).
		//
		// A routed deployment appends the BACKEND NAMES that did not answer —
		// operator-chosen labels from the operator's own routing file, never a
		// URL, host, or IP. With several upstreams, "upstream probe failed" is
		// not actionable on its own.
		message := "upstream probe failed"
		if probeErr, ok := errors.AsType[*promql.ProbeError](err); ok && len(probeErr.Failed) > 0 {
			message += ": " + strings.Join(probeErr.Failed, ", ")
		}
		s.logger.WarnContext(c.Request.Context(), "readyz upstream probe failed",
			"err", err, "cause", context.Cause(probeCtx))
		writeError(c, http.StatusServiceUnavailable, "upstream_unreachable", message)
		return
	}
	c.String(http.StatusOK, "ok")
}

// probeUpstream asks every configured backend whether it is reachable.
//
// A *promql.Router satisfies promql.Prober and probes all of its backends
// concurrently within the one budget, reporting every one that did not answer.
// Anything else — a plain *promql.Client, a mock — falls back to the single
// up{} query this endpoint has always issued.
func (s *Server) probeUpstream(ctx context.Context) error {
	if prober, ok := s.prom.(promql.Prober); ok {
		return prober.ProbeAll(ctx, s.clk.Now().UTC())
	}
	_, err := s.prom.Instant(ctx, string(promql.QUpProbe),
		promql.Render(promql.QUpProbe, 0, promql.LabelKeys{}, promql.Selector{}), s.clk.Now().UTC())
	return err
}

// ----- request parsing ------------------------------------------------------

type graphRequest struct {
	start time.Time
	end   time.Time
	scope graph.Scope
	sel   promql.Selector
}

// parseGraphRequest delegates parsing to the shared kubegraph.ParseValues (the
// single source of truth for the /v1/graph request contract, also used by
// Engine.BuildFromValues), then maps a *kubegraph.ParseError to the existing
// HTTP 400 response with its stable reason code.
func (s *Server) parseGraphRequest(c *gin.Context) (graphRequest, error) {
	req, err := kubegraph.ParseValues(c.Request.URL.Query())
	if err != nil {
		writeParseError(c, err)
		return graphRequest{}, err
	}
	return graphRequest{
		start: req.Start,
		end:   req.End,
		scope: req.Scope,
		sel:   req.Selector,
	}, nil
}

// writeParseError maps a request-parse failure to the 400 response: a
// *kubegraph.ParseError carries its stable reason code, anything else is the
// generic invalid_request.
func writeParseError(c *gin.Context, err error) {
	if pe, ok := errors.AsType[*kubegraph.ParseError](err); ok {
		writeError(c, http.StatusBadRequest, pe.Reason, pe.Message)
		return
	}
	writeError(c, http.StatusBadRequest, "invalid_request", err.Error())
}

// ----- response helpers -----------------------------------------------------

func (s *Server) writeJSON(c *gin.Context, body any, format string) {
	start := time.Now()
	raw, err := json.Marshal(body)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "encode", err.Error())
		return
	}
	s.metrics.SerialiseDuration.WithLabelValues(format).Observe(time.Since(start).Seconds())
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
}
