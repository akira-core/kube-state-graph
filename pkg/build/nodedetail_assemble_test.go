package build_test

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/internal/testlog"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

const (
	qNodeUsage  = promql.QNodeDetailNodeUsage
	qNodePSI    = promql.QNodeDetailNodePressure
	qPodCPU     = promql.QNodeDetailPodCPU
	qPodPSI     = promql.QNodeDetailPodPressure
	qCtrPSI     = promql.QNodeDetailContainerPressure
	qCtrUnder   = promql.QNodeDetailContainerUnderPressure
	qCPUUnder   = promql.QNodeDetailCPUUnderPressure
	qMemUnder   = promql.QNodeDetailMemoryUnderPressure
	qIOUnder    = promql.QNodeDetailIOUnderPressure
	sigWait     = promql.SignalWaiting
	sigStall    = promql.SignalStalled
	sigUse      = promql.SignalUsage
	sigWeight   = promql.SignalWeight
	sigNodeUse  = promql.SignalNodeUsage
	sigThrottle = promql.SignalThrottled
)

func TestResolveNodeDetail_Figures(t *testing.T) {
	got := resolveDetail(t, baseDetail())
	assert.Equal(t, build.PressureAvailable, got.NodePSIStatus)
	assert.Equal(t, build.PressureAvailable, got.PodPSIStatus)
	assert.Equal(t, build.PressureAvailable, got.ContainerPSIStatus)

	figure(t, 0.4, got.CPU.PSI.Waiting)
	figure(t, 0.6, got.CPU.PSI.WaitingPeak)
	assert.Nil(t, got.CPU.PSI.Stalled, "CPU stalled is not defined for a machine")
	figure(t, 0.2, got.Memory.PSI.Stalled)
	figure(t, 8, got.CPU.Usage)
	figure(t, 15, got.CPU.UsageUnderPressure)
	figure(t, 16, got.CPU.Capacity)
	figure(t, 15.0/16, got.CPU.UtilizationUnderPressure)
	figure(t, 0.8, got.CPU.UnattributedShare)
	figure(t, 500, got.Memory.Usage)
	figure(t, 500, got.Memory.UsageUnderPressure)
	figure(t, 0.0625, got.Memory.UtilizationUnderPressure)
	assert.Nil(t, got.IO.Usage)
	assert.Nil(t, got.IO.Capacity)

	p := detailPod(t, got, "x")
	assert.Equal(t, []string{"uid-x"}, p.UIDs)
	figure(t, 2, p.CPU.Usage)
	figure(t, 3, p.CPU.UsageUnderPressure)
	figure(t, 0.2, p.CPU.Share)
	figure(t, 0.95, p.CPU.ThrottledUnderPressure)
	figure(t, 0.2, p.CPU.PSI.Waiting)
	figure(t, 0.4, p.CPU.PSI.WaitingUnderPressure)
	figure(t, 0.2, p.CPU.PSI.Stalled)
	figure(t, 0.2, p.CPU.PSI.StalledUnderPressure)
	figure(t, 100, p.Memory.Usage)
	figure(t, 150, p.Memory.UsageUnderPressure)
	figure(t, 0.3, p.Memory.Share)
	require.NotNil(t, p.CPU.OtherWaitingPods)
	assert.Equal(t, 0, *p.CPU.OtherWaitingPods)

	require.Len(t, p.Containers, 1)
	c := p.Containers[0]
	assert.Equal(t, "app", c.Name)
	figure(t, 0.1, c.IO.Waiting)
	figure(t, 0.3, c.IO.WaitingUnderPressure)
	figure(t, 0.1, c.Memory.Stalled)
	figure(t, 0.3, c.Memory.StalledUnderPressure)

	io := p.IO
	assert.Nil(t, io.Usage)
	assert.Nil(t, io.UsageUnderPressure)
	assert.Nil(t, io.Share)
	assert.Nil(t, io.ThrottledUnderPressure)
	assert.NotNil(t, io.OtherWaitingPods)
	figure(t, 0.4, io.PSI.WaitingUnderPressure)
	assert.Nil(t, got.IO.UnattributedShare)
}

