package promql

import (
	"fmt"
	"slices"
	"strings"
)

// labelProjection reads a family as an aggregation over the labels its Go
// readers use, so the store drops every other label, and every series that
// differs only in one, before it answers.
type labelProjection struct {
	op     string // aggregation operator
	over   string // range function under it
	labels []string
}

const (
	overLast     = "last_over_time"
	overLastSeen = "tlast_over_time"
)

// presence is the projection of an info family: its readers use the label set
// alone, so every row's value is the constant 1 of `group`.
func presence(labels ...string) labelProjection {
	return labelProjection{op: "group", over: overLast, labels: labels}
}

// lastSeen is the projection of a family whose reader compares when each label
// set was last seen. tlast_over_time (MetricsQL) is each series' last-sample
// timestamp in Unix seconds, and `max` keeps the latest of the series folded
// into one row.
func lastSeen(labels ...string) labelProjection {
	return labelProjection{op: "max", over: overLastSeen, labels: labels}
}

// readerLabels is the contract between Render and the readers of its largest
// kube-state-metrics families: the labels pkg/build reads from each, beside the
// cluster identity (`cluster` and the configured zone and environment keys)
// that every projection carries.
//
// A label a reader uses and its entry lacks reads as absent, with no error:
// extend the entry in the change that starts reading the label.
// TestBuild_ProjectedReadsBuildTheSameGraph in pkg/build builds one estate with
// and without the projection and fails on a difference.
//
// Listed are the families whose series count grows with pods, containers or
// kept history, and whose readers do not depend on row order, save for one UID on
// two nodes at once in kube_pod_info, where the first row wins. The rest return
// few rows, or are read in ways a label list cannot state (kube_node_labels:
// every label_* key), or keep the last row of a key (kube_service_info,
// kube_endpointslice_labels).
//
// The restricted renders (RenderScoped and the others that name their objects)
// do not project.
var readerLabels = map[Query]labelProjection{
	QPodInfo:                presence("namespace", "pod", "uid", "node", "pod_ip"),
	QPodOwner:               presence("namespace", "pod", "owner_kind", "owner_name", "owner_is_controller"),
	QReplicaSetOwner:        presence("namespace", "replicaset", "owner_kind", "owner_name"),
	QJobOwner:               presence("namespace", "job_name", "owner_kind", "owner_name", "owner_is_controller"),
	QEndpointSliceEndpoints: presence("namespace", "endpointslice", "targetref_kind", "targetref_namespace", "targetref_name"),
	QReplicaSetLabels:       presence("namespace", "replicaset", InstanceLabel),
	QJobLabels:              presence("namespace", "job_name", InstanceLabel),
	QReplicaSetAnnotations:  presence("namespace", "replicaset", TrackingIDLabel),
	QJobAnnotations:         presence("namespace", "job_name", TrackingIDLabel),

	// A container that changed image in the window has one label set per image,
	// and the reader keeps the one seen last.
	QPodContainerInfo: lastSeen("namespace", "pod", "container", "image"),
}

// render wraps q's range read, whose selector and window are already rendered.
// A configured key that names a projected label is listed once.
func (p labelProjection) render(q Query, selector, window string, keys LabelKeys) string {
	keys = keys.OrDefault()
	by := make([]string, 0, len(p.labels)+3)
	for _, l := range slices.Concat([]string{"cluster", keys.AZ, keys.Env}, p.labels) {
		if !slices.Contains(by, l) {
			by = append(by, l)
		}
	}
	return fmt.Sprintf(`%s by (%s) (%s(%s%s[%s]))`, p.op, strings.Join(by, ","), p.over, q, selector, window)
}

// valueIsLastSeen reports whether the values of a query are last-sample
// timestamps, so of two backends holding one series the greater one is right.
func valueIsLastSeen(fam Family, q Query) bool {
	return fam == FamilyAlerts || readerLabels[q].over == overLastSeen
}
