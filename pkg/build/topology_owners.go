package build

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/akira-core/kube-state-graph/pkg/graph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
	"github.com/prometheus/common/model"
)

// ownerRef is a resolved controller owner (kind + name) for a pod.
type ownerRef struct{ kind, name string }

// resolvePodOwners builds the (cluster, namespace, pod) → controller-owner index
// from kube_pod_owner, skipping the intermediate ReplicaSet: when a pod's
// controller owner is a ReplicaSet, it is resolved one level up via
// kube_replicaset_owner to the owning Deployment. A bare ReplicaSet with no
// Deployment owner keeps the ReplicaSet as the owner; any other owner kind is
// surfaced verbatim. Pods with no controller owner are simply absent from the
// returned map (the caller omits the labels rather than emitting empty strings).
//
// The returned map is a deterministic function of the two input vectors — no
// ordering dependence: when a pod reports multiple controller owners, the
// lexically-smallest (kind, name) wins so the emitted entity is stable across
// rebuilds (determinism). The only side effect is tallying missing-cluster
// samples into the caller's mc accumulator.
func resolvePodOwners(ownerVec, rsOwnerVec model.Vector, mc *clusterResolver) map[podNameKey]ownerRef {
	// ReplicaSet → owning Deployment, keyed by (cluster, namespace, replicaset).
	// Only Deployment owners are retained; a ReplicaSet owned by anything else
	// (or nothing) is left unresolved so the pod keeps the ReplicaSet. Several
	// Deployment owner rows for one ReplicaSet resolve to the lexically-smallest
	// name, the pick ResolvePodApplication makes, so the result never depends on
	// row order.
	rsToDeployment := make(map[podNameKey]string, len(rsOwnerVec))
	for _, s := range rsOwnerVec {
		if string(s.Metric["owner_kind"]) != "Deployment" {
			continue
		}
		cluster := mc.bucket(promql.QReplicaSetOwner, s.Metric)
		ns := string(s.Metric["namespace"])
		rs := string(s.Metric["replicaset"])
		dep := string(s.Metric["owner_name"])
		if rs == "" || dep == "" {
			continue
		}
		key := podNameKey{cluster, ns, rs}
		if cur, ok := rsToDeployment[key]; ok && cur <= dep {
			continue
		}
		rsToDeployment[key] = dep
	}

	owners := make(map[podNameKey]ownerRef, len(ownerVec))
	for _, s := range ownerVec {
		if string(s.Metric["owner_is_controller"]) != "true" {
			continue
		}
		cluster := mc.bucket(promql.QPodOwner, s.Metric)
		ns := string(s.Metric["namespace"])
		pod := string(s.Metric["pod"])
		kind := string(s.Metric["owner_kind"])
		name := string(s.Metric["owner_name"])
		if pod == "" || kind == "" || name == "" {
			continue
		}
		if kind == "ReplicaSet" {
			if dep, ok := rsToDeployment[podNameKey{cluster, ns, name}]; ok {
				kind, name = "Deployment", dep
			}
		}
		key := podNameKey{cluster, ns, pod}
		// Deterministic pick: lexically-smallest (kind, name) wins on collision.
		if cur, ok := owners[key]; ok && !ownerLess(kind, name, cur.kind, cur.name) {
			continue
		}
		owners[key] = ownerRef{kind, name}
	}
	return owners
}

// ownerLess is the controller-owner tie-break shared by resolvePodOwners and
// ResolvePodApplication: lexically-smallest (kind, name), compared AFTER the
// ReplicaSet → Deployment collapse.
func ownerLess(kind, name, curKind, curName string) bool {
	return kind < curKind || (kind == curKind && name < curName)
}

