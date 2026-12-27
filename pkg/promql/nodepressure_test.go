package promql

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var nodePressureQueries = []Query{
	QNodeUsageCPUPressure, QNodeUsageMemoryPressure, QNodeUsageIOPressure, QNodeUsageCPUThrottling,
}

func TestRenderNodeUsage_PressureExpressions(t *testing.T) {
	sel := Selector{AZ: []string{"a"}, Env: []string{"prod"}, Cluster: []string{"c1"}, Namespace: []string{"ns"}}
	const (
		req = `az="a",env="prod",cluster="c1",node="n1"`
		pod = `{container="",image="",namespace!="",pod!="",` + req + `}[2m]))`
		cfs = `{container!="POD",namespace!="",pod!="",` + req + `}[2m]))`
		nod = `{` + req + `}[2m]))`
	)
	for q, want := range map[Query]string{
		QNodeUsageCPUPressure: `label_replace(max by (namespace,pod) (rate(container_pressure_cpu_waiting_seconds_total` + pod + `, "signal", "waiting", "", "")` +
			` or label_replace(max by (namespace,pod) (rate(container_pressure_cpu_stalled_seconds_total` + pod + `, "signal", "stalled", "", "")` +
			` or label_replace(max by (node) (rate(node_pressure_cpu_waiting_seconds_total` + nod + `, "signal", "node_waiting", "", "")` +
			` or label_replace(max(max_over_time(container_pressure_cpu_waiting_seconds_total` + pod + `, "signal", "counter_max", "", "")`,
		QNodeUsageMemoryPressure: `label_replace(max by (namespace,pod) (rate(container_pressure_memory_waiting_seconds_total` + pod + `, "signal", "waiting", "", "")` +
			` or label_replace(max by (namespace,pod) (rate(container_pressure_memory_stalled_seconds_total` + pod + `, "signal", "stalled", "", "")` +
			` or label_replace(max by (node) (rate(node_pressure_memory_waiting_seconds_total` + nod + `, "signal", "node_waiting", "", "")` +
			` or label_replace(max by (node) (rate(node_pressure_memory_stalled_seconds_total` + nod + `, "signal", "node_stalled", "", "")`,
		QNodeUsageIOPressure: `label_replace(max by (namespace,pod) (rate(container_pressure_io_waiting_seconds_total` + pod + `, "signal", "waiting", "", "")` +
			` or label_replace(max by (namespace,pod) (rate(container_pressure_io_stalled_seconds_total` + pod + `, "signal", "stalled", "", "")` +
			` or label_replace(max by (node) (rate(node_pressure_io_waiting_seconds_total` + nod + `, "signal", "node_waiting", "", "")` +
			` or label_replace(max by (node) (rate(node_pressure_io_stalled_seconds_total` + nod + `, "signal", "node_stalled", "", "")`,
		QNodeUsageCPUThrottling: `max by (namespace,pod) (sum by (namespace,pod,container) (rate(container_cpu_cfs_throttled_periods_total` + cfs +
			` / sum by (namespace,pod,container) (rate(container_cpu_cfs_periods_total` + cfs + `)`,
	} {
		t.Run(string(q), func(t *testing.T) {
			got, ok := RenderNodeUsage(q, 2*time.Minute, LabelKeys{}, sel, "n1")
			require.True(t, ok)
			assert.Equal(t, want, got)
			assert.True(t, IsNodeUsageQuery(q))
		})
	}
}

func TestRenderNodeUsage_PressureContract(t *testing.T) {
	assert.Len(t, nodePressureRenders, len(nodePressureQueries))
	for _, q := range nodePressureQueries {
		fam, ok := FamilyOf(q)
		require.True(t, ok, q)
		assert.Equal(t, FamilyKubelet, fam, q)
		assert.Equal(t, dimsClusterScoped, queryDims[q], q)

		got, ok := RenderNodeUsage(q, time.Minute, LabelKeys{}, Selector{}, `n"1`)
		require.True(t, ok, q)
		assert.Contains(t, got, `node="n\"1"}`, q)
		_, ok = RenderNodeUsage(q, time.Minute, LabelKeys{}, Selector{}, "")
		assert.False(t, ok, q)
	}
}

func TestQueryRange_AcceptsPressureAndRefusesNodeDetail(t *testing.T) {
	fa := &fakeRangeBackend{}
	r := routerWithQueriers(t, singleTable(t, "a", "http://vm-a:8428"), map[string]Querier{"a": fa}, nil)

	for _, q := range nodePressureQueries {
		req := cpuRangeQuery()
		req.Query = q
		_, err := r.QueryRange(t.Context(), req)
		require.NoError(t, err, q)
	}
	for _, q := range nodeDetailQueries {
		req := cpuRangeQuery()
		req.Query = q
		_, err := r.QueryRange(t.Context(), req)
		require.Error(t, err, q)
	}
	calls, _, _ := fa.seen()
	assert.Equal(t, len(nodePressureQueries), calls)
}