func TestResolveNodeDetail_RatiosAreCappedAndNonFiniteDropped(t *testing.T) {
	u := baseDetail()
	u.set(qNodePSI, "cpu_waiting", new(1.12))
	u.set(qNodePSI, "cpu_waiting_peak", new(math.Inf(1)))
	u.set(qPodPSI, "cpu_waiting", new(12.0))
	u.set(qCPUUnder, sigThrottle, new(1.3*40))
	u.set(qCPUUnder, sigStall, new(math.NaN()))
	got := resolveDetail(t, u)
	figure(t, 1, got.CPU.PSI.Waiting)
	assert.Nil(t, got.CPU.PSI.WaitingPeak)
	p := detailPod(t, got, "x")
	figure(t, 1, p.CPU.PSI.Waiting)
	figure(t, 1, p.CPU.ThrottledUnderPressure)
	assert.Nil(t, p.CPU.PSI.StalledUnderPressure, "a NaN is unknown, not zero")

	u = baseDetail()
	u.set(qCPUUnder, sigThrottle, new(math.NaN()))
	assert.Nil(t, detailPod(t, resolveDetail(t, u), "x").CPU.ThrottledUnderPressure)

	u = baseDetail()
	u.set(qNodePSI, "cpu_waiting_peak", new(1.12))
	u.set(qCPUUnder, sigWait, new(1.12*4))
	u.set(qCtrUnder, "cpu_stalled", new(1.12*4))
	got = resolveDetail(t, u)
	p = detailPod(t, got, "x")
	figure(t, 1, got.CPU.PSI.WaitingPeak)
	figure(t, 1, p.CPU.PSI.WaitingUnderPressure)
	figure(t, 1, p.Containers[0].CPU.StalledUnderPressure)
}

// zeroWeight makes a resource's node waiting 0 at every step.
func zeroWeight(u *detailUpstream, resource string, under promql.Query) {
	u.set(under, sigWeight, new(0.0))
	u.set(qCtrUnder, promql.ResourceSignal(resource, sigWeight), new(0.0))
	u.set(qNodePSI, promql.ResourceSignal(resource, sigWait), new(0.0))
}

func TestResolveNodeDetail_NoPressureObserved(t *testing.T) {
	u := baseDetail()
	u.addPod("y")
	u.pod(qPodPSI, "io_waiting", "a", "y", 5)
	zeroWeight(u, promql.ResourceIO, qIOUnder)
	got := resolveDetail(t, u)
	figure(t, 0, got.IO.PSI.Waiting)
	for _, p := range got.Pods {
		assert.Nil(t, p.IO.PSI.WaitingUnderPressure)
		assert.Nil(t, p.IO.PSI.StalledUnderPressure)
		assert.Nil(t, p.IO.OtherWaitingPods)
	}
	x := detailPod(t, got, "x")
	assert.Nil(t, x.Containers[0].IO.WaitingUnderPressure)
	assert.Nil(t, x.Containers[0].IO.StalledUnderPressure)
	figure(t, 0.1, x.Containers[0].IO.Waiting)
	figure(t, 0.4, x.CPU.PSI.WaitingUnderPressure)

	u = baseDetail()
	zeroWeight(u, promql.ResourceCPU, qCPUUnder)
	got = resolveDetail(t, u)
	assert.Nil(t, got.CPU.UsageUnderPressure)
	assert.Nil(t, got.CPU.UtilizationUnderPressure)
	assert.Nil(t, got.CPU.UnattributedShare)
	p := detailPod(t, got, "x")
	assert.Nil(t, p.CPU.UsageUnderPressure)
	assert.Nil(t, p.CPU.Share)
	assert.Nil(t, p.CPU.ThrottledUnderPressure)
	assert.Nil(t, p.CPU.OtherWaitingPods)
	figure(t, 2, p.CPU.Usage)
}

func TestResolveNodeDetail_NodePressureAbsent(t *testing.T) {
	u := baseDetail()
	delete(u.vecs, qNodePSI)
	// Without node pressure the store weighs nothing.
	for _, q := range []promql.Query{qCPUUnder, qMemUnder, qIOUnder, qCtrUnder} {
		delete(u.vecs, q)
	}
	buf := testlog.Capture(t)
	got := resolveDetail(t, u)
	assert.Equal(t, build.PressureAbsent, got.NodePSIStatus)
	assert.Equal(t, build.NodeDetailNodePSI{}, got.CPU.PSI)
	figure(t, 8, got.CPU.Usage)
	assert.Nil(t, got.CPU.UsageUnderPressure)
	p := detailPod(t, got, "x")
	figure(t, 0.2, p.CPU.PSI.Waiting)
	figure(t, 0.2, p.CPU.PSI.Stalled)
	assert.Nil(t, p.CPU.PSI.WaitingUnderPressure)
	assert.Nil(t, p.CPU.UsageUnderPressure)
	figure(t, 0.1, p.Containers[0].CPU.Waiting)
	assert.Nil(t, p.Containers[0].CPU.WaitingUnderPressure)
	assert.NotContains(t, buf.String(), "level=WARN")
}

