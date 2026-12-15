package promql

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/prometheus/common/model"
)

// ErrRangeUnsupported is returned, wrapped and naming the backend, when a range
// query reaches a client that cannot issue one: a consumer-supplied client
// factory may yield a plain Querier, which keeps serving instant queries.
var ErrRangeUnsupported = errors.New("client does not support range queries")

// Range is the evaluation grid of a range query: points at Start, Start+Step,
// … up to End. It is sent upstream unchanged — never aligned, rounded or
// defaulted.
type Range struct {
	Start time.Time
	End   time.Time
	Step  time.Duration
}

// validate rejects a range no store should be asked for.
func (r Range) validate() error {
	switch {
	case r.Start.IsZero():
		return errors.New("range start is required")
	case r.End.IsZero():
		return errors.New("range end is required")
	case !r.End.After(r.Start):
		return errors.New("range end must be after its start")
	case r.Step < time.Second:
		return fmt.Errorf("range step %s is below 1s", r.Step)
	}
	return nil
}

// AlignRange floors start and end to step's grid, counted from the Unix epoch.
// A step below one second returns both instants unchanged. It never rejects:
// a pair that flooring makes equal is returned as-is for the caller's own
// validation to refuse.
func AlignRange(start, end time.Time, step time.Duration) (time.Time, time.Time) {
	if step < time.Second {
		return start, end
	}
	return floorToGrid(start, step), floorToGrid(end, step)
}

// floorToGrid floors t to a multiple of grid from the Unix epoch, also for a
// pre-epoch instant (floor, not truncation toward zero). A whole-second grid
// is floored in Unix seconds, which hold every instant; UnixNano would wrap
// outside the years 1678 to 2262. The result carries no monotonic reading.
func floorToGrid(t time.Time, grid time.Duration) time.Time {
	if grid%time.Second == 0 {
		g := int64(grid / time.Second)
		secs := t.Unix() // floors: Nanosecond() is never negative
		rem := secs % g
		if rem < 0 {
			rem += g
		}
		return time.Unix(secs-rem, 0).In(t.Location())
	}
	rem := t.UnixNano() % int64(grid)
	if rem < 0 {
		rem += int64(grid)
	}
	return t.Round(0).Add(-time.Duration(rem))
}

// RangeQuerier is the OPTIONAL capability a client offers to issue a range
// query. *Client implements it. The per-store guard does not: the router sends
// a range leg to the guard's unexported range path, which needs the client the
// guard wraps to be a RangeQuerier, so a ClientFactory must return a client
// with range support (not a Guard of one) for range queries to work.
//
// It is a separate interface rather than a widening of Querier, so every
// existing mock and embedder implementation keeps compiling and keeps serving
// instant queries.
type RangeQuerier interface {
	QueryRange(ctx context.Context, name, query string, r Range) (model.Matrix, error)
}

var (
	_ RangeQuerier = (*Client)(nil)
)

// RangeQuery is one routed range read of a node-usage query.
type RangeQuery struct {
	// Query is one of the eight node-usage queries (IsNodeUsageQuery).
	Query Query
	// Window is the rollup lookback each point is evaluated over: a whole number
	// of seconds, at least 1 s.
	Window time.Duration
	// LabelKeys names the az / env labels; the zero value means the defaults.
	LabelKeys LabelKeys
	// Selector carries the az / env / cluster values. Its AZ values also
	// select the backends.
	Selector Selector
	// Node is the one node every rendered query is restricted to. Required.
	Node string
	// Range is the evaluation grid.
	Range Range
}

// QueryRange renders req with RenderNodeUsage and issues it to the backends
// serving its family (narrowed to the selector's zones), under the same
// selection, fail-closed and unmatched-zone rules as an instant query. Results
// are merged first-wins per label set, ignoring the metric name.
//
// It accepts only the eight node-usage queries: every other query renders an
// instant rollup or nothing, so there is no well-defined range form of it.
// Validation fails before any upstream call.
func (r *Router) QueryRange(ctx context.Context, req RangeQuery) (model.Matrix, error) {
	name := string(req.Query)
	if !IsNodeUsageQuery(req.Query) {
		return nil, fmt.Errorf("prom range query %s: not a node usage query", name)
	}
	if req.Node == "" {
		return nil, fmt.Errorf("prom range query %s: node is required", name)
	}
	if req.Window < time.Second || req.Window%time.Second != 0 {
		return nil, fmt.Errorf("prom range query %s: window %s must be a whole number of seconds, at least 1s", name, req.Window)
	}
	if err := req.Range.validate(); err != nil {
		return nil, fmt.Errorf("prom range query %s: %w", name, err)
	}
	fam, ok := FamilyOf(req.Query)
	if !ok {
		return nil, fmt.Errorf("prom range query %s: no upstream family declared for this query", name)
	}
	query, ok := RenderNodeUsage(req.Query, req.Window, req.LabelKeys, req.Selector, req.Node)
	if !ok {
		return nil, fmt.Errorf("prom range query %s: query cannot be rendered", name)
	}
	return r.querier(r.state.Load(), normaliseValues(req.Selector.AZ)).issueRange(ctx, fam, name, query, req.Range)
}

