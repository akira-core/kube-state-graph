package build

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/prometheus/common/model"
	"golang.org/x/sync/errgroup"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// NodeUsageQuerier is the upstream seam ResolveNodePodUsage reads through:
// one routed label query for pod discovery and routed range queries for the
// cAdvisor usage and pressure series. *promql.Router satisfies it.
type NodeUsageQuerier interface {
	QueryLabels(ctx context.Context, req promql.LabelQuery) ([]map[string]string, error)
	QueryRange(ctx context.Context, req promql.RangeQuery) (model.Matrix, error)
}

// Bounds and defaults of a node pod usage request.
const (
	// MaxNodeUsagePoints is the most points one series may span,
	// (End-Start)/Step + 1. It is Prometheus' per-series limit, below
	// VictoriaMetrics' default, so a request is portable across both.
	MaxNodeUsagePoints = 11000
	// DefaultNodeUsageMaxSeries is the series bound when a request sets none.
	DefaultNodeUsageMaxSeries = 1000
	// DefaultNodeUsageMinLookback is the minimum lookback when a request sets
	// none. On VictoriaMetrics rate also uses the last sample before the
	// lookback, so a cAdvisor scrape interval up to one minute does not by
	// itself leave gaps. Prometheus needs two samples inside the lookback,
	// which a one-minute interval meets only without jitter or a missed scrape.
	DefaultNodeUsageMinLookback = 2 * time.Minute
	// MaxNodeUsageMinLookback is the largest minimum lookback a request may set.
	MaxNodeUsageMinLookback = time.Hour
)

var (
	// ErrInvalidNodePodUsageRequest wraps every validation failure. A request
	// that fails validation issues no upstream query.
	ErrInvalidNodePodUsageRequest = errors.New("node pod usage: invalid request")
	// ErrNodeNotObserved reports that no kube-state-metrics row and no pod or
	// node cAdvisor series names the requested node over the range. A mistyped
	// cluster, az, env or node, a zone no backend declares, and an absent node
	// all look like this, so it is an error rather than an empty result.
	ErrNodeNotObserved = errors.New("node pod usage: no kube-state-metrics or cAdvisor series names the node over the range")
	// ErrNoUsageSeries reports that kube-state-metrics lists pods on the node
	// but neither the pod CPU nor the pod memory query matched any cAdvisor
	// series: the cAdvisor series are missing from the kubelet store or lack
	// the cluster / az / env / node labels.
	ErrNoUsageSeries = errors.New("node pod usage: kube-state-metrics lists pods on the node but no cAdvisor CPU or memory series matched")
)

// NodePodUsageRequest names one node and a time range.
type NodePodUsageRequest struct {
	// Cluster is the RAW cluster label, the value `?cluster=` takes. The
	// `unknown` bucket (series without a cluster label) is not addressable.
	Cluster string
	AZ      string
	Env     string
	Node    string
	// Start and End bound the range; both must be whole multiples of Step
	// from the Unix epoch. An unaligned instant is rejected, never moved.
	Start time.Time
	End   time.Time
	// Step is the point spacing, a whole number of seconds and at least 1 s.
	Step time.Duration
	// MinLookback is the shortest window each point is evaluated over; every
	// point uses the larger of Step and MinLookback. Zero means
	// DefaultNodeUsageMinLookback; otherwise a whole number of seconds from
	// 1 s to MaxNodeUsageMinLookback.
	MinLookback time.Duration
	// MaxSeries bounds each usage query's merged result, and each signal of a
	// pressure query on its own. It counts every pod
	// name seen over the range, pod churn included, and for the node network
	// queries every reported host interface, which on a CNI with one interface
	// per pod (Calico cali*) is about one per pod name too. Cilium's lxc* pod
	// endpoints are not returned and do not count. Zero means
	// DefaultNodeUsageMaxSeries; otherwise 1 to promql.DefaultLabelQueryLimit.
	MaxSeries int
	// LabelKeys names the az / env labels; the zero value means the defaults.
	LabelKeys promql.LabelKeys
	// ResolveApplications also resolves each discovered pod's ArgoCD
	// Application into PodUsage.Application, with the graph build's rules,
	// through routed kube-state-metrics instant queries issued beside the
	// usage legs. The querier must then also be a promql.Querier, and neither
	// label key may be namespace or pod. An upstream error on those queries
	// degrades: every Application is left empty and
	// NodePodUsage.ApplicationsDegraded is set.
	ResolveApplications bool
	// ResolvePressure also reads pressure stall ratios, of the node from
	// node_exporter and of each pod from its own cgroup, and each pod's CPU
	// throttling, through four more range queries on the same grid. A failed
	// one degrades: its series are left empty and the statuses say so.
	ResolvePressure bool
	// ApplicationSource is as on Options; the zero value means label. It
	// matters only with ResolveApplications, but an unknown value is rejected
	// either way.
	ApplicationSource ApplicationSource
}