func TestResolveNodeDetail_PressureStatus(t *testing.T) {
	t.Run("pod counters all zero", func(t *testing.T) {
		u := baseDetail()
		u.set(qPodPSI, promql.SignalCounterMax, new(0.0))
		got := resolveDetail(t, u)
		assert.Equal(t, build.PressureAllZero, got.PodPSIStatus)
		p := detailPod(t, got, "x")
		assert.Equal(t, build.NodeDetailPSI{}, p.CPU.PSI)
		assert.Equal(t, build.NodeDetailPSI{}, p.IO.PSI)
		assert.Nil(t, p.CPU.OtherWaitingPods)
		figure(t, 3, p.CPU.UsageUnderPressure)
		assert.Equal(t, build.PressureAvailable, got.ContainerPSIStatus)
		assert.NotEmpty(t, p.Containers)
	})
	t.Run("container counters all zero", func(t *testing.T) {
		u := baseDetail()
		u.set(qCtrPSI, promql.SignalCounterMax, new(0.0))
		got := resolveDetail(t, u)
		assert.Equal(t, build.PressureAllZero, got.ContainerPSIStatus)
		assert.Equal(t, build.PressureAvailable, got.PodPSIStatus)
		assert.Empty(t, detailPod(t, got, "x").Containers)
	})
	t.Run("container series only", func(t *testing.T) {
		u := baseDetail()
		delete(u.vecs, qPodPSI)
		got := resolveDetail(t, u)
		assert.Equal(t, build.PressureAbsent, got.PodPSIStatus)
		assert.Equal(t, build.PressureAvailable, got.ContainerPSIStatus)
		p := detailPod(t, got, "x")
		assert.NotEmpty(t, p.Containers)
		assert.Equal(t, build.NodeDetailPSI{}, p.CPU.PSI)
		assert.Nil(t, p.CPU.OtherWaitingPods)
	})
	t.Run("pod series only", func(t *testing.T) {
		u := baseDetail()
		delete(u.vecs, qCtrPSI)
		got := resolveDetail(t, u)
		assert.Equal(t, build.PressureAbsent, got.ContainerPSIStatus)
		p := detailPod(t, got, "x")
		assert.Empty(t, p.Containers)
		figure(t, 0.2, p.CPU.PSI.Waiting)
	})
	t.Run("failed reads", func(t *testing.T) {
		u := baseDetail()
		for _, q := range []promql.Query{qNodePSI, qPodPSI, qCtrPSI} {
			u.errs[q] = errors.New("boom")
		}
		got := resolveDetail(t, u)
		assert.Equal(t, build.PressureFailed, got.NodePSIStatus)
		assert.Equal(t, build.PressureFailed, got.PodPSIStatus)
		assert.Equal(t, build.PressureFailed, got.ContainerPSIStatus)
		assert.Equal(t, build.NodeDetailNodePSI{}, got.IO.PSI)
		p := detailPod(t, got, "x")
		assert.Equal(t, build.NodeDetailPSI{}, p.CPU.PSI)
		assert.Empty(t, p.Containers)
	})
	t.Run("an under-pressure read changes no status", func(t *testing.T) {
		u := baseDetail()
		u.errs[qIOUnder] = errors.New("boom")
		got := resolveDetail(t, u)
		assert.Equal(t, build.PressureAvailable, got.NodePSIStatus)
		assert.Equal(t, build.PressureAvailable, got.PodPSIStatus)
		assert.Equal(t, build.PressureAvailable, got.ContainerPSIStatus)
		assert.Equal(t, []string{"io_under_pressure"}, got.FailedInputs)
		p := detailPod(t, got, "x")
		figure(t, 0.2, p.IO.PSI.Waiting)
		figure(t, 0.2, p.IO.PSI.Stalled)
		assert.Nil(t, p.IO.PSI.WaitingUnderPressure)
		assert.Nil(t, p.IO.OtherWaitingPods)
		figure(t, 3, p.CPU.UsageUnderPressure)
	})
}