// resolvePodContainers builds the (cluster, namespace, pod) → sorted container
// list index from kube_pod_container_info. Each series contributes one
// {name=container, image=image} element, deduped per (pod, container-name).
//
// The query is the maximum of `tlast_over_time(kube_pod_container_info[w])` per
// (pod, container, image), so a row's VALUE (`s.Value`) is the timestamp (unix
// seconds) at which that image was last seen. When a container changed image in
// the window — each image being a DISTINCT row (image is a label) — the image SEEN LATEST wins (the current one). Exact-timestamp ties
// (co-scraped images) break by lexically-smallest image so the body stays
// byte-identical across rebuilds. Empty images are skipped so a transient
// image-less series never masks (or, by a later timestamp, beats) a populated
// sibling. The per-pod list is sorted by (name, image).
//
// CAVEAT: for query windows far from the real wall
// clock, VictoriaMetrics returns only ONE image-variant series per container
// (dropping the rest) — true for last_over_time, tlast_over_time, AND
// query_range alike. So "latest" is only meaningful for near-now windows (the
// dominant case); for far-past windows the resolver simply surfaces whatever
// single variant VM returns. The pick is never worse than a lexically-smallest
// fallback would be, and degrades gracefully if the query is ever reverted to
// last_over_time (all values equal → the lexical tie-break decides).
//
// OPTIONAL: an absent or empty vector yields an empty map and pods carry no
// containers (graceful degradation). The returned map is a deterministic
// function of the input vector. The only side effect is tallying
// missing-cluster samples into the caller's mc accumulator.
func resolvePodContainers(vec model.Vector, mc *clusterResolver) map[podNameKey][]graph.Container {
	type containerKey struct {
		pod  podNameKey
		name string
	}
	type pick struct {
		image    string
		lastSeen model.SampleValue
	}
	// (pod, container-name) → the image last seen latest (greatest tlast_over_time
	// value), lexically-smallest image breaking exact-timestamp ties.
	best := make(map[containerKey]pick, len(vec))
	for _, s := range vec {
		cluster := mc.bucket(promql.QPodContainerInfo, s.Metric)
		ns := string(s.Metric["namespace"])
		pod := string(s.Metric["pod"])
		name := string(s.Metric["container"])
		image := string(s.Metric["image"])
		if pod == "" || name == "" || image == "" {
			continue
		}
		key := containerKey{podNameKey{cluster, ns, pod}, name}
		if cur, ok := best[key]; ok {
			if s.Value < cur.lastSeen || (s.Value == cur.lastSeen && image >= cur.image) {
				continue
			}
		}
		best[key] = pick{image: image, lastSeen: s.Value}
	}

	out := map[podNameKey][]graph.Container{}
	for key, p := range best {
		out[key.pod] = append(out[key.pod], graph.Container{Name: key.name, Image: p.image})
	}
	for pod := range out {
		list := out[pod]
		slices.SortStableFunc(list, func(a, b graph.Container) int {
			return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Image, b.Image))
		})
	}
	return out
}

// controllerKey identifies one workload controller by its cluster-scoped
// namespace, its owner kind and its name — exactly the tuple resolvePodOwners
// already produces per pod, so the pod → Application join is a single lookup.
type controllerKey struct{ cluster, namespace, kind, name string }

// keyOf reads the controller a series of this family describes, tallying a
// missing cluster label under the family's own query.
func (f controllerFamily) keyOf(mc *clusterResolver) func(model.Metric) (controllerKey, bool) {
	return func(m model.Metric) (controllerKey, bool) {
		name := string(m[f.nameLabel])
		if name == "" {
			return controllerKey{}, false
		}
		return controllerKey{
			cluster:   mc.bucket(f.query, m),
			namespace: string(m["namespace"]),
			kind:      f.kind,
			name:      name,
		}, true
	}
}

// resolveControllerApplications builds the (cluster, namespace, kind, name) →
// ArgoCD Application index from the selected source alone.
//
// Key spaces of different kinds are disjoint, so the family order does not
// matter.
//
// OPTIONAL: every family is empty unless the operator allowlisted the
// annotation or label, which is the stock kube-state-metrics state. An empty
// input yields an empty index and no pod resolves an Application.
func resolveControllerApplications(src ApplicationSource, v topologyVectors, mc *clusterResolver) map[controllerKey]string {
	fams := src.families()
	out := map[controllerKey]string{}
	for _, f := range fams.controllers {
		maps.Copy(out, resolveApplications(fams, *f.slot(&v), f.keyOf(mc)))
	}
	return out
}

// jobKey identifies a Job by its cluster-scoped namespace/name. It is
// deliberately NOT podNameKey: the two are structurally identical, so sharing
// one type would let a Job key silently satisfy a pod-keyed lookup (and vice
// versa) with no compiler complaint.
type jobKey struct{ cluster, namespace, job string }

// resolveJobCronJobOwners builds the (cluster, namespace, job) → owning CronJob
// name index from kube_job_owner. It exists only for ArgoCD Application
// resolution: the Kubernetes CronJob controller copies only
// spec.jobTemplate.metadata labels and annotations onto the Jobs it creates —
// never the CronJob object's own — so what ArgoCD puts on the CronJob does not
// reach a Job, and its pods resolve their Application one level up.
//
// Only controller rows naming a CronJob are retained. Unlike the pre-existing
// rsToDeployment pass in resolvePodOwners, this one DOES filter
// owner_is_controller: new code honours the authoritative label, while
// tightening rsToDeployment would move the pod `owner` attribute and is out of
// scope. On a defensive collision the lexically-smallest CronJob name wins.
//
// This index is NEVER read by resolvePodOwners, which is what makes "the hop
// cannot change data.owner" a structural property rather than a convention.
func resolveJobCronJobOwners(vec model.Vector, mc *clusterResolver) map[jobKey]string {
	out := make(map[jobKey]string, len(vec))
	for _, s := range vec {
		if string(s.Metric["owner_kind"]) != "CronJob" || string(s.Metric["owner_is_controller"]) != "true" {
			continue
		}
		job := string(s.Metric["job_name"])
		cronJob := string(s.Metric["owner_name"])
		if job == "" || cronJob == "" {
			continue
		}
		key := jobKey{mc.bucket(promql.QJobOwner, s.Metric), string(s.Metric["namespace"]), job}
		if cur, ok := out[key]; ok && cur <= cronJob {
			continue
		}
		out[key] = cronJob
	}
	return out
}