// UsagePoint is one evaluated step of a usage series.
type UsagePoint struct {
	At    time.Time
	Value float64
}

// PodUsage is one pod name's usage on the node over the range.
type PodUsage struct {
	Namespace string
	Pod       string
	// UIDs are the distinct UIDs kube-state-metrics reported for this name on
	// the node, ascending. Empty for a pod seen only through cAdvisor.
	UIDs []string
	// HostNetwork is set when any discovered row marks the pod as using the
	// host network. Its network series are then empty: cAdvisor attributes the
	// whole node's interface traffic to such a pod.
	HostNetwork bool
	// CPUCores is the per-second CPU usage rate summed over the pod's
	// application containers. On VictoriaMetrics a step whose lookback spans a
	// container restart may read up to both incarnations' rates.
	CPUCores []UsagePoint
	// MemoryWorkingSetBytes is the sum of each application container's PEAK
	// working set within the lookback, not an instantaneous value.
	MemoryWorkingSetBytes []UsagePoint
	// NetworkReceiveBytesPerSecond and NetworkTransmitBytesPerSecond are the
	// pod sandbox's interface rates summed over its interfaces. Empty for a
	// host-network pod and for a pod seen only through cAdvisor.
	NetworkReceiveBytesPerSecond  []UsagePoint
	NetworkTransmitBytesPerSecond []UsagePoint
	// Application is the pod's ArgoCD Application, set only under
	// NodePodUsageRequest.ResolveApplications. Empty for a pod with none, for
	// a pod seen only through cAdvisor, and when the lookup degraded.
	Application string
	// Pressure is set only under NodePodUsageRequest.ResolvePressure.
	Pressure PodPressure
}

// InterfaceUsage is one host network interface's traffic.
type InterfaceUsage struct {
	Interface              string
	ReceiveBytesPerSecond  []UsagePoint
	TransmitBytesPerSecond []UsagePoint
}

// NodeUsage is the node's whole-machine usage, read from the cAdvisor root
// cgroup (`id="/"`), so it includes the kubelet and system daemons.
type NodeUsage struct {
	CPUCores []UsagePoint
	// MemoryWorkingSetBytes is the node's peak working set within each lookback.
	MemoryWorkingSetBytes []UsagePoint
	// Interfaces are the host network namespace's interfaces, by name, except
	// Cilium's lxc* pod endpoints, whose traffic is each pod's own network
	// series. They are deliberately never summed: CNI host-side interfaces
	// (cali*, cilium_*, cni0, flannel.1, tunl0, vxlan.calico) carry the same
	// pod traffic as the physical NIC, so a sum over all of them double counts.
	Interfaces []InterfaceUsage
}

// NodePodUsage is the answer to one request. Points are exactly the ones the
// upstream range query returned, ascending, with non-finite values dropped:
// none is added, interpolated, zero-filled or carried forward.
// VictoriaMetrics may itself return a zero rate over an empty window when a
// series resumes later, and repeat the previous point within its
// -search.latencyOffset of now.
type NodePodUsage struct {
	// Cluster is the composed identity `<az>-<env>-<cluster>`.
	Cluster string
	Node    string
	Start   time.Time
	End     time.Time
	Step    time.Duration
	// Lookback is the window every point was evaluated over.
	Lookback  time.Duration
	NodeUsage NodeUsage
	// Pods are ordered by namespace, then pod name.
	Pods []PodUsage
	// ApplicationsDegraded reports that the requested Application lookup
	// failed on an upstream query, so every PodUsage.Application is empty.
	ApplicationsDegraded bool
	// NodePressure and PodPressureStatus, with each PodUsage.Pressure, are set
	// only under NodePodUsageRequest.ResolvePressure; without it both statuses
	// read PressureNotRequested.
	NodePressure      NodePressure
	PodPressureStatus PressureStatus
}

