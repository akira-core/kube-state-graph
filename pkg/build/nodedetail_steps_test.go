package build_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/internal/testlog"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

const qMissing = promql.QNodeDetailMissingSteps

// ungated are the reads that do not depend on which steps count.
var ungated = []promql.Query{qMissing, qNodePSI, promql.QNodeDetailCapacity}

// missing is a missing-steps answer of the whole window naming the given steps.
func missing(steps ...time.Time) model.Vector {
	out := append(make(model.Vector, 0, 1+len(steps)), &model.Sample{Metric: model.Metric{}, Value: model.SampleValue(detailRequest().End.Unix())})
	for _, at := range steps {
		out = append(out, &model.Sample{
			Metric: model.Metric{promql.StepLabel: model.LabelValue(fmt.Sprint(at.Unix()))}, Value: 1,
		})
	}
	return out
}

// Every read of cAdvisor figures leaves out the steps the store reported
// missing; the other reads do not wait for that answer.
func TestResolveNodeDetail_FiguresCarryTheMissingSteps(t *testing.T) {
	for name, answer := range map[string]model.Vector{
		"none missing": missing(),
		"some missing": missing(detailStart.Add(20*time.Minute), detailStart.Add(21*time.Minute)),
		"no agreement": nil,
	} {
		t.Run(name, func(t *testing.T) {
			u := baseDetail()
			others := make(chan struct{}, 2)
			for _, q := range ungated[1:] {
				u.hook[q] = func(context.Context) (model.Vector, error) {
					others <- struct{}{}
					return u.vecs[q], nil
				}
			}
			u.hook[qMissing] = func(ctx context.Context) (model.Vector, error) {
				for range 2 {
					select {
					case <-others:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				u.mu.Lock()
				defer u.mu.Unlock()
				for _, r := range u.reqs {
					assert.Contains(t, ungated, r.Query, "asked before the missing steps are known")
				}
				return answer, nil
			}
			assert.Equal(t, resolveDetail(t, baseDetail()), resolveDetail(t, u))
			require.Len(t, u.reqs, len(detailQueries))
			for _, r := range u.reqs {
				want := promql.CountedStepsFrom(answer, r)
				if name != "no agreement" {
					assert.NotEqual(t, promql.CountedSteps{}, want)
				}
				for _, q := range ungated {
					if r.Query == q {
						want = promql.CountedSteps{}
					}
				}
				assert.Equal(t, want, r.Steps, r.Query)
			}
		})
	}
}

// Without the missing steps the figures are read the longer way, so nothing is
// lost and the body has nothing to report.
func TestResolveNodeDetail_MissingStepsReadFails(t *testing.T) {
	buf := testlog.Capture(t)
	u := baseDetail()
	u.errs[qMissing] = errors.New("dial http://vm:8428: refused")
	assert.Equal(t, resolveDetail(t, baseDetail()), resolveDetail(t, u))
	assert.Len(t, u.reqs, len(detailQueries))
	for _, r := range u.reqs {
		assert.Equal(t, promql.CountedSteps{}, r.Steps, r.Query)
	}
	assert.Equal(t, 1, countWarns(buf.String()), buf.String())
	assert.Contains(t, buf.String(), "query="+string(qMissing))
	assert.NotContains(t, buf.String(), "vm:8428", "no error chain in the log")
}

// A context that ends while the missing steps are read starts no figure.
func TestResolveNodeDetail_EndedContextDuringMissingSteps(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	u := baseDetail()
	u.hook[qMissing] = func(ctx context.Context) (model.Vector, error) {
		cancel()
		return nil, ctx.Err()
	}
	_, err := build.ResolveNodeDetail(ctx, u.querier(t), detailRequest())
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, build.ReasonCanceled, build.AsReason(err))
	for _, r := range u.reqs {
		assert.Contains(t, ungated, r.Query)
	}
}

// Each cgroup with a limit has its own share of stopped periods, and the pod
// takes the highest that is a number.
func TestResolveNodeDetail_ThrottlingIsTheHighestCgroups(t *testing.T) {
	type row struct {
		container          string
		throttled, periods float64
	}
	for name, tc := range map[string]struct {
		rows []row
		want *float64
	}{
		"main container and sidecar": {[]row{{"app", 38, 40}, {"sidecar", 0, 40}}, new(0.95)},
		"the pod's own limit":        {[]row{{"", 32, 40}, {"app", 0, 40}}, new(0.8)},
		"never throttled":            {[]row{{"app", 0, 40}}, new(0.0)},
		"one without periods":        {[]row{{"app", 0, 0}, {"sidecar", 10, 40}}, new(0.25)},
		"none with periods":          {[]row{{"app", 0, 0}}, nil},
		"stopped without periods":    {[]row{{"app", 1, 0}, {"sidecar", 10, 40}}, nil},
		"periods not a number":       {[]row{{"app", 1, math.NaN()}}, nil},
		"no limit":                   {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			u := baseDetail()
			u.set(qCPUUnder, promql.SignalThrottled, nil)
			u.set(qCPUUnder, promql.SignalPeriods, nil)
			for _, r := range tc.rows {
				u.container(qCPUUnder, promql.SignalThrottled, "a", "x", r.container, r.throttled)
				u.container(qCPUUnder, promql.SignalPeriods, "a", "x", r.container, r.periods)
			}
			// One side alone is no share.
			u.container(qCPUUnder, promql.SignalThrottled, "a", "x", "lone", 40)
			got := detailPod(t, resolveDetail(t, u), "x").CPU.ThrottledUnderPressure
			if tc.want == nil {
				assert.Nil(t, got)
				return
			}
			figure(t, *tc.want, got)
		})
	}
}

// The rows of limited containers are not listed containers, so they do not count
// against that bound; those of a pod's own cgroup count as pods.
func TestResolveNodeDetail_BoundOfLimitedCgroups(t *testing.T) {
	limited := func(pods, containers int) error {
		u := baseDetail()
		for i := range pods {
			u.pod(qCPUUnder, promql.SignalPeriods, "a", fmt.Sprintf("p%d", i), 1)
		}
		for i := range containers {
			u.container(qCPUUnder, promql.SignalPeriods, "a", "y", fmt.Sprintf("c%d", i), 1)
		}
		_, err := build.ResolveNodeDetail(t.Context(), u.querier(t), detailRequest())
		return err
	}
	require.NoError(t, limited(build.MaxNodeDetailPods, build.MaxNodeDetailContainers+1))
	require.ErrorIs(t, limited(build.MaxNodeDetailPods+1, 0), build.ErrTooManySeries)
}

// The figures can do without the missing steps, so a store that never answers
// that query takes a third of the time and no figure.
func TestResolveNodeDetail_StalledMissingStepsLeaveTimeForTheFigures(t *testing.T) {
	want := resolveDetail(t, baseDetail())
	synctest.Test(t, func(t *testing.T) {
		u := baseDetail()
		u.hook[qMissing] = func(ctx context.Context) (model.Vector, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		start := time.Now()
		got, err := build.ResolveNodeDetail(ctx, u.querier(t), detailRequest())
		require.NoError(t, err)
		assert.Equal(t, want, got)
		assert.InDelta(t, 5, time.Since(start).Seconds(), 0.1)
		for _, r := range u.reqs {
			assert.Equal(t, promql.CountedSteps{}, r.Steps, r.Query)
		}
	})
}