// resolvePodApplications builds the (cluster, namespace, pod) → ArgoCD
// Application index by joining each pod's already-resolved controller owner to
// the controller index. ArgoCD marks the workload objects it applies, never the
// pods a controller spawns, so the controller is the only source — no pod-level
// label is read.
//
// Because the controller-owner ReplicaSet skip has already collapsed a
// ReplicaSet owner to its Deployment, the Deployment case needs no extra hop.
// The ONE fallback is Job → CronJob: when the owner is a Job that carries no
// Application of its own in the selected source, the owning CronJob is
// consulted. The Job's own is tried FIRST, so a Job that ArgoCD manages directly keeps its
// own Application — the same "nearest managed ancestor wins" rule the
// ReplicaSet collapse implies.
//
// A pod with no controller owner, or an owner of a kind outside
// applicationFamilies.controllers, is absent from the returned map so the caller
// omits data.application entirely rather than emitting "".
//
// jobFamilyDegraded suppresses the hop wholesale. The hop's precondition is
// "the Job has no Application of its OWN", and a lost Job family of the
// selected source (applicationFamilies.jobQuery) cannot establish it: every Job
// misses, the ones that have one included. Taking the hop then would attribute a directly-managed Job's
// pod to its CronJob's Application — the one degrade that SUBSTITUTES a wrong
// value instead of omitting a right one, which no other optional leg does. The
// cost of suppressing is that a Job with nothing of its own under a CronJob
// that has an Application also loses its Application for that build; losing a string
// is strictly better than reporting the wrong one, and it keeps every degrade
// of a pod's Application subtractive.
func resolvePodApplications(
	owners map[podNameKey]ownerRef,
	ctrlApps map[controllerKey]string,
	jobCronJobs map[jobKey]string,
	jobFamilyDegraded bool,
) map[podNameKey]string {
	out := make(map[podNameKey]string, len(owners))
	src := indexedOwnerApps{ctrlApps: ctrlApps, jobCronJobs: jobCronJobs, jobFamilyDegraded: jobFamilyDegraded}
	for pod, owner := range owners {
		src.cluster, src.namespace = pod.cluster, pod.namespace
		// The index source never errors.
		if app, _ := resolveOwnerApplication(context.Background(), src, owner.kind, owner.name); app != "" {
			out[pod] = app
		}
	}
	return out
}

// ownerAppSource answers the two questions the controller → Application chain
// asks, for one (cluster, namespace). The build answers them from whole-estate
// indexes; ResolvePodApplication answers them with one upstream query each.
type ownerAppSource interface {
	// controllerApp returns the controller's Application; ok is false when the
	// controller has none in the selected source or its kind has no family.
	controllerApp(ctx context.Context, kind, name string) (app string, ok bool, err error)
	// cronJobOf returns the CronJob controlling a Job; ok is false when none
	// does or when the answer cannot be established.
	cronJobOf(ctx context.Context, job string) (cronJob string, ok bool, err error)
}

// resolveOwnerApplication is the ONE statement of how a pod's (already
// ReplicaSet-collapsed) controller owner resolves an Application: the
// controller's own first, then — for a Job only — its owning CronJob's. It returns "" when nothing resolves.
func resolveOwnerApplication[S ownerAppSource](ctx context.Context, src S, kind, name string) (string, error) {
	app, ok, err := src.controllerApp(ctx, kind, name)
	if err != nil || ok || kind != "Job" {
		return app, err
	}
	cronJob, ok, err := src.cronJobOf(ctx, name)
	if err != nil || !ok {
		return "", err
	}
	app, _, err = src.controllerApp(ctx, "CronJob", cronJob)
	return app, err
}

// indexedOwnerApps is the build's ownerAppSource over the resolved indexes,
// scoped to one (cluster, namespace).
type indexedOwnerApps struct {
	ctrlApps           map[controllerKey]string
	jobCronJobs        map[jobKey]string
	jobFamilyDegraded  bool
	cluster, namespace string
}

var _ ownerAppSource = indexedOwnerApps{}