func TestResolveNodeDetail_Unknown(t *testing.T) {
	t.Run("absent during the pressure is 0", func(t *testing.T) {
		u := baseDetail()
		u.addPod("y")
		for _, k := range []string{"cpu_waiting", "io_waiting"} {
			u.pod(qPodPSI, k, "a", "y", 5)
		}
		p := detailPod(t, resolveDetail(t, u), "y")
		figure(t, 0, p.CPU.UsageUnderPressure)
		figure(t, 0, p.CPU.Share)
		figure(t, 0, p.Memory.UsageUnderPressure)
		figure(t, 0, p.CPU.PSI.WaitingUnderPressure)
		figure(t, 0, p.IO.PSI.WaitingUnderPressure)
		assert.Nil(t, p.CPU.PSI.StalledUnderPressure, "no stalled series")
		assert.Nil(t, p.CPU.ThrottledUnderPressure, "no limit")
	})
	t.Run("pod no series names", func(t *testing.T) {
		u := baseDetail()
		u.rows = append(u.rows, podRow("a", "api", "uid-api", false))
		p := detailPod(t, resolveDetail(t, u), "api")
		assert.Nil(t, p.CPU.Usage)
		assert.Nil(t, p.CPU.UsageUnderPressure)
		assert.Nil(t, p.CPU.Share)
		assert.Equal(t, build.NodeDetailPSI{}, p.CPU.PSI)
		assert.Empty(t, p.Containers)
		require.NotNil(t, p.CPU.OtherWaitingPods)
		assert.Equal(t, 1, *p.CPU.OtherWaitingPods)
	})
	t.Run("pressure series add no pod and unlisted containers add nothing", func(t *testing.T) {
		u := baseDetail()
		u.pod(qPodPSI, "cpu_waiting", "a", "ghost", 5)
		u.container(qCtrPSI, "cpu_waiting", "a", "ghost", "app", 5)
		got := resolveDetail(t, u)
		require.Len(t, got.Pods, 1)
		assert.Len(t, got.Pods[0].Containers, 1)
	})
	t.Run("usage series alone lists a pod without UIDs", func(t *testing.T) {
		u := baseDetail()
		u.pod(qPodCPU, "", "0", "first", 10)
		got := resolveDetail(t, u)
		require.Len(t, got.Pods, 2)
		assert.Equal(t, "first", got.Pods[0].Name, "ordered by name, not use")
		assert.NotNil(t, got.Pods[0].UIDs)
		assert.Empty(t, got.Pods[0].UIDs)
	})
	t.Run("a memory series alone lists a pod", func(t *testing.T) {
		u := baseDetail()
		u.pod(promql.QNodeDetailPodMemory, "", "b", "mem", 500)
		p := detailPod(t, resolveDetail(t, u), "mem")
		figure(t, 50, p.Memory.Usage)
		assert.Nil(t, p.CPU.Usage)
	})
	t.Run("node usage missing gives no share", func(t *testing.T) {
		u := baseDetail()
		u.set(qCPUUnder, sigNodeUse, nil)
		u.set(qNodeUsage, promql.ResourceCPU, nil)
		got := resolveDetail(t, u)
		assert.Nil(t, got.CPU.Usage)
		assert.Nil(t, got.CPU.UnattributedShare)
		assert.Nil(t, got.CPU.UtilizationUnderPressure)
		assert.Nil(t, detailPod(t, got, "x").CPU.Share)
	})
	t.Run("capacity missing", func(t *testing.T) {
		u := baseDetail()
		delete(u.vecs, promql.QNodeDetailCapacity)
		got := resolveDetail(t, u)
		assert.Nil(t, got.CPU.Capacity)
		assert.Nil(t, got.CPU.UtilizationUnderPressure)
		assert.Empty(t, got.FailedInputs)
		figure(t, 15, got.CPU.UsageUnderPressure)
	})
	t.Run("unattributed share is never below 0", func(t *testing.T) {
		u := baseDetail()
		u.set(qCPUUnder, sigUse, new(90.0))
		got := resolveDetail(t, u)
		figure(t, 0, got.CPU.UnattributedShare)
		figure(t, 1.5, detailPod(t, got, "x").CPU.Share)
	})
}

