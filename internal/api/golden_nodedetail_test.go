package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// nodeDetailGoldenDir is apart from testdata/golden, whose every file is
// covered by the graph body version: a node detail is never stored under it.
const nodeDetailGoldenDir = "golden-node-detail"

// TestGolden_NodeDetailResponses snapshots the /v1/node-detail body. Every
// fixture is what the store's queries return over a one-hour window of 60 steps:
// plain sums over the steps, and sums weighted by the node's waiting ratio.
func TestGolden_NodeDetailResponses(t *testing.T) {
	scenarios := map[string]*nodeDetailUpstream{
		"contended":     contendedNodeUpstream(),
		"self-limited":  selfLimitedUpstream(),
		"no-pressure":   noPressureUpstream(),
		"failed-inputs": failedInputsUpstream(),
	}
	for name, u := range scenarios {
		t.Run(name, func(t *testing.T) {
			rec := serveNodeDetail(t, nodeDetailServer(t, u, nil), nodeDetailQuery(nil))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			compareNodeDetailGolden(t, name+".json", rec.Body.Bytes())
		})
	}
}

func compareNodeDetailGolden(t *testing.T, file string, body []byte) {
	t.Helper()
	var indented bytes.Buffer
	require.NoError(t, json.Indent(&indented, body, "", "  "))
	got := append(indented.Bytes(), '\n')
	path := filepath.Join("testdata", nodeDetailGoldenDir, file)

	if *update {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, got, 0o644))
		return
	}

	want, err := os.ReadFile(path)
	require.NoErrorf(t, err, "read golden (run with -update)")
	assert.Truef(t, bytes.Equal(want, got), "golden mismatch for %s\n--- want\n%s\n--- got\n%s", file, want, got)
}

// controlledBy names the direct controller of a listed pod in its
// kube_pod_info row.
func (u *nodeDetailUpstream) controlledBy(pod, kind, name string) {
	for _, row := range u.rows {
		if row["pod"] == model.LabelValue(pod) {
			row["created_by_kind"], row["created_by_name"] = model.LabelValue(kind), model.LabelValue(name)
		}
	}
}

// controllerRow adds one series of a controller family in namespace of the
// request's identity.
func (u *nodeDetailUpstream) controllerRow(q promql.Query, namespace string, labels ...string) {
	u.add(q, 1, append([]string{"az", "zone-a", "env", "prod", "cluster", "c1", "namespace", namespace}, labels...)...)
}

// podSignal adds one figure of a pod; containerSignal one of a container.
func (u *nodeDetailUpstream) podSignal(q promql.Query, signal, namespace, pod string, value float64) {
	u.add(q, value, "signal", signal, "namespace", namespace, "pod", pod)
}

func (u *nodeDetailUpstream) containerSignal(q promql.Query, signal, namespace, pod, container string, value float64) {
	u.add(q, value, "signal", signal, "namespace", namespace, "pod", pod, "container", container)
}

func (u *nodeDetailUpstream) signal(q promql.Query, signal string, value float64) {
	u.add(q, value, "signal", signal)
}

func (u *nodeDetailUpstream) podUsage(namespace, pod string, cpuSum, memorySum float64) {
	u.listPod(namespace, pod)
	u.add(promql.QNodeDetailPodCPU, cpuSum, "namespace", namespace, "pod", pod)
	u.add(promql.QNodeDetailPodMemory, memorySum, "namespace", namespace, "pod", pod)
}

// nodeRatios is the node's mean and highest waiting on one resource, and, where
// the kernel defines it, the mean in which every task was stalled.
func (u *nodeDetailUpstream) nodeRatios(resource string, waiting, peak float64, stalled ...float64) {
	q := promql.QNodeDetailNodePressure
	u.signal(q, promql.ResourceSignal(resource, promql.SignalWaiting), waiting)
	u.signal(q, promql.ResourceSignal(resource, promql.SignalWaitingPeak), peak)
	for _, s := range stalled {
		u.signal(q, promql.ResourceSignal(resource, promql.SignalStalled), s)
	}
}

// waits is one pod's waiting and stalled sums on one resource over the 60
// steps, plain and weighted by the node's waiting.
type waits struct{ waiting, stalled, waitingUnder, stalledUnder float64 }

