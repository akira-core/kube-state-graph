package build

import (
	"context"
	"sync"
	"time"

	"github.com/prometheus/common/model"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// maxApplicationRootChunks bounds stage 1 of the application recovery and the
// claim read beside it. The parser limits each application= value's
// length, never the count, so the client can inflate the restriction; past this
// many chunks the request is rejected before any query. The cap matches the
// volume-label restriction and the wave's own concurrency.
const maxApplicationRootChunks = scopeConcurrency

// applicationRootChunks splits root Applications under the byte budget with
// the tracking-id wrapper reserved once per chunk. Under the annotation source it
// is the split issueScopedFamilies applies. A label chunk pays no wrapper, so
// its split is never finer: the bound holds under both sources, and which root
// sets it rejects does not depend on the setting.
func applicationRootChunks(values []string, budget int) [][]string {
	b := budget - promql.TrackingIDWrapperCost
	if b < 1 {
		b = 1
	}
	return promql.ChunkScopeWithOverhead(values, b, 0)
}

// readScopedApplications recovers the pods owned by controllers that name a root
// Application in the selected source, as the (cluster, namespace, pod) their
// kube_pod_owner rows carry. It returns identities only: the pods are read by
// the existing by-reference waves, and the projection decides which of them are
// roots. An empty root set returns nothing and issues nothing.
//
// Every family fails the build on a query error — the two history-accumulating
// ones included — because the recovery runs only on /v1/storage-graph, which
// fails closed on any leg error: a lost chunk would silently drop the pods of
// the Applications it carried.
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
	fams := opts.ApplicationSource.families()
	rootRead := func(f controllerFamily, dst *model.Vector) scopedFamily {
		return scopedFamily{
			query:         f.query,
			dst:           dst,
			scope:         roots,
			budgetReserve: fams.rootReserve,
			render: func(chunk []string) (string, bool) {
				return fams.renderRoots(f.query, window, keys, sel, chunk)
			},
		}
	}
	namesByKind := map[string][]string{}
	dsts := make([]model.Vector, len(fams.controllers))
	scoped := make([]scopedFamily, 0, len(fams.controllers)+1)
	for i, f := range fams.controllers {
		scoped = append(scoped, rootRead(f, &dsts[i]))
	}
	// Claims with an Application of their own are discovered here, in parallel
	// with stage 1. The rows land in the claim family's slot; the claim
	// expansion re-reads the family by claim name and the tally keeps both reads.
	scoped = append(scoped, rootRead(fams.claim, fams.claim.slot(v)))
	if err := issueScopedFamilies(ctx, q, window, end, opts, sel, v, scopeMu, scoped); err != nil {
		return nil, err
	}
	for i, f := range fams.controllers {
		addExtraSeries(v, scopeMu, f.query, len(dsts[i]))
		namesByKind[f.kind] = filteredNames(dsts[i], f.nameLabel, func(m model.Metric) bool {
			_, ok := apps[fams.application(m)]
			return ok
		})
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
// the claims whose own value names a root Application, and re-reads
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
	fams := opts.ApplicationSource.families()
	own := rootedClaimKeys(fams, *fams.claim.slot(v), roots, lk)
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
	for k := range own {
		keys[k] = struct{}{}
	}
	if len(keys) == 0 {
		v.PVC = tracked
		return nil
	}
	return issueClaimFamiliesByPair(ctx, q, window, end, opts, sel, v, scopeMu, []scopedTarget{{promql.QPVCBindings, &v.PVC}}, keys)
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