func TestResolveNodeDetail_PressureAndUsageInDifferentStores(t *testing.T) {
	u := baseDetail()
	// Only the CPU read weighs nothing here: the figures of every resource go.
	delete(u.vecs, qCPUUnder)
	buf := testlog.Capture(t)
	got := resolveDetail(t, u)
	assert.Equal(t, 1, countWarns(buf.String()))
	figure(t, 0.4, got.CPU.PSI.Waiting)
	p := detailPod(t, got, "x")
	figure(t, 2, p.CPU.Usage)
	figure(t, 0.2, p.CPU.PSI.Waiting)
	for _, r := range []build.NodeDetailPodResource{p.CPU, p.Memory, p.IO} {
		assert.Nil(t, r.UsageUnderPressure)
		assert.Nil(t, r.Share)
		assert.Nil(t, r.PSI.WaitingUnderPressure)
		assert.Nil(t, r.PSI.StalledUnderPressure)
		assert.Nil(t, r.OtherWaitingPods)
	}
	assert.Nil(t, p.Containers[0].IO.WaitingUnderPressure)
	assert.Nil(t, got.Memory.UsageUnderPressure)
	assert.Nil(t, got.Memory.UnattributedShare)
}

// The store that weighs the figures may lack a series another store answered the
// plain read with. A signal without any row there is unknown, not 0.
func TestResolveNodeDetail_WeighingStoreLacksASeries(t *testing.T) {
	t.Run("waiting", func(t *testing.T) {
		u := baseDetail()
		for _, k := range []string{sigWait, sigStall} {
			u.set(qCPUUnder, k, nil)
			u.set(qCtrUnder, promql.ResourceSignal(promql.ResourceCPU, k), nil)
		}
		p := detailPod(t, resolveDetail(t, u), "x")
		figure(t, 0.2, p.CPU.PSI.Waiting)
		assert.Nil(t, p.CPU.PSI.WaitingUnderPressure)
		assert.Nil(t, p.CPU.PSI.StalledUnderPressure)
		assert.Nil(t, p.CPU.OtherWaitingPods)
		assert.Nil(t, p.Containers[0].CPU.WaitingUnderPressure)
		assert.Nil(t, p.Containers[0].CPU.StalledUnderPressure)
		figure(t, 3, p.CPU.UsageUnderPressure)
		figure(t, 0.4, p.IO.PSI.WaitingUnderPressure)
		figure(t, 0.3, p.Containers[0].IO.WaitingUnderPressure)
	})
	t.Run("usage", func(t *testing.T) {
		u := baseDetail()
		u.set(qCPUUnder, sigUse, nil)
		got := resolveDetail(t, u)
		p := detailPod(t, got, "x")
		figure(t, 2, p.CPU.Usage)
		assert.Nil(t, p.CPU.UsageUnderPressure)
		assert.Nil(t, p.CPU.Share)
		assert.Nil(t, got.CPU.UnattributedShare, "a remainder of unknown shares is unknown")
		figure(t, 15, got.CPU.UsageUnderPressure)
		figure(t, 0.4, p.CPU.PSI.WaitingUnderPressure)
	})
}

// Each read is answered by one store on its own, so a sum is divided by the
// steps of the read it came from, and is unknown without them.
func TestResolveNodeDetail_SumsAreDividedByTheirOwnSteps(t *testing.T) {
	u := baseDetail()
	u.set(qPodPSI, promql.SignalSteps, new(4.0*detailSteps))
	u.set(qCtrPSI, promql.SignalSteps, new(2.0*detailSteps))
	u.set(qPodCPU, promql.SignalSteps, new(5.0*detailSteps))
	u.set(promql.QNodeDetailPodMemory, promql.SignalSteps, nil)
	got := resolveDetail(t, u)
	p := detailPod(t, got, "x")
	figure(t, 8, got.CPU.Usage)
	figure(t, 0.4, p.CPU.Usage)
	assert.Nil(t, p.Memory.Usage)
	for _, r := range []build.NodeDetailPodResource{p.CPU, p.Memory, p.IO} {
		figure(t, 0.05, r.PSI.Waiting)
		figure(t, 0.05, r.PSI.Stalled)
		figure(t, 0.4, r.PSI.WaitingUnderPressure)
	}
	figure(t, 0.05, p.Containers[0].IO.Waiting)
	figure(t, 0.05, p.Containers[0].IO.Stalled)
}