func (u *nodeDetailUpstream) podWaits(under promql.Query, resource, namespace, pod string, w waits) {
	q := promql.QNodeDetailPodPressure
	u.podSignal(q, promql.ResourceSignal(resource, promql.SignalWaiting), namespace, pod, w.waiting)
	u.podSignal(q, promql.ResourceSignal(resource, promql.SignalStalled), namespace, pod, w.stalled)
	if w.waitingUnder > 0 {
		u.podSignal(under, promql.SignalWaiting, namespace, pod, w.waitingUnder)
		u.podSignal(under, promql.SignalStalled, namespace, pod, w.stalledUnder)
	}
}

func (u *nodeDetailUpstream) containerWaits(resource, namespace, pod, container string, w waits) {
	u.containerSignal(promql.QNodeDetailContainerPressure,
		promql.ResourceSignal(resource, promql.SignalWaiting), namespace, pod, container, w.waiting)
	u.containerSignal(promql.QNodeDetailContainerPressure,
		promql.ResourceSignal(resource, promql.SignalStalled), namespace, pod, container, w.stalled)
	if w.waitingUnder > 0 {
		u.containerSignal(promql.QNodeDetailContainerUnderPressure,
			promql.ResourceSignal(resource, promql.SignalWaiting), namespace, pod, container, w.waitingUnder)
		u.containerSignal(promql.QNodeDetailContainerUnderPressure,
			promql.ResourceSignal(resource, promql.SignalStalled), namespace, pod, container, w.stalledUnder)
	}
}

// limited gives a container the CFS periods of a CPU limit that stopped it in a
// share of them.
func (u *nodeDetailUpstream) limited(under promql.Query, namespace, pod, container string, share float64) {
	const periods = 100
	u.containerSignal(under, promql.SignalThrottled, namespace, pod, container, share*periods)
	u.containerSignal(under, promql.SignalPeriods, namespace, pod, container, periods)
}

const gib = 1 << 30

