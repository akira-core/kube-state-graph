package promql

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var nodeDetailQueries = []Query{
	QNodeDetailPodCPU, QNodeDetailPodMemory, QNodeDetailNodeUsage, QNodeDetailNodePressure,
	QNodeDetailPodPressure, QNodeDetailContainerPressure, QNodeDetailContainerUnderPressure,
	QNodeDetailCPUUnderPressure, QNodeDetailMemoryUnderPressure, QNodeDetailIOUnderPressure,
	QNodeDetailCapacity, QNodeDetailMissingSteps,
}

func nodeDetailRequest(q Query, az ...string) NodeDetailQuery {
	return NodeDetailQuery{
		Query:    q,
		At:       ts0,
		Window:   time.Hour,
		Step:     time.Minute,
		Lookback: 2 * time.Minute,
		Selector: Selector{AZ: az, Env: []string{"e"}, Cluster: []string{"c"}},
		Node:     "n1",
	}
}

func TestNodeDetailQuery_Expressions(t *testing.T) {
	raw, err := os.ReadFile("testdata/node-detail-queries.txt")
	require.NoError(t, err)
	windows := map[string]struct{ window, step, lookback time.Duration }{
		"1h":  {time.Hour, time.Minute, 2 * time.Minute},
		"24h": {24 * time.Hour, 5 * time.Minute, 5 * time.Minute},
	}

	checked := map[string][]Query{}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		require.Len(t, fields, 3, "malformed line %q", line)
		tag, q, want := fields[0], Query(fields[1]), fields[2]
		w, ok := windows[tag]
		require.True(t, ok, "unknown window %q", tag)
		t.Run(tag+"/"+string(q), func(t *testing.T) {
			req := nodeDetailRequest(q, "a")
			req.Window, req.Step, req.Lookback = w.window, w.step, w.lookback
			require.NoError(t, req.validate())
			assert.Equal(t, want, req.render())
		})
		checked[tag] = append(checked[tag], q)
	}
	for tag := range windows {
		assert.ElementsMatch(t, nodeDetailQueries, checked[tag], "window %s covers the closed set", tag)
	}
}

// The set is closed, belongs to the stores that hold its metrics, takes no
// namespace, and is rendered by neither Render nor the range path.
func TestNodeDetailQueries_Contract(t *testing.T) {
	assert.Len(t, nodeDetailRenders, len(nodeDetailQueries))
	for _, q := range nodeDetailQueries {
		want := FamilyKubelet
		if q == QNodeDetailCapacity {
			want = FamilyKSM
		}
		fam, ok := FamilyOf(q)
		require.True(t, ok, q)
		assert.Equal(t, want, fam, q)
		assert.Equal(t, dimsClusterScoped, queryDims[q], q)
		assert.Empty(t, Render(q, time.Hour, LabelKeys{}, Selector{}), q)
		assert.False(t, IsNodeUsageQuery(q), q)
	}
}

// A very long identity still fits the 16 KB a VictoriaMetrics query may have
// by default.
func TestNodeDetailQuery_LongIdentityStaysUnder16KB(t *testing.T) {
	long := strings.Repeat("a", 100)
	worst := CountedSteps{known: true}
	for i := range int64(maxLeftOutSpans) {
		worst.leftOut = append(worst.leftOut, stepSpan{1_800_000_000 + 600*i, 1_800_000_300 + 600*i})
	}
	for _, q := range nodeDetailQueries {
		req := nodeDetailRequest(q, long)
		req.Selector = Selector{AZ: []string{long}, Env: []string{long}, Cluster: []string{long}}
		req.Node = long
		assert.Less(t, len(req.render()), 16*1024, q)
		req.Steps = worst
		assert.Less(t, len(req.render()), 16*1024, q)
	}
}

func TestNodeDetailQuery_LabelKeysAndEscaping(t *testing.T) {
	for _, q := range nodeDetailQueries {
		req := nodeDetailRequest(q, "a")
		req.LabelKeys = LabelKeys{AZ: "zone", Env: "tier"}
		req.Node = `n"1`
		got := req.render()
		assert.Contains(t, got, `zone="a",tier="e",cluster="c",node="n\"1"}`, q)
		assert.NotContains(t, got, `az=`, q)
		assert.NotContains(t, got, `node="n"1"`, q)
	}
}

func TestQueryNodeDetail_RefusesBeforeAnyUpstreamCall(t *testing.T) {
	f := &fakeBackend{}
	r := routerWithFakes(t, singleTable(t, "a", "http://vm-a:8428"), map[string]*fakeBackend{"a": f}, nil)

	for name, mutate := range map[string]func(*NodeDetailQuery){
		"outside the set":   func(q *NodeDetailQuery) { q.Query = QContainerCPUUsage },
		"empty node":        func(q *NodeDetailQuery) { q.Node = "" },
		"zero instant":      func(q *NodeDetailQuery) { q.At = time.Time{} },
		"window below step": func(q *NodeDetailQuery) { q.Window = 30 * time.Second },
		"zero window":       func(q *NodeDetailQuery) { q.Window = 0 },
		"zero step":         func(q *NodeDetailQuery) { q.Step = 0 },
		"zero lookback":     func(q *NodeDetailQuery) { q.Lookback = 0 },
		"fraction window":   func(q *NodeDetailQuery) { q.Window += time.Millisecond },
		"fraction step":     func(q *NodeDetailQuery) { q.Step += time.Millisecond },
		"fraction lookback": func(q *NodeDetailQuery) { q.Lookback += time.Millisecond },
	} {
		t.Run(name, func(t *testing.T) {
			req := nodeDetailRequest(QNodeDetailPodCPU)
			mutate(&req)
			_, err := r.QueryNodeDetail(t.Context(), req)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "prom query "+string(req.Query)+":")
		})
	}
	calls, _ := f.seen()
	assert.Zero(t, calls)
}