// nodeUsageLegs are the eight range legs, in the fixed order the reads array
// is indexed by.
var nodeUsageLegs = [...]promql.Query{
	promql.QContainerCPUUsage,
	promql.QContainerMemoryWorkingSet,
	promql.QContainerNetworkReceive,
	promql.QContainerNetworkTransmit,
	promql.QNodeRootCPUUsage,
	promql.QNodeRootMemoryWorkingSet,
	promql.QNodeRootNetworkReceive,
	promql.QNodeRootNetworkTransmit,
}

const (
	legPodCPU = iota
	legPodMemory
	legPodReceive
	legPodTransmit
	legNodeCPU
	legNodeMemory
	legNodeReceive
	legNodeTransmit
)

// nodeUsageReads holds every leg's result. apps and appsErr are the
// Application wave's, written once by its goroutine and read after Wait.
type nodeUsageReads struct {
	rows     []map[string]string
	mats     [len(nodeUsageLegs)]model.Matrix
	apps     map[promql.NamePair]string
	appsErr  error
	pressure nodePressureReads
}

// ResolveNodePodUsage reports which pods ran on one node over [Start, End] and
// how their CPU, memory and network use moved, together with the node's own
// whole-machine use. It issues one kube_pod_info label query and eight cAdvisor
// range queries concurrently; any failure of those fails the request and no
// partial result is returned.
//
// With ResolvePressure set, four pressure range queries run beside them. An
// upstream error on one degrades to empty series and a failed status, with a
// Warn naming the query; a done context still fails the request. Pressure
// series add no pod, do not make the node observed and take no part in
// ErrNoUsageSeries, but each of their signals is held to the series bound.
//
// With ResolveApplications set, the discovered pods' Applications are resolved
// as ResolvePodApplications resolves them, at End over the discovery window
// and without its size bounds, in one to three rounds of instant queries that
// start as soon as discovery returns, beside the range legs. An upstream error
// there degrades to empty Applications and ApplicationsDegraded; a done
// context or any other error fails the request.
//
// Outcomes are checked in a fixed order: a validation failure (before any
// query); a discovery or usage query failure, a context that ended during a
// pressure query, or an exceeded series bound; ErrNodeNotObserved;
// ErrNoUsageSeries; an Application lookup failure that does not degrade;
// success, degraded or not.
func ResolveNodePodUsage(ctx context.Context, q NodeUsageQuerier, req NodePodUsageRequest) (NodePodUsage, error) {
	// Wall clock only: a monotonic reading would make the validated length and
	// the discovery window disagree with the range actually queried.
	req.Start, req.End = req.Start.Round(0), req.End.Round(0)
	p, err := req.validate()
	if err != nil {
		return NodePodUsage{}, err
	}
	if req.ResolveApplications {
		iq, ok := q.(promql.Querier)
		if !ok || iq == nil {
			return NodePodUsage{}, fmt.Errorf("%w: ResolveApplications needs a querier that is also a promql.Querier", ErrInvalidNodePodUsageRequest)
		}
		p.apps = bindZone(iq, nodeUsageSelector(req))
	}
	reads, err := readNodeUsage(ctx, q, req, p)
	if err != nil {
		return NodePodUsage{}, err
	}
	pods := discoveredPods(reads.rows)
	if err := checkNodeUsageOutcome(req, reads, len(pods)); err != nil {
		return NodePodUsage{}, err
	}
	degraded, err := settleNodeApplications(ctx, &reads)
	if err != nil {
		return NodePodUsage{}, err
	}
	out := NodePodUsage{
		Cluster:              req.AZ + "-" + req.Env + "-" + req.Cluster,
		Node:                 req.Node,
		Start:                req.Start,
		End:                  req.End,
		Step:                 req.Step,
		Lookback:             p.lookback,
		NodeUsage:            assembleNode(reads),
		Pods:                 assemblePods(pods, reads),
		ApplicationsDegraded: degraded,
	}
	reads.pressure.warn(ctx)
	assemblePressure(&out, &reads.pressure)
	return out, nil
}

// nodeUsageSelector is the request's one zone and cluster.
func nodeUsageSelector(req NodePodUsageRequest) promql.Selector {
	return promql.Selector{AZ: []string{req.AZ}, Env: []string{req.Env}, Cluster: []string{req.Cluster}}
}