// The spec's scenarios that state a number. steps and weights are chosen so
// the division gives the scenario's figure.
func TestResolveNodeDetail_Scenarios(t *testing.T) {
	t.Run("short burst in a long window", func(t *testing.T) {
		u := baseDetail()
		u.set(qNodePSI, "cpu_waiting", new(0.128))
		got := resolveDetail(t, u)
		figure(t, 0.128, got.CPU.PSI.Waiting)
		figure(t, 0.6, got.CPU.PSI.WaitingPeak)
	})
	t.Run("scrapes fail while the node is starved", func(t *testing.T) {
		u := baseDetail()
		u.set(qCPUUnder, sigNodeUse, new(15.0*4)) // the store drops the gap from both sides
		figure(t, 0.9375, resolveDetail(t, u).CPU.UtilizationUnderPressure)
	})
	t.Run("short-lived and restarting pods", func(t *testing.T) {
		u := baseDetail()
		u.steps(60)
		u.set(qPodCPU, "", new(10.0)) // 2 cores for 5 of 60 steps
		figure(t, 1.0/6, detailPod(t, resolveDetail(t, u), "x").CPU.Usage)

		u = baseDetail()
		u.steps(288)
		u.set(qPodCPU, "", new(0.8*288))
		figure(t, 0.8, detailPod(t, resolveDetail(t, u), "x").CPU.Usage)
	})
	t.Run("pod that bursts while the node waits, and the one pushed aside", func(t *testing.T) {
		const weight = 12*0.6 + 48*0.01
		u := baseDetail()
		u.steps(60)
		u.set(qPodCPU, "", new(12*13.0+48*1))
		u.rows = append(u.rows, podRow("a", "pushed", "uid-pushed", false))
		u.pod(qPodCPU, "", "a", "pushed", 12*1.5+48*3)
		u.set(qCPUUnder, sigWeight, new(weight))
		u.set(qCPUUnder, sigUse, new(12*0.6*13+48*0.01*1))
		u.pod(qCPUUnder, sigUse, "a", "pushed", 12*0.6*1.5+48*0.01*3)
		got := resolveDetail(t, u)
		burst, pushed := detailPod(t, got, "x").CPU, detailPod(t, got, "pushed").CPU
		figure(t, 3.4, burst.Usage)
		figure(t, 12.25, burst.UsageUnderPressure)
		figure(t, 2.7, pushed.Usage)
		figure(t, 1.59375, pushed.UsageUnderPressure)
	})
	t.Run("daemon outside pods", func(t *testing.T) {
		u := baseDetail()
		u.set(qCPUUnder, sigNodeUse, new(15.0*4))
		u.set(qCPUUnder, sigUse, new(3.0*4))
		got := resolveDetail(t, u)
		figure(t, 0.2, detailPod(t, got, "x").CPU.Share)
		figure(t, 0.8, got.CPU.UnattributedShare)
	})
	t.Run("waiting on an idle node", func(t *testing.T) {
		u := baseDetail()
		u.set(qCPUUnder, sigNodeUse, new(0.5*4))
		u.vecs[promql.QNodeDetailCapacity][0].Value = 8
		figure(t, 0.0625, resolveDetail(t, u).CPU.UtilizationUnderPressure)
	})
	t.Run("two containers waiting together", func(t *testing.T) {
		u := baseDetail()
		u.set(qPodPSI, "cpu_waiting", new(5.0))
		figure(t, 0.5, detailPod(t, resolveDetail(t, u), "x").CPU.PSI.Waiting)
	})
	t.Run("pod that stands still and one slow worker", func(t *testing.T) {
		u := baseDetail()
		u.set(qIOUnder, sigWait, new(0.7*4))
		u.set(qIOUnder, sigStall, new(0.6*4))
		psi := detailPod(t, resolveDetail(t, u), "x").IO.PSI
		figure(t, 0.7, psi.WaitingUnderPressure)
		figure(t, 0.6, psi.StalledUnderPressure)

		u = baseDetail()
		u.set(qPodPSI, "io_waiting", new(10.0))
		u.set(qPodPSI, "io_stalled", new(0.0))
		psi = detailPod(t, resolveDetail(t, u), "x").IO.PSI
		figure(t, 1, psi.Waiting)
		figure(t, 0, psi.Stalled)
	})
	t.Run("main container waits, sidecar does not", func(t *testing.T) {
		u := baseDetail()
		u.set(qCtrUnder, "io_waiting", new(0.7*4))
		u.container(qCtrPSI, "io_waiting", "a", "x", "sidecar", 1)
		u.container(qCtrUnder, "io_waiting", "a", "x", "sidecar", 0.02*4)
		c := detailPod(t, resolveDetail(t, u), "x").Containers
		require.Len(t, c, 2)
		figure(t, 0.7, c[0].IO.WaitingUnderPressure)
		figure(t, 0.02, c[1].IO.WaitingUnderPressure)
	})
	t.Run("container that restarts often", func(t *testing.T) {
		u := baseDetail()
		u.steps(288)
		u.set(qCtrPSI, "cpu_waiting", new(0.2*288))
		c := detailPod(t, resolveDetail(t, u), "x").Containers
		require.Len(t, c, 1)
		figure(t, 0.2, c[0].CPU.Waiting)
	})
	t.Run("throttled pod", func(t *testing.T) {
		figure(t, 0.95, detailPod(t, resolveDetail(t, baseDetail()), "x").CPU.ThrottledUnderPressure)
	})
}

