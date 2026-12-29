package promql

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/prometheus/common/model"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"
)

// RouterMetrics is the OPTIONAL upgrade interface a Metrics implementation may
// satisfy to receive routing observations. It is deliberately separate from
// Metrics rather than an extension of it: Metrics is exported and an embedder
// may implement it, so widening it would be a breaking change. The router
// type-asserts for this interface and no-ops when it is absent.
//
// The pre-existing kube_state_graph_upstream_query_* metrics keep their label
// sets — adding a `backend` label to an established self-metric is a contract
// change — so per-backend detail lives here instead.
type RouterMetrics interface {
	// SetBackends records the live routing table's backends by name. The
	// count feeds the backend gauge; the names let a recorder pre-create the
	// per-backend failure counter at zero, so "no failures" is visible as a
	// zero series rather than as an absent one.
	SetBackends(names []string)
	// IncBackendQueryFailure increments the failure counter for one backend.
	IncBackendQueryFailure(backend string)
	// IncBackendConfigReload increments the reload counter, labelled by
	// result ("ok", "error", or "unchanged").
	IncBackendConfigReload(result string)
}

// Reload results recorded through RouterMetrics.IncBackendConfigReload. They
// are metric label VALUES, so they are constants rather than free strings.
const (
	ReloadResultOK        = "ok"
	ReloadResultError     = "error"
	ReloadResultUnchanged = "unchanged"
)

// routerMetricsOf returns m as a RouterMetrics when it satisfies the optional
// upgrade, and a no-op otherwise. A nil Metrics, or one implementing only the
// two required methods, yields the no-op.
func routerMetricsOf(m Metrics) RouterMetrics {
	if rm, ok := m.(RouterMetrics); ok && rm != nil {
		return rm
	}
	return noopRouterMetrics{}
}

type noopRouterMetrics struct{}

func (noopRouterMetrics) SetBackends([]string)          {}
func (noopRouterMetrics) IncBackendQueryFailure(string) {}
func (noopRouterMetrics) IncBackendConfigReload(string) {}

// siblingCancelled reports whether a fan-out leg's err is only the group
// cancellation another leg's failure caused: a context error while the group
// context has ended and the caller's has not. A deadline on the caller's own
// context is not one — it cut every leg off and each still counts.
func siblingCancelled(ctx, gctx context.Context, err error) bool {
	return ctx.Err() == nil && gctx.Err() != nil && isContextErr(err)
}

// mergeVectors folds the per-backend results of one fan-out into a single
// vector.
//
// parts MUST already be in ascending backend-name order; the caller holds that
// order because Table keeps its backends sorted. Concatenation follows that
// order and a sample whose label set was already contributed is DROPPED, so a
// series held by two backends contributes exactly once and the surviving copy
// is the lexically-smallest backend's.
//
// De-duplication is required for correctness, not tidiness: several readers sum
// across contributing series — the service-graph request and failure totals
// most visibly — so a series present in two backends would multiply an edge's
// rate and error_rate by the number of backends holding it. A catch-all backend
// sitting alongside a per-zone one makes that overlap ordinary.
//
// With keepMax a duplicate carrying a GREATER value replaces the kept copy at
// the first copy's position. It is set where the value is the series'
// last-sample timestamp (valueIsLastSeen): the ALERTS family and
// kube_pod_container_info. Two stores holding one alert (HA vmalert writing to
// both) must yield the later one, or a stalled remote write into the first
// store would show a still-firing alert as last seen long ago; two stores
// holding one container image must yield the later one, or a stale copy would
// lose to the image it replaced. The reader could fix neither, because the
// second copy never reaches it. The maximum is order-free, so the result stays
// deterministic. The kept sample is swapped, never written to: a cached
// vector's samples are shared.
//
// For ALERTS the rule follows the FAMILY, so a caller-declared label query
// (Router.QueryLabels) naming the alerts family gets it too. That is harmless:
// a label-values lookup reads the label set, which two duplicates share by
// definition, and never the value.
//
// The result is a pure function of the value SETS returned, never of response
// arrival order, which is what keeps the serialised response body
// byte-deterministic.
//
// When exactly one part carries samples — every single-backend deployment, and
// every zone-restricted query — there is nothing to de-duplicate against: one
// store answers an instant vector with distinct label sets. That part is
// returned as-is (it is already the caller's own slice header, handed out by
// the guard), and a fresh slice is allocated only when a nil sample has to be
// dropped. It is never filtered in place: a cached vector's backing array is
// shared with every other reader.
//
// Across several parts a hash only proposes a duplicate; Metric.Equal confirms
// it, so two distinct series whose hashes collide both survive.
func mergeVectors(parts []model.Vector, keepMax bool) (model.Vector, int) {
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
	if total == 0 {
		return model.Vector{}, 0
	}
	if only >= 0 {
		return withoutNilSamples(parts[only]), 0
	}

	out := make(model.Vector, 0, total)
	seen := newSeenIndex(total)
	conflicts := 0
	for _, part := range parts {
		for _, s := range part {
			if s == nil {
				continue
			}
			fp := s.Metric.FastFingerprint()
			if i, dup := seen.find(fp, s.Metric, out); dup {
				// A duplicate carrying a DIFFERENT value is a genuine data
				// ambiguity — two stores disagreeing about one series. Keeping
				// the first (lexically-smallest backend) is deterministic;
				// counting it makes the disagreement visible without turning a
				// benign scrape overlap into an outage.
				if out[i].Value != s.Value {
					conflicts++
					if keepMax && s.Value > out[i].Value {
						out[i] = s
					}
				}
				continue
			}
			seen.add(fp, len(out))
			out = append(out, s)
		}
	}
	return out, conflicts
}