// startApplicationWave starts the Application rounds for the discovered pods
// as one more member of the usage errgroup, under its context, so a failed
// usage leg cancels them. The member always returns nil: its outcome travels on
// reads and is settled after the usage checks, so an Application failure never
// cancels a usage leg. No pod, no wave.
func startApplicationWave(g *errgroup.Group, gctx context.Context, req NodePodUsageRequest, p nodeUsageParams, rows []map[string]string, reads *nodeUsageReads) {
	discovered := discoveredPods(rows)
	if len(discovered) == 0 {
		return
	}
	pairs := make([]promql.NamePair, 0, len(discovered))
	for k := range discovered {
		pairs = append(pairs, promql.NamePair{Namespace: k.namespace, Name: k.pod})
	}
	pairs = promql.SortedNamePairs(pairs)
	g.Go(func() error {
		reads.apps, reads.appsErr = resolveNodeApplications(promql.OptionalRead(gctx), req, p, pairs)
		return nil
	})
}

func resolveNodeApplications(ctx context.Context, req NodePodUsageRequest, p nodeUsageParams, pairs []promql.NamePair) (apps map[promql.NamePair]string, err error) {
	defer recoverScopedPanic(ctx, promql.QPodOwner, &err)
	return resolveApplicationsByPair(ctx, p.apps, req.End.Sub(req.Start)+p.lookback, req.End,
		Options{LabelKeys: req.LabelKeys, ApplicationSource: req.ApplicationSource}, nodeUsageSelector(req), pairs, nil)
}

// settleNodeApplications classifies the Application wave's outcome: a done
// request context fails with it, an upstream query error degrades to no
// Application at all (never the part that resolved, which could put a
// CronJob's Application on a Job that has its own) with one Warn naming the
// query, and anything else fails. The Warn carries no error chain, which can
// embed a backend URL.
func settleNodeApplications(ctx context.Context, reads *nodeUsageReads) (degraded bool, err error) {
	if reads.appsErr == nil {
		return false, nil
	}
	if cerr := ctx.Err(); cerr != nil {
		if errors.Is(reads.appsErr, cerr) {
			return false, fmt.Errorf("node pod usage: applications: %w", reads.appsErr)
		}
		return false, fmt.Errorf("node pod usage: applications: %w: %w", cerr, reads.appsErr)
	}
	if qe, ok := errors.AsType[*QueryError](reads.appsErr); ok {
		slog.WarnContext(ctx, "node pod usage: application lookup failed; continuing without applications",
			"query", qe.Query)
		reads.apps = nil
		return true, nil
	}
	return false, fmt.Errorf("node pod usage: applications: %w", reads.appsErr)
}

// readNodeUsage runs the nine legs in one errgroup: the first error cancels the
// rest. Under ResolvePressure the pressure legs join the group without ever
// failing it (see startPressureLegs). Under ResolveApplications the discovery leg also starts the
// Application wave in the same group; the wave never fails the group (see
// startApplicationWave). The series bound is checked after every leg returned,
// in the fixed leg order, the pressure legs last, so the error names the same leg whichever finished first. The node
// network legs count interfaces, and a CNI that gives each pod its own
// host-side interface (Calico cali*) makes that count grow with the pods seen
// over the range; Cilium's lxc* endpoints never leave the store.
func readNodeUsage(ctx context.Context, q NodeUsageQuerier, req NodePodUsageRequest, p nodeUsageParams) (nodeUsageReads, error) {
	var reads nodeUsageReads
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		rows, err := q.QueryLabels(gctx, discoveryQuery(req, p))
		if err != nil {
			return fmt.Errorf("node pod usage: pod discovery: %w", err)
		}
		reads.rows = rows
		if p.apps != nil {
			startApplicationWave(g, gctx, req, p, rows, &reads)
		}
		return nil
	})
	for i, query := range nodeUsageLegs {
		g.Go(func() error {
			mat, err := q.QueryRange(gctx, usageRangeQuery(req, p, query))
			if err != nil {
				return fmt.Errorf("node pod usage: %s: %w", query, err)
			}
			reads.mats[i] = mat
			return nil
		})
	}
	if req.ResolvePressure {
		startPressureLegs(g, gctx, q, req, p, &reads.pressure)
	}
	if err := g.Wait(); err != nil {
		return nodeUsageReads{}, err
	}
	if err := reads.pressure.ended(ctx); err != nil {
		return nodeUsageReads{}, err
	}
	for i, query := range nodeUsageLegs {
		if n := len(reads.mats[i]); n > p.maxSeries {
			return nodeUsageReads{}, seriesBoundError(query, n, p.maxSeries)
		}
	}
	if err := reads.pressure.checkBound(p.maxSeries); err != nil {
		return nodeUsageReads{}, err
	}
	return reads, nil
}

