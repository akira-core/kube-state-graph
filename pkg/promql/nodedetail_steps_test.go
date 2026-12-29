package promql

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stepsAt is a missing-steps answer naming the given instants, evaluated at the
// end of atSteps.
func stepsAt(unix ...int64) model.Vector { return stepsSeenAt(float64(minute(0)+25), unix...) }

// stepsSeenAt is the same evaluated at another instant.
func stepsSeenAt(evaluated float64, unix ...int64) model.Vector {
	out := append(make(model.Vector, 0, 1+len(unix)), sample("", nil, evaluated))
	for _, s := range unix {
		out = append(out, sample("", map[string]string{StepLabel: strconv.FormatInt(s, 10)}, 1))
	}
	return out
}

// atSteps is a request of 10 one-minute steps ending 25 seconds after the last.
func atSteps(lookback time.Duration) NodeDetailQuery {
	q := nodeDetailRequest(QNodeDetailPodCPU, "a")
	q.At, q.Window, q.Lookback = time.Unix(60_000*60+25, 0), 10*time.Minute, lookback
	return q
}

func minute(n int64) int64 { return (60_000 + n) * 60 }

func TestCountedStepsFrom(t *testing.T) {
	span := func(from, to int64) stepSpan { return stepSpan{minute(from), minute(to)} }
	for name, tc := range map[string]struct {
		lookback time.Duration
		missing  model.Vector
		want     []stepSpan
	}{
		"none missing": {time.Minute, stepsAt(), nil},
		// A step needs a sample at both ends of its lookback, so one missing
		// step rules out itself and the one a lookback later.
		"one step":                 {time.Minute, stepsAt(minute(-5)), []stepSpan{span(-5, -4)}},
		"lookback of two steps":    {2 * time.Minute, stepsAt(minute(-5)), []stepSpan{span(-5, -5), span(-3, -3)}},
		"any order, runs join":     {2 * time.Minute, stepsAt(minute(-5), minute(-6)), []stepSpan{span(-6, -3)}},
		"before the window":        {2 * time.Minute, stepsAt(minute(-11)), []stepSpan{span(-9, -9)}},
		"too early to matter":      {time.Minute, stepsAt(minute(-30)), nil},
		"lookback past the window": {2 * time.Minute, stepsAt(minute(0)), []stepSpan{span(0, 0)}},
		"exponent notation": {time.Minute, model.Vector{
			sample("", nil, float64(minute(0))), sample("", map[string]string{StepLabel: "3.5997e+06"}, 1),
		}, []stepSpan{span(-5, -4)}},
	} {
		got := CountedStepsFrom(tc.missing, atSteps(tc.lookback))
		assert.True(t, got.known, name)
		assert.Equal(t, tc.want, got.leftOut, name)
	}
}

// VictoriaMetrics moves an evaluation near now back by up to its latency offset,
// by a different amount for every query. A figure query may then start earlier
// than the instant asked for says, or see a step the missing steps did not.
func TestCountedStepsFrom_EvaluatedBeforeTheInstantAskedFor(t *testing.T) {
	span := func(from, to int64) stepSpan { return stepSpan{minute(from), minute(to)} }
	for name, tc := range map[string]struct {
		evaluated float64 // seconds after minute 0; the instant asked for is 25
		missing   []int64
		want      []stepSpan
	}{
		"no step in between":               {5.123, nil, nil},
		"at the last step itself":          {0, nil, nil},
		"last step not seen":               {-4.877, nil, []stepSpan{span(0, 0)}},
		"first step of the earlier window": {-4.877, []int64{minute(-10)}, []stepSpan{span(-10, -9), span(0, 0)}},
		"before the earlier window":        {-4.877, []int64{minute(-11)}, []stepSpan{span(-10, -10), span(0, 0)}},
		"unseen step after a missing one":  {-4.877, []int64{minute(-1)}, []stepSpan{span(-1, 0)}},
		"two steps not seen":               {-60.5, nil, []stepSpan{span(-1, 0)}},
	} {
		got := CountedStepsFrom(stepsSeenAt(float64(minute(0))+tc.evaluated, tc.missing...), atSteps(time.Minute))
		assert.True(t, got.known, name)
		assert.Equal(t, tc.want, got.leftOut, name)
	}
}

// Anything but a full, legible answer leaves the choice to the series.
func TestCountedStepsFrom_Unknown(t *testing.T) {
	scattered := make([]int64, 0, 2*maxLeftOutSpans+2)
	for i := range int64(maxLeftOutSpans + 1) {
		scattered = append(scattered, minute(-3*i))
	}
	long := atSteps(time.Minute)
	long.Window = 10 * time.Hour
	odd := atSteps(90 * time.Second)
	for name, tc := range map[string]struct {
		missing model.Vector
		q       NodeDetailQuery
	}{
		"no answer":                    {nil, atSteps(time.Minute)},
		"no marker":                    {stepsAt(minute(-1))[1:], atSteps(time.Minute)},
		"not a number":                 {append(stepsAt(), sample("", map[string]string{StepLabel: "x"}, 1)), atSteps(time.Minute)},
		"not a number either":          {append(stepsAt(), sample("", map[string]string{StepLabel: "NaN"}, 1)), atSteps(time.Minute)},
		"off the grid":                 {stepsAt(minute(-1) + 1), atSteps(time.Minute)},
		"too many runs":                {stepsAt(scattered...), long},
		"lookback between two steps":   {stepsAt(), odd},
		"a nil sample is not a marker": {model.Vector{nil}, atSteps(time.Minute)},
		"evaluated after the instant":  {stepsSeenAt(float64(minute(1))), atSteps(time.Minute)},
		"evaluated a window before it": {stepsSeenAt(1), atSteps(time.Minute)},
		"evaluated at no instant":      {stepsSeenAt(math.NaN()), atSteps(time.Minute)},
	} {
		assert.Equal(t, CountedSteps{}, CountedStepsFrom(tc.missing, tc.q), name)
	}
}