// controllerApp answers from the index, so it never errors; the error result is
// the ownerAppSource contract, which podAppLookup satisfies with real queries.
func (s indexedOwnerApps) controllerApp(_ context.Context, kind, name string) (string, bool, error) {
	app, ok := s.ctrlApps[controllerKey{s.cluster, s.namespace, kind, name}]
	return app, ok, nil
}

// cronJobOf reports no CronJob when the source's Job family is lost: the hop
// needs that family to establish the Job has no Application of its own.
func (s indexedOwnerApps) cronJobOf(_ context.Context, job string) (string, bool, error) {
	if s.jobFamilyDegraded {
		return "", false, nil
	}
	cronJob, ok := s.jobCronJobs[jobKey{s.cluster, s.namespace, job}]
	return cronJob, ok, nil
}

// resolveServiceApplications builds the (cluster, namespace, service) → ArgoCD
// Application index from the selected source's Service family. OPTIONAL: an
// absent/empty vector yields an empty map (services carry no Application).
func resolveServiceApplications(src ApplicationSource, v topologyVectors, mc *clusterResolver) map[serviceKey]string {
	fams := src.families()
	f := fams.service
	return resolveApplications(fams, *f.slot(&v), func(m model.Metric) (serviceKey, bool) {
		svc := string(m[f.nameLabel])
		if svc == "" {
			return serviceKey{}, false
		}
		return serviceKey{mc.bucket(f.query, m), string(m["namespace"]), svc}, true
	})
}

// resolvePVCApplications builds the (cluster, namespace, claim) → ArgoCD
// Application index from the selected source's claim family, keyed identically
// to resolvePVCInfo so the per-PVC assembly can join it. OPTIONAL/graceful and
// deterministic like the service variant.
func resolvePVCApplications(src ApplicationSource, v topologyVectors, mc *clusterResolver) map[pvcKey]string {
	fams := src.families()
	f := fams.claim
	return resolveApplications(fams, *f.slot(&v), func(m model.Metric) (pvcKey, bool) {
		claim := string(m[f.nameLabel])
		if claim == "" {
			return pvcKey{}, false
		}
		return pvcKey{mc.bucket(f.query, m), string(m["namespace"]), claim}, true
	})
}

// pvcInheritedApps computes, per PVC ID, the ArgoCD Application a PVC may
// inherit from the pods that mount it: the lexically-smallest non-empty
// Application across all its mounting pods (from the pod-PVC bindings, joined to
// each pod's already-resolved Application via podApp keyed by pod ID). A PVC
// whose mounting pods all carry no Application is absent from the result. The
// accumulation is a pure min over the binding set, so it is independent of
// binding order (determinism). The caller applies this only to PVCs that have
// no Application of their own, so its own always wins. An
// Application a pod lost to a degraded ReplicaSet or Job family is not a
// candidate, so the claim can inherit another mounter's.
func pvcInheritedApps(bindings []PodPVCBinding, podApp map[string]string) map[string]string {
	out := make(map[string]string)
	for _, b := range bindings {
		app := podApp[b.PodID]
		if app == "" {
			continue
		}
		if cur, ok := out[b.PVCID]; !ok || app < cur {
			out[b.PVCID] = app
		}
	}
	return out
}

// argoAppName extracts the ArgoCD Application from a tracking-id value: the
// segment before the first ":" (ArgoCD <app>:<group>/<kind>:<ns>/<name> form);
// a value with no ":" is verbatim, an empty leading segment yields "".
func argoAppName(raw string) string {
	if i := strings.IndexByte(raw, ':'); i >= 0 {
		return raw[:i]
	}
	return raw
}

// resolveApplications builds a key → ArgoCD Application index from a vector of
// one of the source's families. For each key it keeps the best raw value
// (applicationFamilies.better, so one map suffices and the pick is
// deterministic), then derives the Application in place; a value that names
// none is dropped, so the map stays "absent when empty" (never present-but-"").
// keyOf returns (key, false) to skip a series (e.g. missing name label). Shared
// by the pod / service / PVC resolvers, which differ only in key and family.
func resolveApplications[K comparable](fams *applicationFamilies, vec model.Vector, keyOf func(model.Metric) (K, bool)) map[K]string {
	out := make(map[K]string, len(vec))
	for _, s := range vec {
		// Filter before keyOf, which tallies missing-cluster samples.
		if fams.application(s.Metric) == "" {
			continue
		}
		key, ok := keyOf(s.Metric)
		if !ok {
			continue
		}
		if raw := string(s.Metric[fams.valueLabel]); fams.better(out[key], raw) {
			out[key] = raw
		}
	}
	// Every surviving raw names an Application; derive it in place.
	for key, raw := range out {
		out[key] = fams.parse(raw)
	}
	return out
}
