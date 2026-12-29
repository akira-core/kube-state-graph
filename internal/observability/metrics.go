package observability

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics holds the kube_state_graph_* Prometheus metrics.
type Metrics struct {
	Registry *prometheus.Registry

	BuildDuration     prometheus.Histogram
	ProjectDuration   prometheus.Histogram
	SerialiseDuration *prometheus.HistogramVec
	BuildRejected     *prometheus.CounterVec
	GraphNodeCount    *prometheus.GaugeVec
	GraphEdgeCount    *prometheus.GaugeVec
	ClustersObserved  prometheus.Gauge
	UpstreamQueryDur  *prometheus.HistogramVec
	UpstreamQueryFail *prometheus.CounterVec
	HTTPRequests      *prometheus.CounterVec
	AuthRejected      *prometheus.CounterVec

	// UpstreamQuerySeries observes how many series each successful upstream
	// query returned, by query name. Powers-of-two buckets put 65536 one bucket
	// below a memory-derived VictoriaMetrics series cap of ~67k, so an operator
	// sees a leg approaching the limit before the limit rejects it.
	UpstreamQuerySeries *prometheus.HistogramVec

	// Upstream backend routing. These are SEPARATE metrics rather than a
	// `backend` label on UpstreamQueryDur / UpstreamQueryFail: adding a label
	// to an established self-metric is a contract change that breaks every
	// dashboard and recording rule built on it.
	UpstreamBackends   prometheus.Gauge
	BackendReload      *prometheus.CounterVec
	BackendQueryFailed *prometheus.CounterVec

	// Per-store concurrency limit and query-result cache. New names, so no
	// established self-metric gains a label.
	UpstreamInflight  *prometheus.GaugeVec
	UpstreamSlotWait  *prometheus.HistogramVec
	UpstreamRetries   *prometheus.CounterVec
	QueryCacheHits    prometheus.Counter
	QueryCacheMisses  prometheus.Counter
	QueryCacheShared  prometheus.Counter
	QueryCacheEvicted prometheus.Counter
	QueryCacheTooBig  prometheus.Counter
	QueryCacheSeries  prometheus.Gauge

	// liveBackends is the live routing table's backend names, set by
	// SetBackends. Per-backend limiter series are kept only for these names
	// (see AddInflight). nil until the first SetBackends: every name is then
	// accepted. liveMu orders a check-and-write against a swap.
	liveMu       sync.RWMutex
	liveBackends map[string]struct{}

	// Build admission control (--max-inflight-builds). Unlabelled: the bound
	// is process-wide, not per route or per client.
	InflightBuilds    prometheus.Gauge
	AdmissionRejected prometheus.Counter
}

