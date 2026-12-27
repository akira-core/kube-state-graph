package build

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// ErrInvalidPodApplicationsRequest wraps every validation failure of
// ResolvePodApplications. A request that fails validation issues no upstream
// query.
var ErrInvalidPodApplicationsRequest = errors.New("pod applications: invalid request")

// PodApplicationsRequest names many pods of ONE composed cluster identity
// `<AZ>-<Env>-<Cluster>`. Unlike PodApplicationRequest, AZ and Env are
// required: every row the lookup reads then belongs to that one identity, so
// keying the result by (namespace, pod) cannot merge two estates.
type PodApplicationsRequest struct {
	// Cluster is the RAW cluster label, the value `?cluster=` takes. The
	// `unknown` bucket (series without a cluster label) is not addressable.
	Cluster string
	AZ      string
	Env     string
	// Pods are the (namespace, pod) pairs to resolve. Duplicates count once;
	// at most 1600 distinct pairs, which must fit in at most 16 pod-owner
	// queries under the 8192-byte budget and the 100-value alternation bound.
	Pods []promql.NamePair
	// At is the evaluation instant and Window the lookback: every row is read
	// as its last value within (At - Window, At], as the graph build reads it.
	At     time.Time
	Window time.Duration
	// LabelKeys names the az / env labels; the zero value means the defaults.
	LabelKeys promql.LabelKeys
	// ApplicationSource is as on Options; the zero value means label.
	ApplicationSource ApplicationSource
}

// ResolvePodApplications resolves the ArgoCD Application of every requested pod
// with the rules the graph build applies to every pod — controller owner
// (ReplicaSet collapsed to its Deployment), that controller's instance label or,
// failing that, its tracking-id annotation (the annotation alone under
// ApplicationSourceAnnotation), and the Job → CronJob hop when the Job carries
// none of its own — in one to three rounds of routed ksm instant queries whatever the pod count.
//
// The result maps each requested pod that resolves a non-empty Application to
// it; a pod resolving none is absent. It is never nil on success. Any upstream
// error fails the call with no partial result: a skipped read could otherwise
// substitute an annotation for a label, or the CronJob's Application for a
// Job's.
//
// When q is a promql.QuerierSource the zone is bound ONCE, so every round
// reaches the same routing snapshot and only the request zone's ksm backends;
// otherwise q is used as given, and the az / env / cluster matchers alone keep
// the answer the same.
func ResolvePodApplications(ctx context.Context, q promql.Querier, req PodApplicationsRequest) (map[promql.NamePair]string, error) {
	p, err := req.prepare()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(p.pairs) == 0 {
		return map[promql.NamePair]string{}, nil
	}
	return resolveApplicationsByPair(ctx, bindZone(q, p.sel), req.Window, req.At, p.opts, p.sel, p.pairs, p.chunks)
}

// bindZone returns the querier every round of one lookup dispatches through:
// q bound to sel's zone once when q routes by zone, else q itself.
func bindZone(q promql.Querier, sel promql.Selector) promql.Querier {
	if src, ok := q.(promql.QuerierSource); ok && src != nil {
		return src.QuerierFor(sel)
	}
	return q
}

// podApplicationsPlan is what validation derives from a request: the sorted,
// de-duplicated pairs, their pod-owner chunk split (the split the cap was
// checked on is the split issued), the selector and the build options.
type podApplicationsPlan struct {
	pairs  []promql.NamePair
	chunks []pairChunk
	sel    promql.Selector
	opts   Options
}

// prepare validates the whole request before any query, in the order identity,
// label keys, instant and window, pairs, then the two caps.
func (r PodApplicationsRequest) prepare() (podApplicationsPlan, error) {
	checks := []func() error{
		r.ApplicationSource.validate,
		r.validateIdentity,
		func() error { return validateLabelKeyBinding(r.LabelKeys, "cluster", "namespace", "pod") },
		r.validateInstant,
		r.validatePods,
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return podApplicationsPlan{}, fmt.Errorf("%w: %w", ErrInvalidPodApplicationsRequest, err)
		}
	}
	p := podApplicationsPlan{
		pairs: promql.SortedNamePairs(r.Pods),
		sel:   promql.Selector{AZ: []string{r.AZ}, Env: []string{r.Env}, Cluster: []string{r.Cluster}},
		opts:  Options{LabelKeys: r.LabelKeys, ApplicationSource: r.ApplicationSource},
	}
	if len(p.pairs) > maxPodRootPairs {
		return podApplicationsPlan{}, fmt.Errorf("%w: %d distinct pods, above the %d bound",
			ErrInvalidPodApplicationsRequest, len(p.pairs), maxPodRootPairs)
	}
	p.chunks = chunksOfPairs(p.pairs, promql.PodLabel, pairBudget(promql.QPodOwner, p.opts, p.sel))
	if len(p.chunks) > maxRootedVolumeLabelChunks {
		return podApplicationsPlan{}, fmt.Errorf("%w: the pods need %d pod-owner queries, above the %d bound",
			ErrInvalidPodApplicationsRequest, len(p.chunks), maxRootedVolumeLabelChunks)
	}
	return p, nil
}