// withoutNilSamples returns v unchanged when it holds no nil sample, and
// otherwise a NEW vector without them; v itself is never written to. A vector
// holding only nils yields the empty, non-nil vector every merge returns.
func withoutNilSamples(v model.Vector) model.Vector {
	first := slices.Index(v, nil)
	if first < 0 {
		return v
	}
	out := make(model.Vector, first, len(v)-1)
	copy(out, v[:first])
	for _, s := range v[first+1:] {
		if s != nil {
			out = append(out, s)
		}
	}
	return out
}

// seenIndex maps a label-set hash to the positions in the merged vector of the
// series carrying it. The first position per hash lives in a flat map; a hash
// shared by DISTINCT series (a collision, confirmed by Metric.Equal) spills
// into more, which stays nil in every ordinary merge.
type seenIndex struct {
	first map[model.Fingerprint]int
	more  map[model.Fingerprint][]int
}

func newSeenIndex(n int) *seenIndex {
	return &seenIndex{first: make(map[model.Fingerprint]int, n)}
}

// find returns the position of the series in out whose label set equals m.
func (s *seenIndex) find(fp model.Fingerprint, m model.Metric, out model.Vector) (int, bool) {
	i, ok := s.first[fp]
	if !ok {
		return 0, false
	}
	if out[i].Metric.Equal(m) {
		return i, true
	}
	for _, j := range s.more[fp] {
		if out[j].Metric.Equal(m) {
			return j, true
		}
	}
	return 0, false
}

// add records that the series at position i of the merged vector hashes to fp.
func (s *seenIndex) add(fp model.Fingerprint, i int) {
	if _, ok := s.first[fp]; !ok {
		s.first[fp] = i
		return
	}
	if s.more == nil {
		s.more = make(map[model.Fingerprint][]int)
	}
	s.more[fp] = append(s.more[fp], i)
}

// fanoutQuerier is the Querier a Router hands to one build. It closes over a
// single immutable table snapshot, so a reload cannot change which backends
// this build's queries reach.
type fanoutQuerier struct {
	table   *Table
	clients map[string]Querier // backend name → client
	az      []string
	metrics Metrics
}

// Instant resolves the query's family from the hardcoded classification
// table, then dispatches through issue. An unclassified name fails here
// rather than silently reaching no store — QueryLabels never takes this
// path, because it supplies the family itself.
func (f *fanoutQuerier) Instant(ctx context.Context, name, query string, ts time.Time) (model.Vector, error) {
	fam, ok := FamilyOf(Query(name))
	if !ok {
		// Unreachable for code in this repository — the completeness test makes
		// every Query constant carry a family — but a caller passing an
		// arbitrary name must fail loudly rather than silently reach no store.
		return nil, fmt.Errorf("prom query %s: no upstream family declared for this query", name)
	}
	return f.issue(ctx, fam, name, query, ts)
}

// issue sends one query to the backends that must answer family fam and merges
// their answers row by row. Instant and QueryLabels share it, so a change to
// merge semantics moves both paths.
func (f *fanoutQuerier) issue(ctx context.Context, fam Family, name, query string, ts time.Time) (model.Vector, error) {
	parts, err := f.ask(ctx, fam, name, query, ts)
	if err != nil {
		return nil, err
	}
	merged, conflicts := mergeVectors(parts, valueIsLastSeen(fam, Query(name)))
	if conflicts > 0 {
		slog.DebugContext(ctx, "upstream backends disagreed about a series value",
			"query_name", name,
			"family", string(fam),
			"conflicts", conflicts,
		)
	}
	return merged, nil
}

// issueWhole is issue for a query whose rows are only meaningful together, such
// as sums beside the count they are divided by. Two backends that cover
// different parts of the window would each contribute rows to a merge, and a sum
// of one over the count of the other is no figure of either, so one backend
// supplies the whole answer: the first by name whose rows answers accepts.
func (f *fanoutQuerier) issueWhole(ctx context.Context, fam Family, name, query string, ts time.Time, answers func(model.Vector) bool) (model.Vector, error) {
	parts, err := f.ask(ctx, fam, name, query, ts)
	if err != nil {
		return nil, err
	}
	for _, part := range parts {
		rows := withoutNilSamples(part)
		if answers(rows) {
			return rows, nil
		}
	}
	return model.Vector{}, nil
}