// contendedNodeUpstream is a 16-core node whose CPU waiting ratio was 0.6 for 12
// of 60 steps and 0.01 for the rest, so the CPU weights sum to 7.68. batch/hog
// used 13 cores in those 12 steps and 1 otherwise; shop/web fell from 3 cores
// to 1.5, shop/api
// used half a core, and the node as a whole 15.5 cores then and 6 otherwise.
// Memory never waited, and I/O waited at 0.05 throughout (weight 3).
func contendedNodeUpstream() *nodeDetailUpstream {
	u := newNodeDetailUpstream()
	u.steps(60)
	u.podUsage("batch", "hog", 204, 60*8*gib)
	u.podUsage("shop", "api", 30, 60*2*gib)
	u.podUsage("shop", "web", 162, 60*1*gib)

	// hog is a CronJob's pod whose label and annotation differ, web a
	// Deployment's with a label, and api names no controller.
	u.controlledBy("hog", "Job", "hog-29")
	u.controllerRow(promql.QJobOwner, "batch", "job_name", "hog-29", "owner_kind", "CronJob", "owner_name", "hog", "owner_is_controller", "true")
	u.controllerRow(promql.QCronJobLabels, "batch", "cronjob", "hog", promql.InstanceLabel, "batch-jobs")
	u.controllerRow(promql.QCronJobAnnotations, "batch", "cronjob", "hog", "annotation_argocd_argoproj_io_tracking_id", "batch:batch/CronJob:batch/hog")
	u.controlledBy("web", "ReplicaSet", "web-6c9")
	u.controllerRow(promql.QReplicaSetOwner, "shop", "replicaset", "web-6c9", "owner_kind", "Deployment", "owner_name", "web")
	u.controllerRow(promql.QDeploymentLabels, "shop", "deployment", "web", promql.InstanceLabel, "web-prod")

	u.signal(promql.QNodeDetailNodeUsage, promql.ResourceCPU, 474)
	u.signal(promql.QNodeDetailNodeUsage, promql.ResourceMemory, 60*12*gib)
	u.add(promql.QNodeDetailCapacity, 16, "resource", promql.ResourceCPU)
	u.add(promql.QNodeDetailCapacity, 64*gib, "resource", promql.ResourceMemory)

	u.nodeRatios(promql.ResourceCPU, 0.128, 0.6)
	u.nodeRatios(promql.ResourceMemory, 0, 0, 0)
	u.nodeRatios(promql.ResourceIO, 0.05, 0.05, 0.02)

	cpu, mem, io := promql.QNodeDetailCPUUnderPressure, promql.QNodeDetailMemoryUnderPressure, promql.QNodeDetailIOUnderPressure
	u.signal(cpu, promql.SignalWeight, 7.68)
	u.signal(cpu, promql.SignalNodeUsage, 114.48)
	u.podSignal(cpu, promql.SignalUsage, "batch", "hog", 94.08)
	u.podSignal(cpu, promql.SignalUsage, "shop", "api", 3.84)
	u.podSignal(cpu, promql.SignalUsage, "shop", "web", 12.24)
	// hog has a CPU limit it barely reaches.
	u.limited(cpu, "batch", "hog", "main", 0.01)
	u.signal(mem, promql.SignalWeight, 0)
	u.signal(io, promql.SignalWeight, 3)

	u.podWaits(cpu, promql.ResourceCPU, "batch", "hog", waits{1.2, 0, 0.1536, 0})
	u.podWaits(cpu, promql.ResourceCPU, "shop", "api", waits{5.28, 1.2, 2.8848, 0.768})
	u.podWaits(cpu, promql.ResourceCPU, "shop", "web", waits{7.68, 2.4, 4.3248, 1.536})
	for _, p := range [][2]string{{"batch", "hog"}, {"shop", "api"}, {"shop", "web"}} {
		u.podWaits(mem, promql.ResourceMemory, p[0], p[1], waits{})
	}
	u.podWaits(io, promql.ResourceIO, "batch", "hog", waits{1.2, 0.6, 0.06, 0.03})
	u.podWaits(io, promql.ResourceIO, "shop", "api", waits{12, 6, 0.6, 0.3})
	u.podWaits(io, promql.ResourceIO, "shop", "web", waits{0.6, 0, 0.03, 0})
	u.signal(promql.QNodeDetailPodPressure, promql.SignalCounterMax, 5400)

	u.containerWaits(promql.ResourceCPU, "batch", "hog", "main", waits{1.2, 0, 0.1536, 0})
	u.containerWaits(promql.ResourceCPU, "shop", "web", "app", waits{7.2, 2.4, 4.2, 1.536})
	u.containerWaits(promql.ResourceCPU, "shop", "web", "sidecar", waits{0.6, 0, 0.0768, 0})
	for _, c := range []struct {
		pod, container string
		io             waits
	}{
		{"hog", "main", waits{1.2, 0.6, 0.06, 0.03}},
		{"web", "app", waits{0.6, 0, 0.03, 0}},
		{"web", "sidecar", waits{}},
	} {
		namespace := "shop"
		if c.pod == "hog" {
			namespace = "batch"
		}
		u.containerWaits(promql.ResourceMemory, namespace, c.pod, c.container, waits{})
		u.containerWaits(promql.ResourceIO, namespace, c.pod, c.container, c.io)
	}
	u.signal(promql.QNodeDetailContainerPressure, promql.SignalCounterMax, 5400)
	under := promql.QNodeDetailContainerUnderPressure
	u.signal(under, promql.ResourceSignal(promql.ResourceCPU, promql.SignalWeight), 7.68)
	u.signal(under, promql.ResourceSignal(promql.ResourceMemory, promql.SignalWeight), 0)
	u.signal(under, promql.ResourceSignal(promql.ResourceIO, promql.SignalWeight), 3)
	return u
}

