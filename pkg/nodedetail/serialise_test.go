package nodedetail_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/nodedetail"
)

func encode(t *testing.T, d build.NodeDetail) string {
	t.Helper()
	b, err := json.Marshal(nodedetail.Serialise(d))
	require.NoError(t, err)
	return string(b)
}

// Unknown figures, empty psi objects, empty container lists and failed inputs
// are absent; pods and uids are arrays even when empty.
func TestSerialise_LeavesOutWhatIsNotKnown(t *testing.T) {
	empty := build.NodeDetail{
		Cluster: "zone-a-prod-c1", Node: "worker-1",
		NodePSIStatus: build.PressureAbsent, PodPSIStatus: build.PressureFailed,
		ContainerPSIStatus: build.PressureAllZero,
	}
	const emptyNode = `"node":{"cluster":"zone-a-prod-c1","name":"worker-1","psi_status":"absent","cpu":{},"memory":{},"io":{}},` +
		`"pod_psi_status":"failed","container_psi_status":"all_zero","waiting_threshold":0.1`

	assert.JSONEq(t, `{"apiVersion":"v1",`+emptyNode+`,"pods":[]}`, encode(t, empty))

	onePod := empty
	onePod.Pods = []build.NodeDetailPod{{Namespace: "a", Name: "x", Containers: []build.NodeDetailContainer{}}}
	assert.JSONEq(t, `{"apiVersion":"v1",`+emptyNode+`,"pods":[`+
		`{"namespace":"a","name":"x","uids":[],"host_network":false,"cpu":{},"memory":{},"io":{}}]}`, encode(t, onePod))
}

// A known 0 is present, ratios sit in psi and nowhere else, and every figure
// has 6 significant digits.
func TestSerialise_Figures(t *testing.T) {
	long := func() *float64 { return new(1.23456789) }
	zero := func() *float64 { return new(0.0) }
	nodePSI := build.NodeDetailNodePSI{Waiting: long(), WaitingPeak: zero(), Stalled: long()}
	node := build.NodeDetailNodeResource{
		PSI: nodePSI, Usage: long(), UsageUnderPressure: long(), Capacity: new(67_108_864_123.0),
		UtilizationUnderPressure: long(), UnattributedShare: zero(),
	}
	psi := build.NodeDetailPSI{Waiting: zero(), WaitingUnderPressure: long(), Stalled: long(), StalledUnderPressure: long()}
	pod := build.NodeDetailPodResource{
		PSI: psi, Usage: long(), UsageUnderPressure: long(), Share: long(),
		ThrottledUnderPressure: long(), OtherWaitingPods: new(0),
	}
	got := encode(t, build.NodeDetail{
		CPU: node,
		Pods: []build.NodeDetailPod{{
			Namespace: "a", Name: "x", UIDs: []string{"u1", "u2"}, HostNetwork: true,
			Application: "web-prod",
			CPU:         pod,
			Containers:  []build.NodeDetailContainer{{Name: "app", CPU: psi}},
		}},
		FailedInputs: []string{"capacity"},
	})

	const (
		n   = `1.23457`
		psj = `{"waiting":0,"waiting_under_pressure":` + n + `,"stalled":` + n + `,"stalled_under_pressure":` + n + `}`
	)
	assert.JSONEq(t, `{"apiVersion":"v1",
		"node":{"cluster":"","name":"","psi_status":"",
			"cpu":{"psi":{"waiting":`+n+`,"waiting_peak":0,"stalled":`+n+`},"usage":`+n+`,"usage_under_pressure":`+n+`,
				"capacity":67108900000,"utilization_under_pressure":`+n+`,"unattributed_share":0},
			"memory":{},"io":{}},
		"pod_psi_status":"","container_psi_status":"","waiting_threshold":0.1,
		"pods":[{"namespace":"a","name":"x","uids":["u1","u2"],"host_network":true,"application":"web-prod",
			"cpu":{"psi":`+psj+`,"usage":`+n+`,"usage_under_pressure":`+n+`,"share":`+n+`,
				"throttled_under_pressure":`+n+`,"other_waiting_pods":0},
			"memory":{},"io":{},
			"containers":[{"name":"app","cpu":{"psi":`+psj+`},"memory":{},"io":{}}]}],
		"failed_inputs":["capacity"]}`, got)

	var top map[string]any
	require.NoError(t, json.Unmarshal([]byte(got), &top))
	for _, key := range []string{"start", "end", "clusters", "elements"} {
		assert.NotContains(t, top, key)
	}
}

func TestSerialise_SharesNothingWithTheDetail(t *testing.T) {
	d := build.NodeDetail{
		Pods:         []build.NodeDetailPod{{UIDs: []string{"u1"}, CPU: build.NodeDetailPodResource{OtherWaitingPods: new(1)}}},
		FailedInputs: []string{"capacity"},
	}
	body := nodedetail.Serialise(d)
	d.Pods[0].UIDs[0], *d.Pods[0].CPU.OtherWaitingPods, d.FailedInputs[0] = "changed", 9, "changed"

	assert.Equal(t, []string{"u1"}, body.Pods[0].UIDs)
	assert.Equal(t, 1, *body.Pods[0].CPU.OtherWaitingPods)
	assert.Equal(t, []string{"capacity"}, body.FailedInputs)
}