// issueRange is issue's range counterpart: the same backend selection,
// unmatched-zone Warn, fail-closed fan-out, failure counting and fan-out span
// attribute, with a matrix per leg and the first-wins matrix merge.
func (f *fanoutQuerier) issueRange(ctx context.Context, fam Family, name, query string, r Range) (model.Matrix, error) {
	selected := f.selectFor(ctx, fam, name)
	if len(selected) == 0 {
		return model.Matrix{}, nil
	}
	parts, err := fanout(ctx, f, selected, name, func(ctx context.Context, q Querier, backend string) (model.Matrix, error) {
		return rangeVia(ctx, q, backend, name, query, r)
	})
	if err != nil {
		return nil, err
	}
	merged, conflicts := mergeMatrices(parts)
	if conflicts > 0 {
		slog.DebugContext(ctx, "upstream backends disagreed about a series' points",
			"query_name", name,
			"family", string(fam),
			"conflicts", conflicts,
		)
	}
	markFanout(ctx, len(selected))
	return merged, nil
}

// rangeVia issues a range query through q: a guard takes its store's slot, a
// client offering RangeQuerier is called directly, and anything else cannot
// answer a range query.
func rangeVia(ctx context.Context, q Querier, backend, name, query string, r Range) (model.Matrix, error) {
	if g, ok := q.(*guard); ok {
		return g.queryRange(ctx, backend, name, query, r)
	}
	if rq, ok := q.(RangeQuerier); ok {
		return rq.QueryRange(ctx, name, query, r)
	}
	return nil, fmt.Errorf("prom range query %s: %w", name, ErrRangeUnsupported)
}

// mergeMatrices folds the per-backend matrices of one range fan-out into one.
//
// parts are in ascending backend-name order. A stream is identified by its
// label set WITHOUT __name__ — whether an engine keeps the name through a
// rolling function varies, and two stores of different engines holding one
// series must still yield it once. The first backend's stream wins whole: its
// points are never merged with another backend's. Distinct streams are
// concatenated in backend order. The second return counts dropped duplicates
// whose points differ from the kept stream's.
//
// When exactly one part carries streams it is returned as-is (a fresh slice
// only when a nil stream has to be dropped).
func mergeMatrices(parts []model.Matrix) (model.Matrix, int) {
	total, only := 0, -1
	for i, p := range parts {
		if len(p) == 0 {
			continue
		}
		total += len(p)
		if only == -1 {
			only = i
		} else {
			only = -2
		}
	}
	switch only {
	case -1:
		return model.Matrix{}, 0
	case -2:
	default:
		return withoutNilStreams(parts[only]), 0
	}

	out := make(model.Matrix, 0, total)
	keys := make([]model.Metric, 0, total)
	index := make(map[model.Fingerprint][]int, total)
	conflicts := 0
	for _, part := range parts {
		for _, s := range part {
			if s == nil {
				continue
			}
			key := withoutMetricName(s.Metric)
			fp := key.FastFingerprint()
			if i, dup := findStream(index[fp], keys, key); dup {
				if !samePoints(out[i], s) {
					conflicts++
				}
				continue
			}
			index[fp] = append(index[fp], len(out))
			keys = append(keys, key)
			out = append(out, s)
		}
	}
	return out, conflicts
}

// findStream returns the position among candidates whose identity equals key.
func findStream(candidates []int, keys []model.Metric, key model.Metric) (int, bool) {
	for _, i := range candidates {
		if keys[i].Equal(key) {
			return i, true
		}
	}
	return 0, false
}

// withoutMetricName returns m itself when it carries no __name__, else a copy
// without it. m is never written to: a returned stream may be shared.
func withoutMetricName(m model.Metric) model.Metric {
	if _, ok := m[model.MetricNameLabel]; !ok {
		return m
	}
	out := make(model.Metric, len(m)-1)
	for k, v := range m {
		if k != model.MetricNameLabel {
			out[k] = v
		}
	}
	return out
}

// samePoints reports whether two streams carry identical float and histogram
// points. NaN equals NaN here, so a store's NaN never reads as a disagreement.
func samePoints(a, b *model.SampleStream) bool {
	return slices.EqualFunc(a.Values, b.Values, func(x, y model.SamplePair) bool { return x.Equal(&y) }) &&
		slices.EqualFunc(a.Histograms, b.Histograms, sameHistogramPoint)
}

// sameHistogramPoint compares two histogram points. Unlike
// model.SampleHistogram.Equal it is nil-safe (a body's `"buckets":[null]`
// decodes to a nil bucket) and treats NaN as equal to NaN, like the float
// points above.
func sameHistogramPoint(x, y model.SampleHistogramPair) bool {
	if !x.Timestamp.Equal(y.Timestamp) {
		return false
	}
	a, b := x.Histogram, y.Histogram
	if a == nil || b == nil {
		return a == b
	}
	return sameFloat(a.Count, b.Count) && sameFloat(a.Sum, b.Sum) &&
		slices.EqualFunc(a.Buckets, b.Buckets, sameBucket)
}

func sameBucket(a, b *model.HistogramBucket) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Boundaries == b.Boundaries && sameFloat(a.Lower, b.Lower) &&
		sameFloat(a.Upper, b.Upper) && sameFloat(a.Count, b.Count)
}

func sameFloat(a, b model.FloatString) bool {
	return model.SampleValue(a).Equal(model.SampleValue(b))
}

// withoutNilStreams returns m unchanged when it holds no nil stream, and
// otherwise a NEW matrix without them; m itself is never written to.
func withoutNilStreams(m model.Matrix) model.Matrix {
	first := slices.Index(m, nil)
	if first < 0 {
		return m
	}
	out := make(model.Matrix, first, len(m)-1)
	copy(out, m[:first])
	for _, s := range m[first+1:] {
		if s != nil {
			out = append(out, s)
		}
	}
	return out
}