// NewMetrics registers and returns a fresh Metrics bundle.
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{
		Registry: reg,
		BuildDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "kube_state_graph_build_duration_seconds",
			Help:    "Time to build a multi-cluster graph snapshot.",
			Buckets: prometheus.DefBuckets,
		}),
		ProjectDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "kube_state_graph_project_duration_seconds",
			Help:    "Time spent applying filters and traversal over a built graph.",
			Buckets: []float64{0.0001, 0.001, 0.01, 0.1, 1},
		}),
		SerialiseDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kube_state_graph_serialise_duration_seconds",
			Help:    "Time spent encoding the response.",
			Buckets: []float64{0.0001, 0.001, 0.01, 0.1, 1},
		}, []string{"format"}),
		BuildRejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kube_state_graph_build_rejected_total",
			Help: "Builds rejected by reason.",
		}, []string{"reason"}),
		GraphNodeCount: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kube_state_graph_graph_node_count",
			Help: "Node count of the most recently built graph (per cluster, per kind).",
		}, []string{"cluster", "kind"}),
		GraphEdgeCount: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kube_state_graph_graph_edge_count",
			Help: "Edge count of the most recently built graph (per type, per cross_cluster).",
		}, []string{"type", "cross_cluster"}),
		ClustersObserved: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kube_state_graph_clusters_observed",
			Help: "Number of distinct cluster label values observed in the most recent build.",
		}),
		UpstreamQueryDur: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kube_state_graph_upstream_query_duration_seconds",
			Help:    "Upstream PromQL query duration.",
			Buckets: prometheus.DefBuckets,
		}, []string{"query"}),
		UpstreamQueryFail: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kube_state_graph_upstream_query_failures_total",
			Help: "Upstream PromQL query failures by query name.",
		}, []string{"query"}),
		UpstreamQuerySeries: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kube_state_graph_upstream_query_result_series",
			Help:    "Series returned per successful upstream PromQL query, by query name.",
			Buckets: prometheus.ExponentialBuckets(1024, 2, 11), // 1024 … 1048576
		}, []string{"query"}),
		HTTPRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kube_state_graph_http_requests_total",
			Help: "HTTP requests by path and status.",
		}, []string{"path", "status"}),
		AuthRejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kube_state_graph_auth_rejected_total",
			Help: "API-key authentication rejections by reason (missing | invalid).",
		}, []string{"reason"}),
		UpstreamBackends: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kube_state_graph_upstream_backends",
			Help: "Number of upstream backends in the live routing table.",
		}),
		BackendReload: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kube_state_graph_backend_config_reload_total",
			Help: "Routing-table reload attempts by result (ok | error | unchanged).",
		}, []string{"result"}),
		BackendQueryFailed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kube_state_graph_backend_query_failures_total",
			Help: "Upstream PromQL query failures by backend.",
		}, []string{"backend"}),
		UpstreamInflight: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kube_state_graph_upstream_inflight",
			Help: "Upstream PromQL queries currently in flight, by the backend they were routed through.",
		}, []string{"backend"}),
		UpstreamSlotWait: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kube_state_graph_upstream_slot_wait_seconds",
			Help:    "Time an upstream query waited for its backend store's concurrency slot.",
			Buckets: []float64{0.001, 0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
		}, []string{"backend"}),
		UpstreamRetries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kube_state_graph_upstream_retries_total",
			Help: "Upstream PromQL queries sent again after the store answered 429 Too Many Requests, by the backend they were routed through.",
		}, []string{"backend"}),
		QueryCacheHits: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kube_state_graph_query_cache_hits_total",
			Help: "Upstream queries answered from the in-process query-result cache.",
		}),
		QueryCacheMisses: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kube_state_graph_query_cache_misses_total",
			Help: "Upstream queries not found in the query-result cache.",
		}),
		QueryCacheShared: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kube_state_graph_query_cache_coalesced_total",
			Help: "Cache misses that waited on an identical in-flight upstream query instead of issuing their own.",
		}),
		QueryCacheEvicted: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kube_state_graph_query_cache_evictions_total",
			Help: "Query-result cache entries evicted to fit the series budget.",
		}),
		QueryCacheTooBig: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kube_state_graph_query_cache_oversized_total",
			Help: "Upstream results not cached because one of them costs more than the whole query-result cache budget.",
		}),
		QueryCacheSeries: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kube_state_graph_query_cache_series",
			Help: "Series currently resident in the query-result cache.",
		}),
		InflightBuilds: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kube_state_graph_inflight_builds",
			Help: "Graph requests (/v1/*) currently admitted by the --max-inflight-builds bound.",
		}),
		AdmissionRejected: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kube_state_graph_admission_rejected_total",
			Help: "Graph requests (/v1/*) answered 503 overloaded because the --max-inflight-builds bound was reached.",
		}),
	}

	reg.MustRegister(
		m.BuildDuration,
		m.ProjectDuration,
		m.SerialiseDuration,
		m.BuildRejected,
		m.GraphNodeCount,
		m.GraphEdgeCount,
		m.ClustersObserved,
		m.UpstreamQueryDur,
		m.UpstreamQueryFail,
		m.UpstreamQuerySeries,
		m.HTTPRequests,
		m.AuthRejected,
		m.UpstreamBackends,
		m.BackendReload,
		m.BackendQueryFailed,
		m.UpstreamInflight,
		m.UpstreamSlotWait,
		m.UpstreamRetries,
		m.QueryCacheHits,
		m.QueryCacheMisses,
		m.QueryCacheShared,
		m.QueryCacheEvicted,
		m.QueryCacheTooBig,
		m.QueryCacheSeries,
		m.InflightBuilds,
		m.AdmissionRejected,
	)
	// The reload results are a closed set, so every one is materialised at
	// zero: a reload counter that appears only after the first failure gives
	// an alert nothing to compare against.
	for _, result := range []string{"ok", "error", "unchanged"} {
		m.BackendReload.WithLabelValues(result)
	}
	return m
}
