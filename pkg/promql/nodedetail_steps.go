package promql

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/common/model"
)

// StepLabel names a step, in Unix seconds, in the answer to
// QNodeDetailMissingSteps.
const StepLabel = "step"

// maxLeftOutSpans bounds what a time list adds to a query string, which
// VictoriaMetrics limits to 16 KB. More runs than this are left to the series.
const maxLeftOutSpans = 64

// stepSpan is a run of successive steps in Unix seconds, both ends included.
type stepSpan struct{ from, to int64 }

// CountedSteps says which evaluation steps the node detail queries count. The
// zero value does not know: each query then finds them itself, by reading every
// cAdvisor CPU series of the node twice more.
type CountedSteps struct {
	known   bool
	leftOut []stepSpan // ascending, neither touching nor overlapping
}

// CountedStepsFrom reads the answer to QNodeDetailMissingSteps for the window,
// step and lookback of q. A step counts when the node has a cAdvisor CPU sample
// at both ends of its lookback, so a missing step rules out itself and the one a
// lookback later.
//
// The window is the one the answer was evaluated over, and steps after it are
// left out too: VictoriaMetrics moves an evaluation near now back by up to its
// -search.latencyOffset, by a different amount for every query, so a figure
// query may see a step the answer says nothing about.
//
// The result is the zero value when the answer does not settle every step: no
// marker row or one that names an instant after q.At or a window before it, a
// row that names no step of the grid, a lookback that ends between two steps, or
// too many separate runs.
func CountedStepsFrom(missing model.Vector, q NodeDetailQuery) CountedSteps {
	step, lookback := int64(q.Step/time.Second), int64(q.Lookback/time.Second)
	if step <= 0 || lookback%step != 0 {
		return CountedSteps{}
	}
	last, window := q.At.Unix(), int64(q.Window/time.Second)
	evaluated, ok := evaluatedAt(missing)
	if !ok || math.IsNaN(evaluated) || evaluated >= float64(last+1) || evaluated < float64(last-window) {
		return CountedSteps{}
	}
	seen := int64(math.Floor(evaluated))
	var out []int64
	for _, s := range missing {
		if s == nil || s.Metric[StepLabel] == "" {
			continue
		}
		at, err := strconv.ParseFloat(string(s.Metric[StepLabel]), 64)
		if err != nil || math.IsNaN(at) || math.Mod(at, float64(step)) != 0 {
			return CountedSteps{}
		}
		for _, t := range []int64{int64(at), int64(at) + lookback} {
			if seen-window <= t && t <= last {
				out = append(out, t)
			}
		}
	}
	for t := (seen/step + 1) * step; t <= last; t += step {
		out = append(out, t)
	}
	spans := joinSteps(out, step)
	if len(spans) > maxLeftOutSpans {
		return CountedSteps{}
	}
	return CountedSteps{known: true, leftOut: spans}
}

// evaluatedAt is the instant a store evaluated its missing steps at, which the
// row without a step carries.
func evaluatedAt(missing model.Vector) (float64, bool) {
	for _, s := range missing {
		if s != nil && s.Metric[StepLabel] == "" {
			return float64(s.Value), true
		}
	}
	return 0, false
}

// joinSteps folds steps, in any order, into runs. It sorts its argument.
func joinSteps(steps []int64, step int64) []stepSpan {
	slices.Sort(steps)
	var out []stepSpan
	for _, t := range steps {
		if n := len(out); n > 0 && t <= out[n-1].to+step {
			out[n-1].to = t
			continue
		}
		out = append(out, stepSpan{t, t})
	}
	return out
}

// missingSteps lists the steps with no cAdvisor CPU sample in the probe before
// them, one row each, beside a row without a step that carries the instant the
// store evaluated at. It reaches one lookback before the window, where the first
// steps' lookbacks begin, so one read of the series covers both ends of every
// lookback.
func (e nodeDetailExpr) missingSteps() string {
	return fmt.Sprintf(`count_over_time(count_values("%s", vector(time()) unless on() %s)[%s:%s]) or vector(time())`,
		StepLabel, e.sampled(""), e.reach, e.step)
}

// counted keeps expr at the steps that count.
func (e nodeDetailExpr) counted(expr string) string {
	switch {
	case !e.steps.known:
		return fmt.Sprintf(`(%s) and on() %s`, expr, e.seen())
	case len(e.steps.leftOut) == 0:
		return fmt.Sprintf(`(%s)`, expr)
	}
	spans := make([]string, 0, len(e.steps.leftOut))
	for _, s := range e.steps.leftOut {
		spans = append(spans, fmt.Sprintf(`vector(time()) >= %d <= %d`, s.from, s.to))
	}
	return fmt.Sprintf(`(%s) unless on() (%s)`, expr, strings.Join(spans, " or "))
}

// sampled is non-empty at a step where some cAdvisor CPU series of the node has
// a sample in the probe before it.
func (e nodeDetailExpr) sampled(offset string) string {
	return fmt.Sprintf(`count(last_over_time(%s[%s]%s))`,
		e.selector(string(QContainerCPUUsage), ""), observedProbe, offset)
}

// seen is non-empty at a step only when the node was sampled at both ends of
// the lookback: the first step after a scrape gap has no earlier sample to
// measure from.
func (e nodeDetailExpr) seen() string {
	return fmt.Sprintf(`(%s and on() %s)`, e.sampled(""), e.sampled(" offset "+e.lookback))
}

// countedAny reports whether an answer has more than its raw counter, which a
// store returns without having counted a step.
func countedAny(rows model.Vector) bool {
	return slices.ContainsFunc(rows, func(s *model.Sample) bool {
		return s.Metric[SignalLabel] != SignalCounterMax
	})
}

// issueAgreed is issue for the missing steps, which are applied to every store
// alike: when the selected stores do not all name the same ones there is no
// answer. Of equal answers the one evaluated earliest is returned, because the
// steps after it were not seen in every store.
func (f *fanoutQuerier) issueAgreed(ctx context.Context, fam Family, name, query string, ts time.Time) (model.Vector, error) {
	parts, err := f.ask(ctx, fam, name, query, ts)
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return model.Vector{}, nil
	}
	earliest := parts[0]
	for _, part := range parts[1:] {
		if !slices.Equal(namedSteps(earliest), namedSteps(part)) {
			slog.DebugContext(ctx, "upstream backends differ in the steps they hold a node's samples for", "query_name", name)
			return model.Vector{}, nil
		}
		at, _ := evaluatedAt(part)
		if first, _ := evaluatedAt(earliest); at < first {
			earliest = part
		}
	}
	return withoutNilSamples(earliest), nil
}

func namedSteps(rows model.Vector) []model.LabelValue {
	out := make([]model.LabelValue, 0, len(rows))
	for _, s := range withoutNilSamples(rows) {
		out = append(out, s.Metric[StepLabel])
	}
	slices.Sort(out)
	return out
}
