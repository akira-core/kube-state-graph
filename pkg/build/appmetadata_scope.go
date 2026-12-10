package build

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/prometheus/common/model"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// appMetadataRestrictionReserve is the byte cost every chunk of a restricted
// application-metadata read pays once: the fixed matchers (matcherCost), the
// comma that joins them to the restriction when any matcher is present, and
// the `label=~""` wrapper. ChunkScopeWithOverhead counts only the escaped
// values and their separators, so this reserve is what keeps the rendered
// selector inside the byte budget. The regex wrapper is one byte longer than
// a single-value equality, which keeps a one-value chunk inside the budget
// too. label is the configured namespace label.
func appMetadataRestrictionReserve(label string, matcherCost int) int {
	n := matcherCost
	if n > 0 {
		n++
	}
	n += len(label) + len(`=~""`)
	return n
}

// appMetadataServed reports whether this build should issue the metric.
// Every endpoint that reads it (the /v1/graph leg, the storage namespace read
// and the k8s namespace read) gates on it.
//
// A querier that does not implement FamilyServer is treated as served. The
// storage build then issues whenever a namespace was loaded, and the
// /v1/graph leg is added, since neither has a routing table to consult. An
// explicit Serves(FamilyAppMeta) == false is the unserved table: both builds
// skip the metric.
// The on-demand lookup uses the opposite default and must not
// share this helper.
func appMetadataServed(q promql.Querier) bool {
	fs, ok := q.(promql.FamilyServer)
	return !ok || fs.Serves(promql.FamilyAppMeta)
}

// appMetadataClusterScope is the namespaces one bucketed cluster loaded.
type appMetadataClusterScope struct {
	cluster    string
	namespaces []string
}

// clusterNamespace is one namespace of one bucketed cluster.
type clusterNamespace struct {
	cluster, namespace string
}

// appMetadataScopes groups the namespaces of the loaded pods and claims by
// their bucketed cluster, sorted by cluster with each namespace list sorted
// and de-duplicated. Both labels are kube-state-metrics' (cluster and
// namespace), not the metric's configured namespace label. A namespace is
// only ever paired with a cluster that loaded it, so another cluster's
// same-named namespace is not read. Samples are read only.
func appMetadataScopes(pods, claims model.Vector) []appMetadataClusterScope {
	return appMetadataScopesOf(appendClusterNamespaces(nil, pods, claims))
}

// appendClusterNamespaces appends the bucketed (cluster, namespace) of every
// row of vecs to dst. It is the one place a row's cluster is bucketed for the
// application-metadata scope, so the storage and Kubernetes-only builds cannot
// bucket it differently. Samples are read only.
func appendClusterNamespaces(dst []clusterNamespace, vecs ...model.Vector) []clusterNamespace {
	for _, vec := range vecs {
		for _, s := range vec {
			dst = append(dst, clusterNamespace{
				cluster:   bucketCluster(string(s.Metric["cluster"])),
				namespace: string(s.Metric[promql.NamespaceLabel]),
			})
		}
	}
	return dst
}

// appMetadataScopesOf is appMetadataScopes over (cluster, namespace) pairs the
// caller already holds, for a build that knows its scope before the rows are
// loaded. The clusters must already be bucketed.
func appMetadataScopesOf(pairs []clusterNamespace) []appMetadataClusterScope {
	byCluster := make(map[string][]string)
	for _, p := range pairs {
		byCluster[p.cluster] = append(byCluster[p.cluster], p.namespace)
	}
	out := make([]appMetadataClusterScope, 0, len(byCluster))
	for _, c := range slices.Sorted(maps.Keys(byCluster)) {
		if names := sortedNames(byCluster[c]); len(names) > 0 {
			out = append(out, appMetadataClusterScope{cluster: c, namespaces: names})
		}
	}
	return out
}

// appMetadataActive reports whether a by-reference build reads the
// namespace-restricted metric at all: the metric is configured with a
// namespace label and the family is served.
func appMetadataActive(src *promql.AppMetadataSource, q promql.Querier) bool {
	return src != nil && src.Namespace != "" && appMetadataServed(q)
}