func seriesBoundError(query promql.Query, n, bound int) error {
	return fmt.Errorf("node pod usage: %s returned %d series, above the %d bound; every pod name (and per-pod CNI interface) seen over the range counts, so shorten the range or raise MaxSeries",
		query, n, bound)
}

// usageRangeQuery is one range leg's request: the same node, identity, grid
// and lookback for every one.
func usageRangeQuery(req NodePodUsageRequest, p nodeUsageParams, query promql.Query) promql.RangeQuery {
	return promql.RangeQuery{
		Query:     query,
		Window:    p.lookback,
		LabelKeys: req.LabelKeys,
		Selector:  nodeUsageSelector(req),
		Node:      req.Node,
		Range:     promql.Range{Start: req.Start, End: req.End, Step: req.Step},
	}
}

// discoveryQuery reads every kube_pod_info label set on the node within
// (Start - lookback, End]: the span any usage point's lookback can see, so a
// pod whose last samples precede Start still keeps its UIDs. The cluster label
// is the literal `cluster`; only the az / env keys are configurable.
func discoveryQuery(req NodePodUsageRequest, p nodeUsageParams) promql.LabelQuery {
	keys := req.LabelKeys.OrDefault()
	return promql.LabelQuery{
		Metric: string(promql.QPodInfo),
		Family: promql.FamilyKSM,
		AZ:     req.AZ,
		Filters: map[string]string{
			keys.Env:  req.Env,
			"cluster": req.Cluster,
			"node":    req.Node,
		},
		At:        req.End,
		Window:    req.End.Sub(req.Start) + p.lookback,
		LabelKeys: req.LabelKeys,
	}
}

// checkNodeUsageOutcome applies the two empty-data errors, in order. Both
// count matched series, before non-finite points are dropped.
func checkNodeUsageOutcome(req NodePodUsageRequest, reads nodeUsageReads, discovered int) error {
	if discovered == 0 {
		for _, m := range reads.mats {
			if len(m) > 0 {
				return nil
			}
		}
		return fmt.Errorf("%w (cluster %q, az %q, env %q, node %q)", ErrNodeNotObserved, req.Cluster, req.AZ, req.Env, req.Node)
	}
	if len(reads.mats[legPodCPU]) == 0 && len(reads.mats[legPodMemory]) == 0 {
		return fmt.Errorf("%w (%d pods discovered on node %q)", ErrNoUsageSeries, discovered, req.Node)
	}
	return nil
}

// nodeUsageParams are the values validation derives from a request, plus the
// bound Application querier, nil unless the request opted in.
type nodeUsageParams struct {
	lookback  time.Duration
	maxSeries int
	apps      promql.Querier
}

// validate checks the whole request before any query, so a bad value can
// never reach one leg after another leg has already been sent.
//
// The order is the design's: identity, label keys, range and step, minimum
// lookback, series bound, then the point count and the span.
func (r NodePodUsageRequest) validate() (nodeUsageParams, error) {
	checks := []func() error{r.ApplicationSource.validate, r.validateIdentity, r.validateLabelKeys, r.validateRange}
	for _, check := range checks {
		if err := check(); err != nil {
			return nodeUsageParams{}, fmt.Errorf("%w: %w", ErrInvalidNodePodUsageRequest, err)
		}
	}
	p, err := r.params()
	if err == nil {
		err = r.validateSpan(p.lookback)
	}
	if err != nil {
		return nodeUsageParams{}, fmt.Errorf("%w: %w", ErrInvalidNodePodUsageRequest, err)
	}
	return p, nil
}

func (r NodePodUsageRequest) validateIdentity() error {
	for _, f := range []struct{ name, val string }{
		{"cluster", r.Cluster}, {"az", r.AZ}, {"env", r.Env}, {"node", r.Node},
	} {
		if f.val == "" {
			return fmt.Errorf("%s is required", f.name)
		}
		if err := promql.ValidateLabelValue(f.name, f.val); err != nil {
			return err
		}
	}
	if r.Cluster == promql.ClusterUnknownValue {
		return fmt.Errorf("cluster %q is the bucket of series without a cluster label and cannot be queried", r.Cluster)
	}
	return nil
}

