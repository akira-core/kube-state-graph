package promql

import (
	"fmt"
	"time"
)

// nodeUsageRender is how one node-usage query without pressure is issued: the
// metric it reads, the fixed matchers that define its aggregation's
// population, and the aggregation wrapped around the rollup. format takes the metric name, the
// composed matchers (without braces) and the window literal, in that order.
type nodeUsageRender struct {
	metric string
	fixed  string
	format string
}

// Fixed matcher sets of the node-usage queries.
//
// The pod-level CPU and memory reads drop the pod-level cgroup series
// (`container=""`) and the pause container (`container="POD"`), which would
// otherwise count every pod twice. The pod-level network reads deliberately
// carry NO container matcher: cAdvisor reports network statistics only on the
// pod sandbox series, which is exactly what the CPU and memory exclusion drops.
// Every pod-level read requires a namespace and a pod, which also keeps the
// root cgroup (`pod=""`) out of every pod. The node reads select the root
// cgroup alone.
//
// The node network reads also leave out Cilium's host-side pod endpoints and
// its health endpoint (`lxc*`): their traffic is each pod's own network
// series, and one stream per pod endpoint would count toward the series bound.
// The interface label survives `sum by (node,interface)`, so this is a
// pushdown of the reader's own lxc* discard, not an aggregation-population
// matcher; PromQL anchors the regex, so it drops exactly the names with the
// `lxc` prefix.
const (
	podContainerSelector  = `container!="",container!="POD",namespace!="",pod!=""`
	podSandboxSelector    = `namespace!="",pod!=""`
	nodeRootSelector      = `id="/"`
	nodeRootIfaceSelector = `id="/",interface!~"lxc.*"`
)

// Aggregation templates. rate is taken per series BEFORE the sum, so a
// recreated container or sandbox (a new cgroup id, a new series) contributes
// its own rate and never a counter jump. The memory read takes each
// container's peak within the window before summing containers, so a
// container restarted inside one window counts once.
const (
	podRateFormat       = `sum by (namespace,pod) (rate(%s{%s}[%s]))`
	podMemoryFormat     = `sum by (namespace,pod) (max by (namespace,pod,container) (max_over_time(%s{%s}[%s])))`
	nodeRateFormat      = `sum by (node) (rate(%s{%s}[%s]))`
	nodeMemoryFormat    = `max by (node) (max_over_time(%s{%s}[%s]))`
	nodeIfaceRateFormat = `sum by (node,interface) (rate(%s{%s}[%s]))`
)

// nodeUsageRenders is, with nodePressureRenders, the closed set of queries the
// range path accepts. The four node-root entries are logical names mapped onto
// the same four metrics.
var nodeUsageRenders = map[Query]nodeUsageRender{
	QContainerCPUUsage:         {metric: string(QContainerCPUUsage), fixed: podContainerSelector, format: podRateFormat},
	QContainerMemoryWorkingSet: {metric: string(QContainerMemoryWorkingSet), fixed: podContainerSelector, format: podMemoryFormat},
	QContainerNetworkReceive:   {metric: string(QContainerNetworkReceive), fixed: podSandboxSelector, format: podRateFormat},
	QContainerNetworkTransmit:  {metric: string(QContainerNetworkTransmit), fixed: podSandboxSelector, format: podRateFormat},
	QNodeRootCPUUsage:          {metric: string(QContainerCPUUsage), fixed: nodeRootSelector, format: nodeRateFormat},
	QNodeRootMemoryWorkingSet:  {metric: string(QContainerMemoryWorkingSet), fixed: nodeRootSelector, format: nodeMemoryFormat},
	QNodeRootNetworkReceive:    {metric: string(QContainerNetworkReceive), fixed: nodeRootIfaceSelector, format: nodeIfaceRateFormat},
	QNodeRootNetworkTransmit:   {metric: string(QContainerNetworkTransmit), fixed: nodeRootIfaceSelector, format: nodeIfaceRateFormat},
}

// IsNodeUsageQuery reports whether q is one of the node-usage queries the
// range path accepts: the eight usage reads and the four pressure reads.
func IsNodeUsageQuery(q Query) bool {
	_, usage := nodeUsageRenders[q]
	_, pressure := nodePressureRenders[q]
	return usage || pressure
}

// RenderNodeUsage renders one node-usage query for exactly one node:
//
//	sum by (namespace,pod) (rate(container_cpu_usage_seconds_total{container!="",container!="POD",namespace!="",pod!="",az="a",env="prod",cluster="c1",node="n1"}[2m]))
//
// The matchers of every selector are composed as the query's fixed selector,
// then the request matchers its queryDims entry admits, then one exact node
// matcher. A pressure query renders several such selectors joined by `or`. ok
// is false for an empty node or a query outside the set.
//
// The cluster matcher follows the selector's rules, so the raw value
// `unknown` renders its or-absent form; ResolveNodePodUsage rejects that
// value, which keeps every leg it issues on an exact cluster match.
func RenderNodeUsage(q Query, window time.Duration, keys LabelKeys, sel Selector, node string) (string, bool) {
	if node == "" || !IsNodeUsageQuery(q) {
		return "", false
	}
	scoped := nodeMatchers(q, keys, sel, node)
	w := FormatDuration(window)
	if render, ok := nodePressureRenders[q]; ok {
		return render(scoped, w), true
	}
	r := nodeUsageRenders[q]
	return fmt.Sprintf(r.format, r.metric, r.fixed+","+scoped, w), true
}

// nodeMatchers renders the part of a one-node selector that follows the fixed
// matchers: the request matchers q admits, then the exact node matcher.
func nodeMatchers(q Query, keys LabelKeys, sel Selector, node string) string {
	matcher := `node="` + escapeLiteral(node) + `"`
	if req := sel.render(queryDims[q], keys); req != "" {
		return req + "," + matcher
	}
	return matcher
}

// matchedSelector renders metric{fixed,scoped}; fixed may be empty.
func matchedSelector(metric, fixed, scoped string) string {
	if fixed != "" {
		scoped = fixed + "," + scoped
	}
	return metric + "{" + scoped + "}"
}
