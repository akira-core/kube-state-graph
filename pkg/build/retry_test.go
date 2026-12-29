package build

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// storeStep is one answer of a rejectingStore: after a time, a result or a 429.
type storeStep struct {
	after    time.Duration
	rejected bool
}

// rejectingStore answers the i-th issue of a query with the i-th step of its
// script (the last one repeats), and a query without a script after a second.
type rejectingStore struct {
	estate map[promql.Query]model.Vector
	script map[promql.Query][]storeStep

	mu     sync.Mutex
	issued map[string]int
}

func (s *rejectingStore) Instant(ctx context.Context, name, query string, ts time.Time) (model.Vector, error) {
	s.mu.Lock()
	if s.issued == nil {
		s.issued = map[string]int{}
	}
	key := query + ts.String()
	i := s.issued[key]
	s.issued[key]++
	s.mu.Unlock()

	step := storeStep{after: time.Second}
	if script := s.script[promql.Query(name)]; len(script) > 0 {
		step = script[min(i, len(script)-1)]
	}
	select {
	case <-time.After(step.after):
	case <-ctx.Done():
		return nil, fmt.Errorf("prom query %s: %w", name, ctx.Err())
	}
	if step.rejected {
		return nil, fmt.Errorf("prom query %s: %w", name, &v1.Error{Type: v1.ErrClient, Msg: "client error: 429"})
	}
	return s.estate[promql.Query(name)], nil
}

// A rejected optional read is retried, but never at the price of the build:
// one that cannot be had in time still degrades.
func TestBuild_RetriesOfOptionalReadsLeaveTimeForTheBuild(t *testing.T) {
	filtered := promql.Selector{Namespace: []string{"shop"}}
	const ms, s = time.Millisecond, time.Second
	for name, tc := range map[string]struct {
		budget   time.Duration
		sel      promql.Selector
		script   map[promql.Query][]storeStep
		degraded []string
	}{
		"60s, both kinds of read rejected after a queue": {time.Minute, promql.Selector{}, map[promql.Query][]storeStep{
			promql.QPodInfo:          {{10 * s, true}, {10 * s, true}, {s, false}},
			promql.QPodContainerInfo: {{10 * s, true}, {s, false}},
		}, nil},
		"15s, rejected at once, then slow": {15 * s, promql.Selector{}, map[promql.Query][]storeStep{
			promql.QPodContainerInfo: {{10 * ms, true}, {20 * s, false}},
		}, []string{"kube_pod_container_info"}},
		"15s, rejected after 5s, then slow": {15 * s, promql.Selector{}, map[promql.Query][]storeStep{
			promql.QPodContainerInfo: {{5 * s, true}, {10 * s, false}},
		}, []string{"kube_pod_container_info"}},
		"15s, a slow required read follows": {15 * s, filtered, map[promql.Query][]storeStep{
			promql.QPodContainerInfo:  {{4 * s, true}},
			promql.QServiceGraphTotal: {{7 * s, false}},
		}, []string{"kube_pod_container_info"}},
		"15s, every kind of optional read rejected at once, then slow": {15 * s, promql.Selector{}, map[promql.Query][]storeStep{
			promql.QAlerts:                          {{10 * ms, true}, {20 * s, false}},
			promql.QServiceGraphFailedTotal:         {{10 * ms, true}, {20 * s, false}},
			promql.QServiceGraphServerSecondsBucket: {{10 * ms, true}, {20 * s, false}},
			promql.QQoSReadOps:                      {{10 * ms, true}, {20 * s, false}},
		}, []string{"ALERTS", "qos_read_ops", "traces_service_graph_request_failed_total", "traces_service_graph_request_server_seconds_bucket"}},
		"15s, a required read has all the time left": {15 * s, promql.Selector{}, map[promql.Query][]storeStep{
			promql.QServiceGraphTotal: {{10 * ms, true}, {10 * s, false}},
		}, nil},
		"15s, rejected after a queue": {15 * s, promql.Selector{}, map[promql.Query][]storeStep{
			promql.QServiceGraphFailedTotal: {{10 * s, true}},
			promql.QAlerts:                  {{10 * s, true}},
		}, []string{"ALERTS", "traces_service_graph_request_failed_total"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := &rejectingStore{estate: syntheticEstate(3), script: tc.script}
				ctx, cancel := context.WithTimeout(t.Context(), tc.budget)
				defer cancel()
				g, err := New(promql.Guard(store), Options{}, nil, nil).Build(ctx, 5*time.Minute, probeTestEnd, tc.sel)
				require.NoError(t, err)
				assert.Equal(t, tc.degraded, slices.DeleteFunc(slices.Clone(g.DegradedInputs), func(q string) bool { return q == "up" }))
			})
		})
	}
}

// Rejected optional reads that wait for a retry do not keep the store's slots
// from the required reads of other builds.
func TestBuild_PausedRetriesDoNotStarveOtherBuilds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		script := map[promql.Query][]storeStep{}
		for _, leg := range topologyLegs(&topologyVectors{}) {
			if leg.optional {
				script[leg.query] = []storeStep{{10 * time.Millisecond, true}}
			}
		}
		b := New(promql.Guard(&rejectingStore{estate: syntheticEstate(3), script: script}), Options{}, nil, nil)
		errs := make([]error, 16)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				_, errs[i] = b.Build(ctx, 5*time.Minute, probeTestEnd.Add(time.Duration(i)*time.Minute), promql.Selector{})
			})
		}
		wg.Wait()
		for _, err := range errs {
			require.NoError(t, err)
		}
	})
}