// validateLabelKeys reserves the labels the usage queries match on and, with
// the Application opt-in, the two the Application reads match on for every
// pod: namespace and pod. An env key `pod` would otherwise render pod="<env>"
// beside the pod alternation and leave every Application empty with no error.
// The controller families' own identity labels (replicaset, job_name, …) are
// not reserved, as on the graph build.
func (r NodePodUsageRequest) validateLabelKeys() error {
	reserved := []string{"cluster", "node"}
	if r.ResolveApplications {
		reserved = append(reserved, "namespace", "pod")
	}
	return validateLabelKeyBinding(r.LabelKeys, reserved...)
}

func (r NodePodUsageRequest) validateRange() error {
	switch {
	case r.Start.IsZero():
		return errors.New("start is required")
	case r.End.IsZero():
		return errors.New("end is required")
	case !r.End.After(r.Start):
		return errors.New("end must be after start")
	case r.Step < time.Second || r.Step%time.Second != 0:
		return fmt.Errorf("step %s must be a whole number of seconds, at least 1s", r.Step)
	case !onGrid(r.Start, r.Step):
		return fmt.Errorf("start %s is not aligned to the %s step: floor it to a multiple of the step from the Unix epoch", r.Start.UTC().Format(time.RFC3339Nano), r.Step)
	case !onGrid(r.End, r.Step):
		return fmt.Errorf("end %s is not aligned to the %s step: floor it to a multiple of the step from the Unix epoch", r.End.UTC().Format(time.RFC3339Nano), r.Step)
	}
	return nil
}

// onGrid reports whether t is a whole multiple of the whole-second step from
// the Unix epoch. It works in Unix seconds, which hold every instant, where
// UnixNano would wrap outside the years 1678 to 2262.
func onGrid(t time.Time, step time.Duration) bool {
	return t.Nanosecond() == 0 && t.Unix()%int64(step/time.Second) == 0
}

// maxSpanSeconds is the longest span, in seconds, a time.Duration holds.
const maxSpanSeconds = math.MaxInt64 / int64(time.Second)

// validateSpan bounds the points per series and keeps the range plus the
// lookback (the discovery window) inside a time.Duration. It counts in Unix
// seconds, so a span past the ~292 years a Duration holds cannot saturate
// into a smaller count.
func (r NodePodUsageRequest) validateSpan(lookback time.Duration) error {
	// time.Time.After counts from year 1 and can disagree with Unix seconds
	// near the int64 extremes, so order the Unix seconds themselves. Once
	// end is after start, a non-positive difference is the subtraction
	// overflowing int64.
	s, e := r.Start.Unix(), r.End.Unix()
	if e <= s {
		return fmt.Errorf("end %d s is not after start %d s in Unix seconds", e, s)
	}
	span := e - s
	if span <= 0 {
		return fmt.Errorf("range from %d s to %d s overflows a span in seconds", s, e)
	}
	if points := span/int64(r.Step/time.Second) + 1; points > MaxNodeUsagePoints {
		return fmt.Errorf("range spans %d points per series, above the %d bound", points, MaxNodeUsagePoints)
	}
	if span > maxSpanSeconds-int64(lookback/time.Second) {
		return fmt.Errorf("range of %d s plus the %s lookback exceeds the %d s a time.Duration holds", span, lookback, maxSpanSeconds)
	}
	return nil
}

// params validates the optional knobs and resolves their defaults.
func (r NodePodUsageRequest) params() (nodeUsageParams, error) {
	minLookback := r.MinLookback
	switch {
	case minLookback == 0:
		minLookback = DefaultNodeUsageMinLookback
	case minLookback < time.Second || minLookback%time.Second != 0 || minLookback > MaxNodeUsageMinLookback:
		return nodeUsageParams{}, fmt.Errorf("minimum lookback %s must be a whole number of seconds from 1s to %s", r.MinLookback, MaxNodeUsageMinLookback)
	}
	maxSeries := r.MaxSeries
	switch {
	case maxSeries == 0:
		maxSeries = DefaultNodeUsageMaxSeries
	case maxSeries < 0 || maxSeries > promql.DefaultLabelQueryLimit:
		return nodeUsageParams{}, fmt.Errorf("series bound %d must be from 1 to %d", r.MaxSeries, promql.DefaultLabelQueryLimit)
	}
	return nodeUsageParams{lookback: max(r.Step, minLookback), maxSeries: maxSeries}, nil
}