// waitingPods adds pods with a CPU waiting_under_pressure of the given values.
func waitingPods(u *detailUpstream, resource string, under promql.Query, ratios map[string]float64) {
	for name, ratio := range ratios {
		u.addPod(name)
		u.pod(qPodPSI, promql.ResourceSignal(resource, sigWait), "a", name, 1)
		u.pod(under, sigWait, "a", name, ratio*4)
	}
}

func TestResolveNodeDetail_OtherWaitingPods(t *testing.T) {
	others := func(t *testing.T, d build.NodeDetail, name string, of func(build.NodeDetailPod) *int) int {
		t.Helper()
		n := of(detailPod(t, d, name))
		require.NotNil(t, n)
		return *n
	}
	cpu := func(p build.NodeDetailPod) *int { return p.CPU.OtherWaitingPods }
	io := func(p build.NodeDetailPod) *int { return p.IO.OtherWaitingPods }

	t.Run("one pod hurts many", func(t *testing.T) {
		u := baseDetail()
		u.set(qCPUUnder, sigWait, new(0.0))
		waitingPods(u, promql.ResourceCPU, qCPUUnder, map[string]float64{"b": 0.6, "c": 0.4, "d": 0.02})
		got := resolveDetail(t, u)
		assert.Equal(t, 2, others(t, got, "x", cpu))
		assert.Equal(t, 1, others(t, got, "b", cpu))
	})
	t.Run("a pod at the cutoff counts", func(t *testing.T) {
		u := baseDetail()
		u.set(qCPUUnder, sigWait, new(0.0))
		u.set(qCPUUnder, sigWeight, new(1.0))
		u.addPod("b")
		u.pod(qPodPSI, "cpu_waiting", "a", "b", 1)
		u.pod(qCPUUnder, sigWait, "a", "b", build.NodeDetailWaitingThreshold)
		assert.Equal(t, 1, others(t, resolveDetail(t, u), "x", cpu))
	})
	t.Run("only the limited pod waited", func(t *testing.T) {
		assert.Equal(t, 0, others(t, resolveDetail(t, baseDetail()), "x", cpu))
	})
	t.Run("pods held up by storage", func(t *testing.T) {
		u := baseDetail()
		u.set(qNodePSI, "io_waiting_peak", new(0.8))
		u.set(qIOUnder, sigWait, new(0.05*4))
		waitingPods(u, promql.ResourceIO, qIOUnder, map[string]float64{"b": 0.7, "c": 0.5})
		got := resolveDetail(t, u)
		figure(t, 0.8, got.IO.PSI.WaitingPeak)
		figure(t, 0.7, detailPod(t, got, "b").IO.PSI.WaitingUnderPressure)
		figure(t, 0.5, detailPod(t, got, "c").IO.PSI.WaitingUnderPressure)
		assert.Equal(t, 2, others(t, got, "x", io))
	})
	for name, mutate := range map[string]func(*detailUpstream){
		"pod pressure absent": func(u *detailUpstream) { delete(u.vecs, qPodPSI) },
		"pod pressure failed": func(u *detailUpstream) { u.errs[qPodPSI] = errors.New("boom") },
		"missing for one resource": func(u *detailUpstream) {
			u.set(qPodPSI, "io_waiting", nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			u := baseDetail()
			mutate(u)
			assert.Nil(t, detailPod(t, resolveDetail(t, u), "x").IO.OtherWaitingPods)
		})
	}
}

func countWarns(log string) int {
	return strings.Count(log, "level=WARN")
}