func (r PodApplicationsRequest) validateIdentity() error {
	for _, f := range []struct{ name, val string }{
		{"cluster", r.Cluster}, {"az", r.AZ}, {"env", r.Env},
	} {
		if f.val == "" {
			return fmt.Errorf("%s is required", f.name)
		}
		if err := promql.ValidateLabelValue(f.name, f.val); err != nil {
			return err
		}
	}
	if r.Cluster == promql.ClusterUnknownValue {
		return fmt.Errorf("cluster %q is the bucket of series without a cluster label and cannot be queried", r.Cluster)
	}
	return nil
}

func (r PodApplicationsRequest) validateInstant() error {
	if r.At.IsZero() {
		return errors.New("evaluation instant is required")
	}
	if r.Window <= 0 {
		return fmt.Errorf("window %s must be positive", r.Window)
	}
	return nil
}

func (r PodApplicationsRequest) validatePods() error {
	for i, p := range r.Pods {
		if p.Namespace == "" || p.Name == "" {
			return fmt.Errorf("pod %d needs both a namespace and a name", i)
		}
		if err := promql.ValidateLabelValue(fmt.Sprintf("pod %d namespace", i), p.Namespace); err != nil {
			return err
		}
		if err := promql.ValidateLabelValue(fmt.Sprintf("pod %d name", i), p.Name); err != nil {
			return err
		}
	}
	return nil
}

// validateLabelKeyBinding checks that the az / env keys are distinct, valid
// label names, not reserved by the query layer (`__` prefix), and none of the
// reserved labels the caller names.
func validateLabelKeyBinding(lk promql.LabelKeys, reserved ...string) error {
	keys := lk.OrDefault()
	for _, k := range []struct{ name, val string }{{"az", keys.AZ}, {"env", keys.Env}} {
		if !promql.IsLabelName(k.val) || strings.HasPrefix(k.val, "__") {
			return fmt.Errorf("%s label key %q is not a valid label name", k.name, k.val)
		}
		for _, label := range reserved {
			if k.val == label {
				return fmt.Errorf("%s label key %q collides with the %s label", k.name, k.val, label)
			}
		}
	}
	if keys.AZ == keys.Env {
		return fmt.Errorf("az and env label keys are both %q", keys.AZ)
	}
	return nil
}

// resolveApplicationsByPair is the one batch resolution both
// ResolvePodApplications and the node pod usage opt-in run, on an already-bound
// querier. pairs are sorted and de-duplicated; chunks are their pod-owner split,
// nil meaning "split them here" — a data-derived pair set is chunked, never
// refused.
//
// Round 1 reads kube_pod_owner by (namespace, pod) pair and drops cross pairs
// before anything else is scoped from it, so an unrequested pod never widens a
// controller read. Round 2 is the controller first stage, which also reads the
// Deployment and CronJob annotations and labels the ReplicaSet and Job names
// imply; round
// 3, the second stage, runs only for what that guess missed. The scoped engine
// fails closed, so the index resolvers run with the Job annotations never
// degraded.
func resolveApplicationsByPair(
	ctx context.Context,
	q promql.Querier,
	window time.Duration,
	end time.Time,
	opts Options,
	sel promql.Selector,
	pairs []promql.NamePair,
	chunks []pairChunk,
) (map[promql.NamePair]string, error) {
	var (
		v    topologyVectors
		mu   sync.Mutex
		ctrl = controllerReads{readLabels: opts.ApplicationSource.readsLabels()}
	)
	owners := []pairRead{{query: promql.QPodOwner, label: promql.PodLabel, pairs: pairs, chunks: chunks}}
	if err := issuePairReads(ctx, q, window, end, opts, sel, &v, &mu, owners); err != nil {
		return nil, err
	}
	// A cache hit never looks at the context, so a done caller is checked
	// after every round as well as by the reads themselves.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v.PodOwner = promql.KeepNamePairs(owners[0].rows, promql.PodLabel, pairs)

	for _, stage := range []func() []nameRead{
		func() []nameRead { return ctrl.firstStage(&v, v.PodOwner) },
		func() []nameRead { return ctrl.secondStage(&v) },
	} {
		reads := stage()
		if len(reads) == 0 {
			continue
		}
		if err := issueNameReads(ctx, q, window, end, opts, sel, &v, &mu, reads); err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		commitNameReads(reads)
	}

	mc := newClusterResolver(opts.LabelKeys)
	apps := resolvePodApplications(
		resolvePodOwners(v.PodOwner, v.ReplicaSetOwner, mc),
		resolveControllerApplications(v, mc),
		resolveJobCronJobOwners(v.JobOwner, mc),
		false,
	)
	return projectApplications(apps, sel, pairs), nil
}

// projectApplications keys the resolved Applications by (namespace, pod),
// keeping only the request's own identity and pairs. Every row carries the
// request's az / env / cluster matchers, so the identity check is defensive.
func projectApplications(apps map[podNameKey]string, sel promql.Selector, pairs []promql.NamePair) map[promql.NamePair]string {
	identity := sel.AZ[0] + "-" + sel.Env[0] + "-" + sel.Cluster[0]
	want := make(map[promql.NamePair]struct{}, len(pairs))
	for _, p := range pairs {
		want[p] = struct{}{}
	}
	out := make(map[promql.NamePair]string, len(apps))
	for k, app := range apps {
		pair := promql.NamePair{Namespace: k.namespace, Name: k.pod}
		if _, ok := want[pair]; ok && k.cluster == identity {
			out[pair] = app
		}
	}
	return out
}