func TestQueryNodeDetail_ReachesItsFamilyAndZone(t *testing.T) {
	ksm := []Family{FamilyKSM, FamilyHarvest, FamilyServiceGraph, FamilyProbe, FamilyAlerts}
	tbl, err := NewTable([]Backend{
		be("ksm-a", "http://vm-ksm-a:8428", ksm, "zone-a"),
		be("ksm-b", "http://vm-ksm-b:8428", ksm, "zone-b"),
		be("kubelet-a", "http://vm-kubelet-a:8428", []Family{FamilyKubelet}, "zone-a"),
		be("kubelet-b", "http://vm-kubelet-b:8428", []Family{FamilyKubelet}, "zone-b"),
	})
	require.NoError(t, err)

	for q, want := range map[Query]string{QNodeDetailPodCPU: "kubelet-a", QNodeDetailCapacity: "ksm-a"} {
		fakes := fakesFor(tbl)
		r := routerForTable(t, tbl, fakes)
		req := nodeDetailRequest(q, "zone-a")
		_, err := r.QueryNodeDetail(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, []string{want}, calledBackends(fakes), q)
		assert.Equal(t, []string{req.render()}, issuedQueries(fakes), q)
	}
}

func TestQueryNodeDetail_OneFailingStoreFailsTheQuery(t *testing.T) {
	fakes := map[string]*fakeBackend{
		"zone-a": {vec: vecN(1)},
		"zone-b": {err: errors.New("boom")},
	}
	r := routerWithFakes(t, twoZoneTable(t), fakes, nil)

	_, err := r.QueryNodeDetail(t.Context(), nodeDetailRequest(QNodeDetailNodeUsage))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `backend "zone-b"`)
}

// Two stores hold one node, the first only part of the window. A sum of one
// divided by the steps of the other would be no mean at all, so a kubelet query
// takes one store's answer whole.
func TestQueryNodeDetail_TakesOneStoresAnswerWhole(t *testing.T) {
	row := func(value float64, labels map[string]string) *model.Sample { return sample("", labels, value) }
	partial := model.Vector{row(10, map[string]string{"signal": "steps"}), row(5, map[string]string{"pod": "web"})}
	full := model.Vector{
		row(60, map[string]string{"signal": "steps"}),
		row(30, map[string]string{"pod": "web"}),
		row(24, map[string]string{"pod": "job"}),
	}
	ask := func(t *testing.T, q Query, a, b model.Vector) model.Vector {
		t.Helper()
		fakes := map[string]*fakeBackend{"zone-a": {vec: a}, "zone-b": {vec: b}}
		got, err := routerWithFakes(t, twoZoneTable(t), fakes, nil).QueryNodeDetail(t.Context(), nodeDetailRequest(q))
		require.NoError(t, err)
		assert.Equal(t, []string{"zone-a", "zone-b"}, calledBackends(fakes), "every selected store is asked")
		return got
	}
	for _, q := range nodeDetailQueries {
		t.Run(string(q), func(t *testing.T) {
			switch q {
			case QNodeDetailMissingSteps:
				return // no store answers for another: _MissingStepsNeedAgreement
			case QNodeDetailCapacity:
				assert.Len(t, ask(t, q, partial, full), 3, "nothing divides a capacity, so it merges as usual")
			default:
				assert.Equal(t, partial, ask(t, q, partial, full), "the first store by name that has rows")
				assert.Equal(t, full, ask(t, q, model.Vector{}, full), "a store without rows is passed over")
				assert.Equal(t, full, ask(t, q, model.Vector{nil}, full))
				got := ask(t, q, model.Vector{}, nil)
				assert.NotNil(t, got)
				assert.Empty(t, got)
			}
		})
	}
}

func TestQueryNodeDetail_RepeatIsServedFromTheCache(t *testing.T) {
	f := &fakeBackend{vec: model.Vector{sample("", map[string]string{"pod": "p"}, 1)}}
	r := routerWithFakes(t, singleTable(t, "a", "http://vm-a:8428"), map[string]*fakeBackend{"a": f}, nil)

	for range 3 {
		got, err := r.QueryNodeDetail(t.Context(), nodeDetailRequest(QNodeDetailPodCPU))
		require.NoError(t, err)
		require.Len(t, got, 1)
	}
	calls, _ := f.seen()
	assert.Equal(t, 1, calls)
}