// selfLimitedUpstream is an idle 8-core node whose CPU waiting ratio was 0.74
// throughout (weight 44.4) because shop/limited was held back by its own CPU
// limit in 95 % of its periods, while about 0.6 cores were busy.
func selfLimitedUpstream() *nodeDetailUpstream {
	u := newNodeDetailUpstream()
	u.steps(60)
	u.podUsage("shop", "limited", 30, 60*gib)
	u.podUsage("shop", "quiet", 0.6, 60*gib/4)

	u.signal(promql.QNodeDetailNodeUsage, promql.ResourceCPU, 36)
	u.signal(promql.QNodeDetailNodeUsage, promql.ResourceMemory, 60*3*gib)
	u.add(promql.QNodeDetailCapacity, 8, "resource", promql.ResourceCPU)
	u.add(promql.QNodeDetailCapacity, 32*gib, "resource", promql.ResourceMemory)
	u.nodeRatios(promql.ResourceCPU, 0.74, 0.74)

	cpu := promql.QNodeDetailCPUUnderPressure
	u.signal(cpu, promql.SignalWeight, 44.4)
	u.signal(cpu, promql.SignalNodeUsage, 26.64)
	u.podSignal(cpu, promql.SignalUsage, "shop", "limited", 22.2)
	u.podSignal(cpu, promql.SignalUsage, "shop", "quiet", 0.444)
	u.limited(cpu, "shop", "limited", "app", 0.95)
	u.podWaits(cpu, promql.ResourceCPU, "shop", "limited", waits{44.4, 6, 32.856, 4.44})
	u.podWaits(cpu, promql.ResourceCPU, "shop", "quiet", waits{0.6, 0, 0.444, 0})
	u.signal(promql.QNodeDetailPodPressure, promql.SignalCounterMax, 2700)

	u.nodeRatios(promql.ResourceMemory, 0, 0, 0)
	u.nodeRatios(promql.ResourceIO, 0, 0, 0)
	u.signal(promql.QNodeDetailMemoryUnderPressure, promql.SignalWeight, 0)
	u.signal(promql.QNodeDetailIOUnderPressure, promql.SignalWeight, 0)
	under := promql.QNodeDetailContainerUnderPressure
	u.signal(under, promql.ResourceSignal(promql.ResourceCPU, promql.SignalWeight), 44.4)
	u.signal(under, promql.ResourceSignal(promql.ResourceMemory, promql.SignalWeight), 0)
	u.signal(under, promql.ResourceSignal(promql.ResourceIO, promql.SignalWeight), 0)
	u.containerWaits(promql.ResourceCPU, "shop", "limited", "app", waits{44.4, 6, 32.856, 4.44})
	u.containerWaits(promql.ResourceCPU, "shop", "quiet", "app", waits{0.6, 0, 0.444, 0})
	u.signal(promql.QNodeDetailContainerPressure, promql.SignalCounterMax, 2700)
	for _, pod := range []string{"limited", "quiet"} {
		u.podWaits(promql.QNodeDetailMemoryUnderPressure, promql.ResourceMemory, "shop", pod, waits{})
		u.podWaits(promql.QNodeDetailIOUnderPressure, promql.ResourceIO, "shop", pod, waits{})
		u.containerWaits(promql.ResourceMemory, "shop", pod, "app", waits{})
		u.containerWaits(promql.ResourceIO, "shop", pod, "app", waits{})
	}
	return u
}

// noPressureUpstream is a node whose store holds usage and capacity but no
// pressure series at all.
func noPressureUpstream() *nodeDetailUpstream {
	u := newNodeDetailUpstream()
	u.steps(60, promql.QNodeDetailPodPressure, promql.QNodeDetailContainerPressure)
	u.podUsage("shop", "api", 60, 60*2*gib)
	u.podUsage("shop", "web", 162, 60*gib)
	u.signal(promql.QNodeDetailNodeUsage, promql.ResourceCPU, 300)
	u.signal(promql.QNodeDetailNodeUsage, promql.ResourceMemory, 60*5*gib)
	u.add(promql.QNodeDetailCapacity, 16, "resource", promql.ResourceCPU)
	u.add(promql.QNodeDetailCapacity, 64*gib, "resource", promql.ResourceMemory)
	return u
}

// failedInputsUpstream is the contended node with its capacity, container
// pressure, I/O under-pressure and CronJob label reads failing.
func failedInputsUpstream() *nodeDetailUpstream {
	u := contendedNodeUpstream()
	for _, q := range []promql.Query{
		promql.QNodeDetailCapacity, promql.QNodeDetailContainerPressure, promql.QNodeDetailIOUnderPressure,
		promql.QCronJobLabels,
	} {
		u.errs[string(q)] = errors.New("boom")
	}
	return u
}
