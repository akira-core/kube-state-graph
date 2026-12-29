package build

import (
	"fmt"
	"slices"
	"time"

	"github.com/prometheus/common/model"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// ApplicationSource chooses what the ArgoCD Application of a pod, Service or
// claim is read from. The two sources are exclusive: the other one is neither
// queried nor used where the selected one gives nothing. The zero value means
// label.
type ApplicationSource string

const (
	// ApplicationSourceLabel reads the app.kubernetes.io/instance label.
	ApplicationSourceLabel ApplicationSource = "label"
	// ApplicationSourceAnnotation reads the argocd.argoproj.io/tracking-id
	// annotation, for estates where the label is absent or holds something
	// else, such as a Helm release name.
	ApplicationSourceAnnotation ApplicationSource = "annotation"
)

// Valid reports whether s is a source this package reads.
func (s ApplicationSource) Valid() bool {
	switch s {
	case "", ApplicationSourceLabel, ApplicationSourceAnnotation:
		return true
	default:
		return false
	}
}

// validate rejects an unknown source. build.New cannot return an error, so
// every build and lookup calls this before its first query.
func (s ApplicationSource) validate() error {
	if s.Valid() {
		return nil
	}
	return fmt.Errorf("unknown application source %q: must be %q or %q",
		string(s), ApplicationSourceLabel, ApplicationSourceAnnotation)
}

// families is the one table of what s reads. Every place that issues, scopes,
// tallies or parses an Application family asks it.
func (s ApplicationSource) families() *applicationFamilies {
	if s == ApplicationSourceAnnotation {
		return &annotationFamilies
	}
	return &labelFamilies
}

// other is the source s excludes.
func (s ApplicationSource) other() ApplicationSource {
	if s == ApplicationSourceAnnotation {
		return ApplicationSourceLabel
	}
	return ApplicationSourceAnnotation
}

// controllerFamily binds one object kind to a kube-state-metrics family that
// describes it, to that family's resource-identity label and to the slot its
// rows land in. The Job families' identity label is `job_name`, NOT `job` —
// kube-state-metrics avoids Prometheus' reserved `job` target label.
type controllerFamily struct {
	kind      string
	query     promql.Query
	nameLabel model.LabelName
	slot      func(*topologyVectors) *model.Vector
}

// applicationFamilies is one source: the families it reads and how a row of
// them names an Application.
type applicationFamilies struct {
	// controllers is the complete set of pod controller kinds a stock
	// kube-state-metrics can describe. A resolved owner kind absent from it —
	// ReplicationController, Node (static / mirror pods), or any CRD
	// controller such as argo-rollouts Rollout or OpenKruise CloneSet —
	// resolves no Application, keeps the pod's owner attribute, and never
	// fails the build.
	controllers []controllerFamily
	service     controllerFamily
	claim       controllerFamily
	// valueLabel carries the raw value and parse derives the Application from
	// it, "" when it names none.
	valueLabel model.LabelName
	parse      func(raw string) string
	// renderRoots restricts a controller family or the claim family to root
	// Applications; rootReserve is what each chunk pays for it once.
	renderRoots func(q promql.Query, window time.Duration, keys promql.LabelKeys, sel promql.Selector, apps []string) (string, bool)
	rootReserve int
}

var annotationFamilies = applicationFamilies{
	controllers: []controllerFamily{
		{"Deployment", promql.QDeploymentAnnotations, "deployment", func(v *topologyVectors) *model.Vector { return &v.DeploymentAnnotations }},
		{"StatefulSet", promql.QStatefulSetAnnotations, "statefulset", func(v *topologyVectors) *model.Vector { return &v.StatefulSetAnnotations }},
		{"DaemonSet", promql.QDaemonSetAnnotations, "daemonset", func(v *topologyVectors) *model.Vector { return &v.DaemonSetAnnotations }},
		{"ReplicaSet", promql.QReplicaSetAnnotations, "replicaset", func(v *topologyVectors) *model.Vector { return &v.ReplicaSetAnnotations }},
		{"Job", promql.QJobAnnotations, "job_name", func(v *topologyVectors) *model.Vector { return &v.JobAnnotations }},
		{"CronJob", promql.QCronJobAnnotations, "cronjob", func(v *topologyVectors) *model.Vector { return &v.CronJobAnnotations }},
	},
	service:     controllerFamily{"Service", promql.QServiceAnnotations, "service", func(v *topologyVectors) *model.Vector { return &v.ServiceAnnotations }},
	claim:       controllerFamily{"PersistentVolumeClaim", promql.QPVCAnnotations, promql.ClaimLabel, func(v *topologyVectors) *model.Vector { return &v.PVCAnnotations }},
	valueLabel:  promql.TrackingIDLabel,
	parse:       argoAppName,
	renderRoots: promql.RenderTrackingIDScoped,
	rootReserve: promql.TrackingIDWrapperCost,
}

var labelFamilies = applicationFamilies{
	controllers: []controllerFamily{
		{"Deployment", promql.QDeploymentLabels, "deployment", func(v *topologyVectors) *model.Vector { return &v.DeploymentLabels }},
		{"StatefulSet", promql.QStatefulSetLabels, "statefulset", func(v *topologyVectors) *model.Vector { return &v.StatefulSetLabels }},
		{"DaemonSet", promql.QDaemonSetLabels, "daemonset", func(v *topologyVectors) *model.Vector { return &v.DaemonSetLabels }},
		{"ReplicaSet", promql.QReplicaSetLabels, "replicaset", func(v *topologyVectors) *model.Vector { return &v.ReplicaSetLabels }},
		{"Job", promql.QJobLabels, "job_name", func(v *topologyVectors) *model.Vector { return &v.JobLabels }},
		{"CronJob", promql.QCronJobLabels, "cronjob", func(v *topologyVectors) *model.Vector { return &v.CronJobLabels }},
	},
	service:    controllerFamily{"Service", promql.QServiceLabels, "service", func(v *topologyVectors) *model.Vector { return &v.ServiceLabels }},
	claim:      controllerFamily{"PersistentVolumeClaim", promql.QPVCLabels, promql.ClaimLabel, func(v *topologyVectors) *model.Vector { return &v.PVCLabels }},
	valueLabel: promql.InstanceLabel,
	// The value is the Application as it stands.
	parse:       func(raw string) string { return raw },
	renderRoots: promql.RenderInstanceLabelScoped,
}

// all is every family of the source: the controllers, the Service, the claim.
func (f *applicationFamilies) all() []controllerFamily {
	return slices.Concat(f.controllers, []controllerFamily{f.service, f.claim})
}

// reads reports whether q is a family of the source.
func (f *applicationFamilies) reads(q promql.Query) bool {
	return slices.ContainsFunc(f.all(), func(fam controllerFamily) bool { return fam.query == q })
}

// controller is the family describing one owner kind.
func (f *applicationFamilies) controller(kind string) (controllerFamily, bool) {
	i := slices.IndexFunc(f.controllers, func(fam controllerFamily) bool { return fam.kind == kind })
	if i < 0 {
		return controllerFamily{}, false
	}
	return f.controllers[i], true
}

// jobQuery is the family that says whether a Job has an Application of its
// own. Without it the Job → CronJob hop must not run.
func (f *applicationFamilies) jobQuery() promql.Query {
	fam, _ := f.controller("Job")
	return fam.query
}

// better reports whether raw should replace best ("" when nothing is picked
// yet): among the values that name an Application the lexically-smallest raw
// one wins. Usability comes BEFORE the comparison: ':' sorts below every letter
// and digit, so a malformed ":apps/..." tracking-id would otherwise win and
// suppress a valid one.
func (f *applicationFamilies) better(best, raw string) bool {
	return f.parse(raw) != "" && (best == "" || raw < best)
}

// application is the Application one row names, "" when it names none.
func (f *applicationFamilies) application(m model.Metric) string {
	return f.parse(string(m[f.valueLabel]))
}

// scopedReads is one read per controller family whose kind scopes names,
// restricted to those names.
func (f *applicationFamilies) scopedReads(v *topologyVectors, scopes map[string][]string) []scopedFamily {
	var out []scopedFamily
	for _, fam := range f.controllers {
		if names := scopes[fam.kind]; len(names) > 0 {
			out = append(out, scopedFamily{query: fam.query, dst: fam.slot(v), scope: names})
		}
	}
	return out
}