// settleAppMetadataRead is the ONE classifier of an application-metadata read
// error, shared by /v1/graph's first-wave leg, /v1/storage-graph's scoped read
// and /v1/k8s-graph's round member, so the Warn, its attributes and the
// fatal / degrade split cannot drift. The metric feeds only the six group
// fields, so a failing read costs those fields and nothing else. In order:
//
//  1. err == nil keeps the rows.
//  2. A done ctx (the caller went away, the build deadline passed, or a failing
//     sibling cancelled the group) returns err unchanged and logs nothing, so
//     the request keeps its 499 / 504 and a sibling's failure keeps its own
//     reason instead of a misleading degrade Warn.
//  3. A *QueryError degrades: the whole vector is discarded (never the chunks
//     that succeeded), one Warn names query=app_metadata, and nil is returned
//     so the errgroup does not cancel its siblings. The Warn carries no error
//     chain: the chain embeds the backend URL and, on a bad_data answer, the
//     rendered query with the configured metric name.
//     Client.Instant has already logged the full error.
//  4. Anything else (a converted panic, "no scoped rendering") is fatal.
//
// err must already be wrapped with wrapQueryError where the issuer does not.
func settleAppMetadataRead(ctx context.Context, rows model.Vector, err error) (model.Vector, error) {
	if err == nil {
		return rows, nil
	}
	if ctx.Err() != nil {
		return nil, err
	}
	if _, ok := errors.AsType[*QueryError](err); ok {
		slog.WarnContext(ctx, "optional topology query failed; continuing with empty vector",
			"query", string(promql.QAppMetadata))
		return nil, nil
	}
	return nil, err
}

// readScopedAppMetadata issues the application-metadata metric restricted to
// the (cluster, namespace) pairs of the loaded pods and claims:
// one restriction per cluster, each carrying only that cluster's namespaces.
//
// It waits on both waves so the two vectors are complete, then runs beside
// readScopedControllers. An unset metric, a querier that does not serve
// appmeta, an empty namespace label, or a build that loaded no namespace
// issues nothing. The unscoped first-wave leg stays skipped by
// storageSkippedLegs; this function does not consult that skip set. A chunk
// error degrades the whole read (settleAppMetadataRead): v.AppMetadata stays
// nil, which is the metric-unset shape. The scope is data-derived: chunked
// under the shared byte budget, never widened, never rejected. The per-cluster
// vectors are concatenated in cluster order into v.AppMetadata.
func readScopedAppMetadata(
	ctx context.Context,
	q promql.Querier,
	window time.Duration,
	end time.Time,
	opts Options,
	sel promql.Selector,
	v *topologyVectors,
	scopeMu *sync.Mutex,
	podsDone, pvcInfoDone <-chan struct{},
) error {
	if !appMetadataActive(opts.AppMetadata, q) {
		return nil
	}
	if !waitSignal(ctx, podsDone) || !waitSignal(ctx, pvcInfoDone) {
		return nil
	}
	scopes := appMetadataScopes(v.Pod, v.PVCInfo)
	if len(scopes) == 0 {
		return nil
	}
	rows, err := issueAppMetadata(ctx, q, window, end, opts, sel, v, scopeMu, scopes)
	rows, err = settleAppMetadataRead(ctx, rows, err)
	if err != nil {
		return err
	}
	v.AppMetadata = rows
	return nil
}

// issueAppMetadata reads the metric once per cluster scope, each restriction
// carrying that cluster's matcher and only its namespaces, chunked under the
// shared byte budget, and returns the per-cluster vectors concatenated in
// cluster order. It marks the family issued when a chunk reached the upstream.
func issueAppMetadata(
	ctx context.Context,
	q promql.Querier,
	window time.Duration,
	end time.Time,
	opts Options,
	sel promql.Selector,
	v *topologyVectors,
	scopeMu *sync.Mutex,
	scopes []appMetadataClusterScope,
) (model.Vector, error) {
	src := opts.AppMetadata
	parts := make([]model.Vector, len(scopes))
	families := make([]scopedFamily, len(scopes))
	for i, sc := range scopes {
		families[i] = scopedFamily{
			query: promql.QAppMetadata,
			dst:   &parts[i],
			scope: sc.namespaces,
			budgetReserve: appMetadataRestrictionReserve(src.Namespace,
				promql.AppMetadataClusterMatcherCost(*src, opts.LabelKeys, sel, sc.cluster)),
			render: func(chunk []string) (string, bool) {
				return promql.RenderAppMetadataByNamespace(*src, window, opts.LabelKeys, sel, sc.cluster, chunk)
			},
		}
	}
	if err := issueScopedFamilies(ctx, q, window, end, opts, sel, v, scopeMu, families); err != nil {
		return nil, err
	}
	return slices.Concat(parts...), nil
}
