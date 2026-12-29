package build

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/prometheus/common/model"
	"golang.org/x/sync/errgroup"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// The names failed_inputs gives the controller reads. application_labels is a
// failed label read, which the annotation answers for; controllers is any other
// failure, which leaves every Application unknown.
const (
	nodeDetailFailedLabels      = "application_labels"
	nodeDetailFailedControllers = "controllers"
)

// nodeDetailApps is the outcome of the controller reads.
type nodeDetailApps struct {
	byPod  map[promql.NamePair]string
	failed []nodeDetailAppFailure
}

// nodeDetailAppFailure is one failed controller read: the name failed_inputs
// gives it, and the query for the log, empty when no query is to blame.
type nodeDetailAppFailure struct{ input, query string }

// createdByOwners restates the direct controller each discovery row names as a
// kube_pod_owner series of the request's identity, so the controller reads and
// the resolvers treat it as the build treats that family. kube-state-metrics
// takes both from the same object. A row naming none is left out: old versions
// write <none>.
func createdByOwners(req NodeDetailRequest, rows []map[string]string) model.Vector {
	keys := req.LabelKeys.OrDefault()
	named := func(v string) bool { return v != "" && v != "<none>" }
	var out model.Vector
	for _, row := range rows {
		ns, pod := row["namespace"], row["pod"]
		kind, name := row["created_by_kind"], row["created_by_name"]
		if ns == "" || pod == "" || !named(kind) || !named(name) {
			continue
		}
		out = append(out, &model.Sample{Metric: model.Metric{
			model.LabelName(keys.AZ):  model.LabelValue(req.AZ),
			model.LabelName(keys.Env): model.LabelValue(req.Env),
			"cluster":                 model.LabelValue(req.Cluster),
			"namespace":               model.LabelValue(ns),
			"pod":                     model.LabelValue(pod),
			"owner_kind":              model.LabelValue(kind),
			"owner_name":              model.LabelValue(name),
			"owner_is_controller":     "true",
		}})
	}
	return out
}

// startControllerWave starts the controller reads of the listed pods as one
// more member of the node detail errgroup. The member always returns nil, so a
// controller read never cancels a figure. A node with more pods than a detail
// lists ends as ErrTooManySeries, so it reads no controller.
func startControllerWave(g *errgroup.Group, ctx context.Context, q promql.Querier, req NodeDetailRequest, p nodeDetailPlan, rows []map[string]string, out *nodeDetailApps) {
	listed := listedPods(rows)
	owners := createdByOwners(req, rows)
	if len(owners) == 0 || len(listed) > MaxNodeDetailPods {
		return
	}
	pairs := make([]promql.NamePair, 0, len(listed))
	for k := range listed {
		pairs = append(pairs, promql.NamePair{Namespace: k.namespace, Name: k.pod})
	}
	g.Go(func() error {
		*out = readNodeDetailApps(ctx, q, req, p, owners, pairs)
		return nil
	})
}

// readNodeDetailApps resolves the pods' Applications in up to two rounds of
// controller reads by name, over the span the pod list covers. Each label
// family is read by a call of its own: the shared read cancels everything in
// one call when a chunk fails, and a failed label read must cost only its own
// family, which then contributes no rows from either round.
func readNodeDetailApps(
	ctx context.Context,
	q promql.Querier,
	req NodeDetailRequest,
	p nodeDetailPlan,
	owners model.Vector,
	pairs []promql.NamePair,
) (out nodeDetailApps) {
	var err error
	defer func() {
		if err == nil {
			return
		}
		f := nodeDetailAppFailure{input: nodeDetailFailedControllers}
		if qe, ok := errors.AsType[*QueryError](err); ok {
			f.query = qe.Query
		}
		out.byPod, out.failed = nil, append(out.failed, f)
	}()
	defer recoverScopedPanic(ctx, promql.QPodInfo, &err)

	sel := promql.Selector{AZ: []string{req.AZ}, Env: []string{req.Env}, Cluster: []string{req.Cluster}}
	opts := Options{LabelKeys: req.LabelKeys, ApplicationSource: req.ApplicationSource}
	var (
		v    = topologyVectors{PodOwner: owners}
		mu   sync.Mutex
		ctrl = controllerReads{readLabels: req.ApplicationSource.readsLabels()}
		// lost holds the slots of the label families that failed.
		lost = map[promql.Query]*model.Vector{}
	)
	issue := func(reads []nameRead) (err error) {
		defer recoverScopedPanic(ctx, reads[0].query, &err)
		return issueNameReads(promql.OptionalRead(ctx), q, p.window+p.lookback, req.End, opts, sel, &v, &mu, reads)
	}
	for _, stage := range []func() []nameRead{
		func() []nameRead { return ctrl.firstStage(&v, v.PodOwner) },
		func() []nameRead { return ctrl.secondStage(&v) },
	} {
		var labels, rest []nameRead
		for _, read := range stage() {
			switch {
			case !isControllerLabelQuery(read.query):
				rest = append(rest, read)
			case lost[read.query] == nil:
				labels = append(labels, read)
			}
		}
		labelErrs := make([]error, len(labels))
		var wg sync.WaitGroup
		for i := range labels {
			wg.Go(func() { labelErrs[i] = issue(labels[i : i+1]) })
		}
		if len(rest) > 0 {
			wg.Go(func() { err = issue(rest) })
		}
		wg.Wait()
		for i, lerr := range labelErrs {
			if lerr != nil {
				lost[labels[i].query] = labels[i].slot
				out.failed = append(out.failed, nodeDetailAppFailure{nodeDetailFailedLabels, string(labels[i].query)})
			}
		}
		// A done context fails the request, so what is left is not read.
		if err != nil || ctx.Err() != nil {
			return out
		}
		commitNameReads(rest)
		commitNameReads(labels)
	}
	for _, slot := range lost {
		*slot = nil
	}

	mc := newClusterResolver(req.LabelKeys)
	apps := resolvePodApplications(
		resolvePodOwners(v.PodOwner, v.ReplicaSetOwner, mc),
		resolveControllerApplications(v, mc),
		resolveJobCronJobOwners(v.JobOwner, mc),
		false,
	)
	out.byPod = projectApplications(apps, sel, pairs)
	return out
}

func isControllerLabelQuery(q promql.Query) bool {
	return slices.ContainsFunc(controllerLabelFamilies, func(f controllerFamily) bool { return f.query == q })
}
