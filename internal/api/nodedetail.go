package api

import (
	"context"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
	"github.com/akira-core/kube-state-graph/pkg/nodedetail"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// nodeDetailSerialiser names the node detail serialiser on its span.
const nodeDetailSerialiser = "node_detail"

// handleNodeDetail returns the evidence summary of one node for [start,end].
//
//	@Summary		Get the evidence summary of one node
//	@Description	For one Kubernetes node and the `[start, end]` window: how much of the time work was waiting (kernel pressure stall information, PSI) for CPU, memory and I/O, the node's usage and capacity, and for each pod that ran on it its usage, its share of the node's use, its own and its containers' waiting, its CPU throttling and how many other pods were waiting, and its ArgoCD Application (`application`) where one resolves. It is evidence, never a verdict: no field names a cause, and a waiting pod is one that was held up, not one that held up others.
//	@Description
//	@Description	**Required**: `start`, `end`, `cluster`, `az`, `env`, `node`, each of the last four with one distinct value. `cluster` is the RAW cluster name, as on `/v1/graph`; `unknown` is rejected. Every other parameter is ignored.
//	@Description
//	@Description	**Window**: `start` / `end` accept RFC 3339 or Unix seconds, at least 2 minutes apart, and, when the server runs with `--max-window`, at most that far apart. `end` is floored to the server's `--end-align` grid (default 30s) and `start` shifted equally. Figures are computed over evaluation steps whose spacing grows with the window (1 minute up to 5 hours, 5 minutes for 24 hours); the newest part of a long window, up to one step, is in no figure.
//	@Description
//	@Description	**Unknown is absent**: a figure that is not known is left out, never `null` or 0. Every ratio read from PSI sits in an object named `psi`. `psi_status`, `pod_psi_status` and `container_psi_status` say whether pressure data was `available`, `absent`, `all_zero` (pods and containers only) or `failed`. A failed read of pressure, capacity or controller data does not fail the request: it is named in `failed_inputs`. `application_labels` means a controller-label read failed, so the pods that depend on that kind have no `application`; `controllers` means no pod has an `application`.
//	@Description
//	@Description	**Fails closed** on the pod list, pod CPU, pod memory and node usage reads (502 `upstream query failed: <query>`). A node no series names is 404 `node_not_observed`; pods with no cAdvisor usage series at all are 404 `no_usage_series`. More than 1000 pods or 5000 containers is 400 `too_many_series`, never a truncated list.
//	@Tags			node
//	@Produce		json
//	@Param			start		query		string		true	"Window start. RFC 3339 or Unix seconds."	example(2026-05-01T12:00:00Z)
//	@Param			end			query		string		true	"Window end. At least 2 minutes after start. Floored to the server's --end-align grid, start shifted equally."	example(2026-05-01T13:00:00Z)
//	@Param			cluster		query		string		true	"RAW Kubernetes cluster name, not a `clusters[]` identity. `unknown` is rejected."	example(c1)
//	@Param			az			query		string		true	"Availability zone. Narrows every query and selects the backends each is sent to."	example(zone-a)
//	@Param			env			query		string		true	"Environment. Narrows every query."	example(prod)
//	@Param			node		query		string		true	"Kubernetes node name."	example(worker-1)
//	@Param			X-API-Key	header		string		false	"API key. Required when the server is started with API keys configured."
//	@Success		200			{object}	nodedetail.Body
//	@Failure		400			{object}	errorBody	"Invalid parameters or too large an answer: missing_start, missing_end, invalid_start, invalid_end, invalid_range, missing_cluster, missing_az, missing_env, missing_node, invalid_scope, too_many_series"
//	@Failure		401			{object}	errorBody	"unauthorized: missing or invalid `X-API-Key` (only when API key auth is configured)"
//	@Failure		404			{object}	errorBody	"node_not_observed: no series names the node; no_usage_series: pods are listed on it but no cAdvisor usage series matched them"
//	@Failure		500			{object}	errorBody	"internal: a server fault, such as a configured az / env label name that collides with a label the queries use"
//	@Failure		502			{object}	errorBody	"upstream: a required read failed; the message names the query and no upstream address"
//	@Failure		503			{object}	errorBody	"overloaded: the server already runs --max-inflight-builds /v1 requests. Answered at once, before any upstream query, with `Retry-After: 1`"
//	@Header			503			{string}	Retry-After	"Seconds to wait before retrying (always 1)"
//	@Failure		504			{object}	errorBody	"timeout: the request exceeded --build-timeout"
//	@Security		ApiKeyAuth
//	@Router			/v1/node-detail [get]
func (s *Server) handleNodeDetail(c *gin.Context) {
	req, err := kubegraph.ParseNodeDetailValues(c.Request.URL.Query())
	if err != nil {
		writeParseError(c, err)
		return
	}
	if !s.windowWithinCap(c, req.Start, req.End) {
		return
	}
	// As on the graph routes, one --build-timeout deadline bounds the lookup,
	// serialisation and encoding, checked between the stages.
	ctx, cancel := context.WithTimeoutCause(c.Request.Context(), s.cfg.BuildTimeout, errBuildTimeout)
	defer cancel()

	detail, err := s.resolveNodeDetail(ctx, req)
	if err != nil {
		s.mapBuildError(c, err)
		return
	}
	if err := s.stageErr(ctx); err != nil {
		s.mapBuildError(c, err)
		return
	}
	body := s.serialiseWithSpan(ctx, nodeDetailSerialiser, func() any {
		return nodedetail.Serialise(detail)
	}, attribute.Int("kube_state_graph.node_detail.pod.count", len(detail.Pods)))
	if err := s.stageErr(ctx); err != nil {
		s.mapBuildError(c, err)
		return
	}
	// A node detail is not a graph build, so neither the build nor the
	// serialise histogram observes it.
	if raw, ok := encodeJSON(c, body); ok {
		writeRawJSON(c, raw)
	}
}

// resolveNodeDetail aligns the validated window to --end-align, names the
// configured az / env labels as the builder does, and runs the lookup.
func (s *Server) resolveNodeDetail(ctx context.Context, req build.NodeDetailRequest) (build.NodeDetail, error) {
	req.Start, req.End = kubegraph.AlignWindow(req.Start, req.End, s.cfg.EndAlign)
	req.LabelKeys = promql.LabelKeys{AZ: s.cfg.AZLabel, Env: s.cfg.EnvLabel}
	req.ApplicationSource = build.ApplicationSource(s.cfg.ApplicationSource)
	detail, err := build.ResolveNodeDetail(ctx, s.nodeDetail, req)
	if err != nil {
		return build.NodeDetail{}, s.deadlineErr(ctx, err)
	}
	return detail, nil
}