// gatedQueries are the ones that read cAdvisor at the counted steps only.
var gatedQueries = []Query{
	QNodeDetailPodCPU, QNodeDetailPodMemory, QNodeDetailNodeUsage, QNodeDetailPodPressure,
	QNodeDetailContainerPressure, QNodeDetailContainerUnderPressure, QNodeDetailCPUUnderPressure,
	QNodeDetailMemoryUnderPressure, QNodeDetailIOUnderPressure,
}

// The three forms of one query differ in the gate alone, and each carries it at
// most once.
func TestNodeDetailQuery_GateForms(t *testing.T) {
	for _, q := range nodeDetailQueries {
		req := nodeDetailRequest(q, "a")
		undecided := req.render()
		req.Steps = CountedSteps{known: true}
		all := req.render()
		req.Steps.leftOut = []stepSpan{{60, 120}, {600, 600}}
		some := req.render()

		gate := " and on() " + nodeDetailExpr{scoped: `az="a",env="e",cluster="c",node="n1"`, lookback: "2m"}.seen()
		except := " unless on() (vector(time()) >= 60 <= 120 or vector(time()) >= 600 <= 600)"
		assert.NotContains(t, all, " offset ", q)
		if !strings.Contains(undecided, gate) {
			assert.NotContains(t, gatedQueries, q)
			assert.Equal(t, undecided, all, q)
			assert.Equal(t, undecided, some, q)
			continue
		}
		assert.Contains(t, gatedQueries, q)
		assert.Equal(t, 1, strings.Count(undecided, gate), q)
		assert.Equal(t, strings.Replace(undecided, gate, except, 1), some, q)
		assert.Equal(t, strings.Replace(undecided, gate, "", 1), all, q)
	}
}

func TestQueryNodeDetail_WindowPlusLookbackMustFit(t *testing.T) {
	req := nodeDetailRequest(QNodeDetailMissingSteps)
	req.Window = time.Duration(1<<63 - 1).Truncate(time.Second)
	require.Error(t, req.validate())
}

// The steps left out are one time list for every store, so stores that differ
// have none.
func TestQueryNodeDetail_MissingStepsNeedAgreement(t *testing.T) {
	ask := func(t *testing.T, a, b *fakeBackend) (model.Vector, error) {
		t.Helper()
		fakes := map[string]*fakeBackend{"zone-a": a, "zone-b": b}
		return routerWithFakes(t, twoZoneTable(t), fakes, nil).
			QueryNodeDetail(t.Context(), nodeDetailRequest(QNodeDetailMissingSteps))
	}
	reversed := stepsAt(180, 60)
	for name, tc := range map[string]struct {
		a, b model.Vector
		want int
	}{
		"the same steps in any order": {stepsAt(60, 180), reversed, 3},
		"none missing anywhere":       {stepsAt(), stepsAt(), 1},
		"one store missed a step":     {stepsAt(), stepsAt(60), 0},
		"different steps":             {stepsAt(60), stepsAt(120), 0},
		"one store did not answer":    {stepsAt(), nil, 0},
	} {
		got, err := ask(t, &fakeBackend{vec: tc.a}, &fakeBackend{vec: tc.b})
		require.NoError(t, err, name)
		assert.Len(t, got, tc.want, name)
	}
	// Each store evaluates on its own clock, so only what the earlier one saw is
	// known of both.
	for _, first := range []float64{40, 10} {
		got, err := ask(t, &fakeBackend{vec: stepsSeenAt(first, 60)}, &fakeBackend{vec: stepsSeenAt(25, 60)})
		require.NoError(t, err)
		assert.Equal(t, stepsSeenAt(min(first, 25), 60), got)
	}
	_, err := ask(t, &fakeBackend{vec: stepsAt()}, &fakeBackend{err: errors.New("boom")})
	require.Error(t, err)
}

// A store that kept a raw counter but counted no step does not answer in place
// of one that counted, and a store that counted answers even without a figure.
func TestQueryNodeDetail_CounterAloneIsNoAnswer(t *testing.T) {
	steps := sample("", map[string]string{SignalLabel: SignalSteps}, 60)
	counter := sample("", map[string]string{SignalLabel: SignalCounterMax}, 9)
	bare := model.Vector{counter}
	full := model.Vector{sample("", map[string]string{"pod": "web"}, 30), steps, counter}
	sums := full[:1]
	for i, tc := range []struct{ a, b, want model.Vector }{
		{bare, full, full},
		{full, bare, full},
		{model.Vector{steps}, full, model.Vector{steps}},
		{sums, full, sums},
		{bare, nil, model.Vector{}},
		{nil, bare, model.Vector{}},
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			fakes := map[string]*fakeBackend{"zone-a": {vec: tc.a}, "zone-b": {vec: tc.b}}
			got, err := routerWithFakes(t, twoZoneTable(t), fakes, nil).
				QueryNodeDetail(t.Context(), nodeDetailRequest(QNodeDetailPodCPU))
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
