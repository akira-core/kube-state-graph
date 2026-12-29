package build_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/build/mocks"
	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

var detailStart = time.Date(2026, 9, 15, 11, 0, 0, 0, time.UTC)

func detailRequest() build.NodeDetailRequest {
	return build.NodeDetailRequest{
		Cluster: "c1", AZ: "a", Env: "prod", Node: "n1",
		Start: detailStart, End: detailStart.Add(time.Hour),
	}
}

// detailSteps is the steps signal the fixtures use: every weighted or summed
// figure in them is a multiple of it or of a weight, so results are exact.
const detailSteps = 10

// detailUpstream is the canned upstream behind the generated mock.
type detailUpstream struct {
	rows     []map[string]string
	labelErr error
	vecs     map[promql.Query]model.Vector
	errs     map[promql.Query]error
	// hook replaces the answer of one query.
	hook map[promql.Query]func(context.Context) (model.Vector, error)
	// ksm answers the controller reads, filtered by their matchers, and
	// instantHook, when set, runs before each and may fail it.
	ksm         map[promql.Query]model.Vector
	instantHook func(ctx context.Context, name, query string) error
	controllers *promqlfake.Querier
	instants    []time.Time

	mu     sync.Mutex
	labels []promql.LabelQuery
	reqs   []promql.NodeDetailQuery
}

func newDetailUpstream() *detailUpstream {
	return &detailUpstream{
		vecs: map[promql.Query]model.Vector{},
		errs: map[promql.Query]error{},
		hook: map[promql.Query]func(context.Context) (model.Vector, error){},
	}
}

func (u *detailUpstream) querier(t *testing.T) *mocks.MockNodeDetailQuerier {
	m := mocks.NewMockNodeDetailQuerier(t)
	u.controllers = promqlfake.New(u.ksm)
	m.EXPECT().Instant(mock.Anything, mock.Anything, mock.Anything, mock.Anything).RunAndReturn(
		func(ctx context.Context, name, query string, at time.Time) (model.Vector, error) {
			u.mu.Lock()
			u.instants = append(u.instants, at)
			hook := u.instantHook
			u.mu.Unlock()
			if hook != nil {
				if err := hook(ctx, name, query); err != nil {
					return nil, err
				}
			}
			return u.controllers.Instant(ctx, name, query, at)
		}).Maybe()
	m.EXPECT().QueryLabels(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req promql.LabelQuery) ([]map[string]string, error) {
			u.mu.Lock()
			defer u.mu.Unlock()
			u.labels = append(u.labels, req)
			if u.labelErr != nil {
				return nil, u.labelErr
			}
			return u.rows, nil
		}).Maybe()
	m.EXPECT().QueryNodeDetail(mock.Anything, mock.Anything).RunAndReturn(
		func(ctx context.Context, req promql.NodeDetailQuery) (model.Vector, error) {
			u.mu.Lock()
			u.reqs = append(u.reqs, req)
			hook := u.hook[req.Query]
			u.mu.Unlock()
			if hook != nil {
				return hook(ctx)
			}
			if err := u.errs[req.Query]; err != nil {
				return nil, err
			}
			return u.vecs[req.Query], nil
		}).Maybe()
	return m
}

func (u *detailUpstream) add(q promql.Query, value float64, labels model.Metric) {
	u.vecs[q] = append(u.vecs[q], &model.Sample{Metric: labels, Value: model.SampleValue(value)})
}

// signal adds a single-row figure.
func (u *detailUpstream) signal(q promql.Query, signal string, value float64) {
	u.add(q, value, signalLabels(signal))
}

// pod adds a figure of pod ns/name; an empty signal adds no signal label.
func (u *detailUpstream) pod(q promql.Query, signal, ns, name string, value float64) {
	m := signalLabels(signal)
	m["namespace"], m["pod"] = model.LabelValue(ns), model.LabelValue(name)
	u.add(q, value, m)
}

func (u *detailUpstream) container(q promql.Query, signal, ns, name, container string, value float64) {
	m := signalLabels(signal)
	m["namespace"], m["pod"], m["container"] = model.LabelValue(ns), model.LabelValue(name), model.LabelValue(container)
	u.add(q, value, m)
}

func signalLabels(signal string) model.Metric {
	m := model.Metric{}
	if signal != "" {
		m[promql.SignalLabel] = model.LabelValue(signal)
	}
	return m
}

// set replaces the value of every sample of q carrying signal, or removes
// them when value is nil.
func (u *detailUpstream) set(q promql.Query, signal string, value *float64) {
	u.vecs[q] = slices.DeleteFunc(u.vecs[q], func(s *model.Sample) bool {
		if string(s.Metric[promql.SignalLabel]) != signal {
			return false
		}
		if value == nil {
			return true
		}
		s.Value = model.SampleValue(*value)
		return false
	})
}