// ask selects the backends that must answer family fam, issues the IDENTICAL
// query string to each, and returns their answers in ascending backend-name
// order, none when no backend is selected.
//
// The query string is never rewritten per backend: routing decides WHICH store
// is asked, the rendered selector decides WHAT it returns, and the two compose
// rather than substitute for one another.
func (f *fanoutQuerier) ask(ctx context.Context, fam Family, name, query string, ts time.Time) ([]model.Vector, error) {
	selected := f.selectFor(ctx, fam, name)
	if len(selected) == 0 {
		return nil, nil
	}
	parts, err := fanout(ctx, f, selected, opInstant, name, func(ctx context.Context, q Querier, backend string) (model.Vector, error) {
		return instantVia(ctx, q, backend, name, query, ts)
	})
	if err != nil {
		// Fail closed. A partial fan-out result is indistinguishable from a
		// smaller estate: missing pods lose their edges, the connectivity prune
		// then removes their nodes, claims and aggregates, and the response is
		// a plausible, smaller, WRONG graph. Legs the builder already treats as
		// optional keep degrading at their own level.
		return nil, err
	}
	markFanout(ctx, len(selected))
	return parts, nil
}

// selectFor returns the backends that must answer family fam for this
// querier's zones. An empty selection is logged here and answered with an
// empty result by the caller.
func (f *fanoutQuerier) selectFor(ctx context.Context, fam Family, name string) []Backend {
	selected := f.table.Select(fam, f.az)
	if len(selected) > 0 {
		return selected
	}
	// Two different situations reach here, and they deserve different log
	// levels.
	//
	// An OPTIONAL family served by no backend at all is the documented
	// normal state — the operator chose not to declare an alerting store,
	// the leg contributes nothing, and every build is expected to land
	// here. Warning on it once per build per query would train the
	// operator to ignore the level. Debug.
	//
	// Anything else is a requested zone no backend declares: a required
	// family that IS served, just not for this zone. An empty filtered
	// result is a legitimate empty graph rather than an error, so it still
	// returns an empty result — but it is otherwise indistinguishable from
	// an estate that genuinely holds nothing, so it warns.
	if fam.Optional() && len(f.table.Select(fam, nil)) == 0 {
		slog.DebugContext(ctx, "optional upstream family is served by no backend",
			"query_name", name,
			"family", string(fam),
		)
		return nil
	}
	slog.WarnContext(ctx, "no upstream backend serves this query for the requested zones",
		"query_name", name,
		"family", string(fam),
		"az", f.az,
	)
	return nil
}

// fanout issues one call per selected backend and returns the results in
// selection order (ascending backend name). Any backend error fails the whole
// fan-out, naming the backend; a leg cancelled only because a sibling failed
// is not counted as that backend's failure. op prefixes its own errors.
func fanout[T any](ctx context.Context, f *fanoutQuerier, selected []Backend, op, name string, call func(ctx context.Context, q Querier, backend string) (T, error)) ([]T, error) {
	parts := make([]T, len(selected))
	g, gctx := errgroup.WithContext(ctx)
	// The limit is the selection size, so the fan-out adds no unbounded
	// concurrency of its own. Zone restriction usually resolves this to one or
	// two backends; the build deadline remains the real ceiling.
	g.SetLimit(len(selected))
	for i, b := range selected {
		g.Go(func() error {
			q, ok := f.clients[b.Name()]
			if !ok {
				return fmt.Errorf("%s %s: backend %q has no client", op, name, b.Name())
			}
			out, err := call(gctx, q, b.Name())
			if err != nil {
				// gctx ends while ctx lives only because a sibling failed; that
				// sibling is the failing backend and is counted on its own.
				if !siblingCancelled(ctx, gctx, err) {
					routerMetricsOf(f.metrics).IncBackendQueryFailure(b.Name())
				}
				// Naming the backend is the whole point: with six upstreams,
				// "upstream unreachable" is not actionable.
				return fmt.Errorf("backend %q: %w", b.Name(), err)
			}
			parts[i] = out
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return parts, nil
}

// markFanout records on the caller's span how many backends answered, when
// more than one did.
func markFanout(ctx context.Context, n int) {
	if n <= 1 {
		return
	}
	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		span.SetAttributes(attribute.Int("kube_state_graph.backend_fanout", n))
	}
}

// backendNames returns the selected backends' names, sorted — used by logs and
// by tests asserting a selection.
func backendNames(bs []Backend) []string {
	out := make([]string, len(bs))
	for i, b := range bs {
		out[i] = b.Name()
	}
	slices.Sort(out)
	return out
}
