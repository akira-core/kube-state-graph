package promql

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The eight node-usage queries render their aggregation, the fixed selector
// first, then the request matchers, then exactly one node matcher.
func TestRenderNodeUsage_Expressions(t *testing.T) {
	sel := Selector{AZ: []string{"a"}, Env: []string{"prod"}, Cluster: []string{"c1"}}
	const req = `az="a",env="prod",cluster="c1",node="n1"`
	for q, want := range map[Query]string{
		QContainerCPUUsage:         `sum by (namespace,pod) (rate(container_cpu_usage_seconds_total{container!="",container!="POD",namespace!="",pod!="",` + req + `}[2m]))`,
		QContainerMemoryWorkingSet: `sum by (namespace,pod) (max by (namespace,pod,container) (max_over_time(container_memory_working_set_bytes{container!="",container!="POD",namespace!="",pod!="",` + req + `}[2m])))`,
		QContainerNetworkReceive:   `sum by (namespace,pod) (rate(container_network_receive_bytes_total{namespace!="",pod!="",` + req + `}[2m]))`,
		QContainerNetworkTransmit:  `sum by (namespace,pod) (rate(container_network_transmit_bytes_total{namespace!="",pod!="",` + req + `}[2m]))`,
		QNodeRootCPUUsage:          `sum by (node) (rate(container_cpu_usage_seconds_total{id="/",` + req + `}[2m]))`,
		QNodeRootMemoryWorkingSet:  `max by (node) (max_over_time(container_memory_working_set_bytes{id="/",` + req + `}[2m]))`,
		QNodeRootNetworkReceive:    `sum by (node,interface) (rate(container_network_receive_bytes_total{id="/",interface!~"lxc.*",` + req + `}[2m]))`,
		QNodeRootNetworkTransmit:   `sum by (node,interface) (rate(container_network_transmit_bytes_total{id="/",interface!~"lxc.*",` + req + `}[2m]))`,
	} {
		t.Run(string(q), func(t *testing.T) {
			got, ok := RenderNodeUsage(q, 2*time.Minute, LabelKeys{}, sel, "n1")
			require.True(t, ok)
			assert.Equal(t, want, got)
			assert.True(t, IsNodeUsageQuery(q))
		})
	}
}

// With no request matcher the fixed selector and the node matcher remain, and
// a logical node-root name is never printed as a metric.
func TestRenderNodeUsage_NoRequestMatchers(t *testing.T) {
	got, ok := RenderNodeUsage(QNodeRootCPUUsage, 5*time.Minute, LabelKeys{}, Selector{}, "n1")
	require.True(t, ok)
	assert.Equal(t, `sum by (node) (rate(container_cpu_usage_seconds_total{id="/",node="n1"}[5m]))`, got)
	assert.NotContains(t, got, string(QNodeRootCPUUsage))
}

// Configured label keys replace the default az / env keys on every query.
func TestRenderNodeUsage_ConfiguredLabelKeys(t *testing.T) {
	keys := LabelKeys{AZ: "zone", Env: "tier"}
	sel := Selector{AZ: []string{"a"}, Env: []string{"prod"}, Cluster: []string{"c1"}}
	for q := range nodeUsageRenders {
		got, ok := RenderNodeUsage(q, time.Minute, keys, sel, "n1")
		require.True(t, ok)
		assert.Contains(t, got, `zone="a",tier="prod",cluster="c1"`, q)
		assert.NotContains(t, got, `az=`, q)
		assert.NotContains(t, got, `env=`, q)
	}
}

// Only the two node network queries leave out Cilium's lxc* pod endpoints;
// no other node-usage query carries an interface matcher.
func TestRenderNodeUsage_InterfaceMatcherOnNodeNetworkOnly(t *testing.T) {
	for q := range nodeUsageRenders {
		got, ok := RenderNodeUsage(q, time.Minute, LabelKeys{}, Selector{}, "n1")
		require.True(t, ok)
		if q == QNodeRootNetworkReceive || q == QNodeRootNetworkTransmit {
			assert.Contains(t, got, `{id="/",interface!~"lxc.*",node="n1"}`, q)
			continue
		}
		assert.NotContains(t, got, `interface`, q)
	}
}

// A node name is an escaped literal, never interpreted.
func TestRenderNodeUsage_EscapesNode(t *testing.T) {
	got, ok := RenderNodeUsage(QContainerCPUUsage, time.Minute, LabelKeys{}, Selector{}, `n"1`+"\n")
	require.True(t, ok)
	assert.Contains(t, got, `node="n\"1\n"`)
}

func TestRenderNodeUsage_Refuses(t *testing.T) {
	_, ok := RenderNodeUsage(QContainerCPUUsage, time.Minute, LabelKeys{}, Selector{}, "")
	assert.False(t, ok, "an empty node")
	_, ok = RenderNodeUsage(QPodInfo, time.Minute, LabelKeys{}, Selector{}, "n1")
	assert.False(t, ok, "a query outside the eight")
	assert.False(t, IsNodeUsageQuery(QPodInfo))
	assert.False(t, IsNodeUsageQuery(QKubeletVolumeUsedBytes))
}

// The node-usage queries ride the kubelet family, so every valid routing table
// serves them; the pod-level ones carry namespace like every kubelet query,
// the root-cgroup ones do not.
func TestNodeUsageQueries_FamilyAndDims(t *testing.T) {
	for q := range nodeUsageRenders {
		fam, ok := FamilyOf(q)
		require.True(t, ok, q)
		assert.Equal(t, FamilyKubelet, fam, q)
	}
	for _, q := range []Query{QContainerCPUUsage, QContainerMemoryWorkingSet, QContainerNetworkReceive, QContainerNetworkTransmit} {
		assert.Equal(t, dimsNamespaced, queryDims[q], q)
	}
	for _, q := range []Query{QNodeRootCPUUsage, QNodeRootMemoryWorkingSet, QNodeRootNetworkReceive, QNodeRootNetworkTransmit} {
		assert.Equal(t, dimsClusterScoped, queryDims[q], q)
	}
}