// steps states the number of counted steps in every read of plain sums, as one
// store that holds all series does.
func (u *detailUpstream) steps(n float64) {
	for _, q := range []promql.Query{
		promql.QNodeDetailNodeUsage, promql.QNodeDetailPodCPU, promql.QNodeDetailPodMemory,
		promql.QNodeDetailPodPressure, promql.QNodeDetailContainerPressure,
	} {
		u.set(q, promql.SignalSteps, nil)
		u.signal(q, promql.SignalSteps, n)
	}
}

// addPod lists pod a/name and gives it CPU and memory usage sums.
func (u *detailUpstream) addPod(name string) {
	u.rows = append(u.rows, podRow("a", name, "uid-"+name, false))
	u.pod(promql.QNodeDetailPodCPU, "", "a", name, 20)
	u.pod(promql.QNodeDetailPodMemory, "", "a", name, 1000)
}

// baseDetail is one pod a/x on a node with every read answering: 10 steps, a
// weight of 4 for every resource.
func baseDetail() *detailUpstream {
	u := newDetailUpstream()
	u.addPod("x")
	u.steps(detailSteps)
	u.signal(promql.QNodeDetailNodeUsage, promql.ResourceCPU, 80)
	u.signal(promql.QNodeDetailNodeUsage, promql.ResourceMemory, 5000)

	for _, r := range []string{promql.ResourceCPU, promql.ResourceMemory, promql.ResourceIO} {
		u.signal(promql.QNodeDetailNodePressure, promql.ResourceSignal(r, promql.SignalWaiting), 0.4)
		u.signal(promql.QNodeDetailNodePressure, promql.ResourceSignal(r, promql.SignalWaitingPeak), 0.6)
		if r != promql.ResourceCPU {
			u.signal(promql.QNodeDetailNodePressure, promql.ResourceSignal(r, promql.SignalStalled), 0.2)
		}
		for _, k := range []string{promql.SignalWaiting, promql.SignalStalled} {
			u.pod(promql.QNodeDetailPodPressure, promql.ResourceSignal(r, k), "a", "x", 2)
			u.container(promql.QNodeDetailContainerPressure, promql.ResourceSignal(r, k), "a", "x", "app", 1)
			u.container(promql.QNodeDetailContainerUnderPressure, promql.ResourceSignal(r, k), "a", "x", "app", 1.2)
		}
		u.signal(promql.QNodeDetailContainerUnderPressure, promql.ResourceSignal(r, promql.SignalWeight), 4)
	}
	u.signal(promql.QNodeDetailPodPressure, promql.SignalCounterMax, 99)
	u.signal(promql.QNodeDetailContainerPressure, promql.SignalCounterMax, 99)

	for _, q := range []promql.Query{
		promql.QNodeDetailCPUUnderPressure, promql.QNodeDetailMemoryUnderPressure, promql.QNodeDetailIOUnderPressure,
	} {
		u.signal(q, promql.SignalWeight, 4)
		u.pod(q, promql.SignalWaiting, "a", "x", 1.6)
		u.pod(q, promql.SignalStalled, "a", "x", 0.8)
	}
	u.pod(promql.QNodeDetailCPUUnderPressure, promql.SignalUsage, "a", "x", 12)
	u.container(promql.QNodeDetailCPUUnderPressure, promql.SignalThrottled, "a", "x", "app", 38)
	u.container(promql.QNodeDetailCPUUnderPressure, promql.SignalPeriods, "a", "x", "app", 40)
	u.signal(promql.QNodeDetailCPUUnderPressure, promql.SignalNodeUsage, 60)
	u.pod(promql.QNodeDetailMemoryUnderPressure, promql.SignalUsage, "a", "x", 600)
	u.signal(promql.QNodeDetailMemoryUnderPressure, promql.SignalNodeUsage, 2000)

	u.add(promql.QNodeDetailCapacity, 16, model.Metric{"resource": "cpu"})
	u.add(promql.QNodeDetailCapacity, 8000, model.Metric{"resource": "memory"})
	return u
}

func resolveDetail(t *testing.T, u *detailUpstream) build.NodeDetail {
	t.Helper()
	got, err := build.ResolveNodeDetail(t.Context(), u.querier(t), detailRequest())
	require.NoError(t, err)
	return got
}

func detailPod(t *testing.T, d build.NodeDetail, name string) build.NodeDetailPod {
	t.Helper()
	i := slices.IndexFunc(d.Pods, func(p build.NodeDetailPod) bool { return p.Name == name })
	require.GreaterOrEqual(t, i, 0, "pod %s listed", name)
	return d.Pods[i]
}

func figure(t *testing.T, want float64, got *float64, msg ...any) {
	t.Helper()
	require.NotNil(t, got, msg...)
	assert.InDelta(t, want, *got, 1e-9, msg...)
}

func many(u *detailUpstream, q promql.Query, signal string, n int) {
	for i := range n {
		u.pod(q, signal, "a", fmt.Sprintf("p%05d", i), 1)
	}
}
