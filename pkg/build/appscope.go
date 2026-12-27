package build

import (
	"context"
	"sync"
	"time"

	"github.com/prometheus/common/model"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// maxApplicationRootChunks bounds stage 1 of the application recovery and the
// claim-annotation read beside it. The parser limits each application= value's
// length, never the count, so the client can inflate the restriction; past this
// many chunks the request is rejected before any query. The cap matches the
// volume-label restriction and the wave's own concurrency.
const maxApplicationRootChunks = scopeConcurrency

// applicationRootChunks splits root Applications under the byte budget with
// the tracking-id wrapper reserved once per chunk. The same split is what
// issueScopedFamilies applies when a family sets budgetReserve to
// promql.TrackingIDWrapperCost and budgetOverhead to zero, so the bound
// check and the issued queries agree.
func applicationRootChunks(values []string, budget int) [][]string {
	b := budget - promql.TrackingIDWrapperCost
	if b < 1 {
		b = 1
	}
	return promql.ChunkScopeWithOverhead(values, b, 0)
}

type annotationRecovery struct {
	query promql.Query
	kind  string
	label model.LabelName
}

// annotationRecoveryFamilies is stage 1. Every family fails the build on a
// query error — the history-accumulating two included — because the
// recovery runs only on /v1/storage-graph, which fails closed
// on any leg error: a lost chunk would silently drop the
// pods of the Applications it carried.
func annotationRecoveryFamilies() []annotationRecovery {
	return []annotationRecovery{
		{promql.QDeploymentAnnotations, "Deployment", "deployment"},
		{promql.QStatefulSetAnnotations, "StatefulSet", "statefulset"},
		{promql.QDaemonSetAnnotations, "DaemonSet", "daemonset"},
		{promql.QCronJobAnnotations, "CronJob", "cronjob"},
		{promql.QReplicaSetAnnotations, "ReplicaSet", "replicaset"},
		{promql.QJobAnnotations, "Job", "job_name"},
	}
}

// readScopedApplications recovers the pods owned by controllers whose instance
// label or tracking-id names a root Application, as the (cluster, namespace, pod) their
// kube_pod_owner rows carry. It returns identities only: the pods are read by
// the existing by-reference waves, and the projection decides which of them are
// roots. An empty root set returns nothing and issues nothing.
func readScopedApplications(
	ctx context.Context,
	q promql.Querier,
	window time.Duration,
	end time.Time,
	opts Options,
	sel promql.Selector,
	roots []string,
	v *topologyVectors,
	scopeMu *sync.Mutex,
) ([]podSeriesKey, error) {
	roots = sortedNames(roots)
	if len(roots) == 0 {
		return nil, nil
	}
	keys := opts.LabelKeys
	apps := make(map[string]struct{}, len(roots))
	for _, a := range roots {
		apps[a] = struct{}{}
	}

	if len(applicationRootChunks(roots, opts.qosScopeBatchBytes())) > maxApplicationRootChunks {
		return nil, NewError(ReasonInvalidScope, RootScopeCapMessage, nil)
	}
	families := annotationRecoveryFamilies()
	// Both sources are read whole and their names united. Which one decides a
	// pod's Application is left to the parse and the projection.
	var labelled []controllerFamily
	if opts.ApplicationSource.readsLabels() {
		labelled = controllerLabelFamilies
	}
	namesByKind := map[string][]string{}
	dsts := make([]model.Vector, len(families))
	labelDsts := make([]model.Vector, len(labelled))
	scoped := make([]scopedFamily, len(families), len(families)+len(labelled)+1)
	for i, f := range families {
		scoped[i] = scopedFamily{
			query:         f.query,
			dst:           &dsts[i],
			scope:         roots,
			budgetReserve: promql.TrackingIDWrapperCost,
			render: func(chunk []string) (string, bool) {
				return promql.RenderTrackingIDScoped(f.query, window, keys, sel, chunk)
			},
		}
	}
	for i, f := range labelled {
		scoped = append(scoped, scopedFamily{
			query: f.query,
			dst:   &labelDsts[i],
			scope: roots,
			render: func(chunk []string) (string, bool) {
				return promql.RenderInstanceLabelScoped(f.query, window, keys, sel, chunk)
			},
		})
	}
	// Own-annotated claims are discovered here, in parallel with stage 1.
	// The rows land in v.PVCAnnotations; the claim expansion re-reads the
	// family by claim name and the tally keeps both reads.
	scoped = append(scoped, scopedFamily{
		query:         promql.QPVCAnnotations,
		dst:           &v.PVCAnnotations,
		scope:         roots,
		budgetReserve: promql.TrackingIDWrapperCost,
		render: func(chunk []string) (string, bool) {
			return promql.RenderTrackingIDScoped(promql.QPVCAnnotations, window, keys, sel, chunk)
		},
	})
	if err := issueScopedFamilies(ctx, q, window, end, opts, sel, v, scopeMu, scoped); err != nil {
		return nil, err
	}
	for i, f := range families {
		addExtraSeries(v, scopeMu, f.query, len(dsts[i]))
		namesByKind[f.kind] = namesFromTracking(dsts[i], f.label, apps)
	}
	for i, f := range labelled {
		addExtraSeries(v, scopeMu, f.query, len(labelDsts[i]))
		namesByKind[f.kind] = sortedNames(append(namesByKind[f.kind],
			namesFromInstanceLabel(labelDsts[i], f.nameLabel, apps)...))
	}

	var rsVec, jobVec model.Vector
	var stage2 []scopedFamily
	if deps := namesByKind["Deployment"]; len(deps) > 0 {
		stage2 = append(stage2, scopedFamily{
			query: promql.QReplicaSetOwner,
			dst:   &rsVec,
			scope: deps,
			render: func(chunk []string) (string, bool) {
				return promql.RenderOwnerScoped(promql.QReplicaSetOwner, window, keys, sel, "Deployment", chunk)
			},
		})
	}
	if cjs := namesByKind["CronJob"]; len(cjs) > 0 {
		stage2 = append(stage2, scopedFamily{
			query: promql.QJobOwner,
			dst:   &jobVec,
			scope: cjs,
			render: func(chunk []string) (string, bool) {
				return promql.RenderOwnerScoped(promql.QJobOwner, window, keys, sel, "CronJob", chunk)
			},
		})
	}
	if len(stage2) > 0 {
		if err := issueScopedFamilies(ctx, q, window, end, opts, sel, v, scopeMu, stage2); err != nil {
			return nil, err
		}
		for _, fam := range stage2 {
			addExtraSeries(v, scopeMu, fam.query, len(*fam.dst))
		}
	}
	rsNames := filteredNames(rsVec, "replicaset", func(m model.Metric) bool {
		return string(m["owner_kind"]) == "Deployment"
	})
	jobNames := filteredNames(jobVec, "job_name", nil)

	kindNames := map[string][]string{
		"ReplicaSet":  sortedNames(append(append([]string{}, namesByKind["ReplicaSet"]...), rsNames...)),
		"Job":         sortedNames(append(append([]string{}, namesByKind["Job"]...), jobNames...)),
		"StatefulSet": namesByKind["StatefulSet"],
		"DaemonSet":   namesByKind["DaemonSet"],
		"Deployment":  namesByKind["Deployment"],
		"CronJob":     namesByKind["CronJob"],
	}
	var stage3 []scopedFamily
	podVecs := make([]*model.Vector, 0, 6)
	for _, kind := range []string{"ReplicaSet", "Job", "StatefulSet", "DaemonSet", "Deployment", "CronJob"} {
		names := kindNames[kind]
		if len(names) == 0 {
			continue
		}
		dst := &model.Vector{}
		podVecs = append(podVecs, dst)
		stage3 = append(stage3, scopedFamily{
			query: promql.QPodOwner,
			dst:   dst,
			scope: names,
			render: func(chunk []string) (string, bool) {
				return promql.RenderOwnerScoped(promql.QPodOwner, window, keys, sel, kind, chunk)
			},
		})
	}
	var owned model.Vector
	if len(stage3) > 0 {
		if err := issueScopedFamilies(ctx, q, window, end, opts, sel, v, scopeMu, stage3); err != nil {
			return nil, err
		}
		for _, dst := range podVecs {
			addExtraSeries(v, scopeMu, promql.QPodOwner, len(*dst))
			owned = append(owned, *dst...)
		}
	}
	pods := podKeysOf(owned, opts.LabelKeys.OrDefault())
	if err := readApplicationBindings(ctx, q, window, end, opts, sel, pods, roots, v, scopeMu); err != nil {
		return nil, err
	}
	return pods, nil
}

// readApplicationBindings reads claim bindings for the recovered pods — by
// (namespace, pod), kept only for a recovered (cluster, namespace, pod), so a
// same-named pod elsewhere contributes no claim — unions
// the claims an annotation row names with a root Application, and re-reads
// bindings by claim so every mounter of that set is loaded. An empty set
// issues no binding query.
func readApplicationBindings(
	ctx context.Context,
	q promql.Querier,
	window time.Duration,
	end time.Time,
	opts Options,
	sel promql.Selector,
	pods []podSeriesKey,
	roots []string,
	v *topologyVectors,
	scopeMu *sync.Mutex,
) error {
	lk := opts.LabelKeys.OrDefault()
	ann := annotatedClaimKeys(v.PVCAnnotations, roots, lk)
	var tracked model.Vector
	if len(pods) > 0 {
		byPod, err := queryPodsByPair(ctx, q, window, end, opts, sel, v, scopeMu, promql.QPVCBindings, podRefsOfKeys(pods))
		if err != nil {
			return err
		}
		// v.PVC is filled by the by-claim read below, so these rows are
		// tallied beside it.
		addExtraSeries(v, scopeMu, promql.QPVCBindings, len(byPod))
		recovered := make(map[podSeriesKey]struct{}, len(pods))
		for _, k := range pods {
			recovered[k] = struct{}{}
		}
		tracked = keepPodBindings(byPod, recovered, lk)
	}
	keys := trackedClaimKeys(tracked, lk)
	for k := range ann {
		keys[k] = struct{}{}
	}
	if len(keys) == 0 {
		v.PVC = tracked
		return nil
	}
	return issueClaimFamiliesByPair(ctx, q, window, end, opts, sel, v, scopeMu, []scopedTarget{{promql.QPVCBindings, &v.PVC}}, keys)
}

func namesFromTracking(vec model.Vector, label model.LabelName, apps map[string]struct{}) []string {
	var out []string
	for _, s := range vec {
		app := argoAppName(string(s.Metric[argoTrackingIDLabel]))
		if app == "" {
			continue
		}
		if _, ok := apps[app]; !ok {
			continue
		}
		if name := string(s.Metric[label]); name != "" {
			out = append(out, name)
		}
	}
	return sortedNames(out)
}

// namesFromInstanceLabel is namesFromTracking for a controller-label family,
// whose label value is the Application as it stands.
func namesFromInstanceLabel(vec model.Vector, label model.LabelName, apps map[string]struct{}) []string {
	return filteredNames(vec, label, func(m model.Metric) bool {
		_, ok := apps[string(m[promql.InstanceLabel])]
		return ok
	})
}

func filteredNames(vec model.Vector, label model.LabelName, keep func(model.Metric) bool) []string {
	var out []string
	for _, s := range vec {
		if keep != nil && !keep(s.Metric) {
			continue
		}
		if n := string(s.Metric[label]); n != "" {
			out = append(out, n)
		}
	}
	return sortedNames(out)
}

func bindingClaim(m model.Metric) string {
	if c := string(m["persistentvolumeclaim"]); c != "" {
		return c
	}
	return string(m["claim_name"])
}
