package build

import (
	"context"
	"log/slog"
	"time"

	"github.com/prometheus/common/model"

	"github.com/akira-core/kube-state-graph/pkg/graph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// appNamespaceKey is one namespace inside a cluster identity.
type appNamespaceKey struct{ cluster, namespace string }

// appDeployerKey is one Application inside a namespace. The app component is
// the row's own app label, not the pod's resolved Application.
type appDeployerKey struct{ cluster, namespace, app string }

// nsGroupPick is the namespace group and the owner carried by the row that
// selected it. owner is empty when that row named none.
type nsGroupPick struct {
	name  string
	owner string
}

// appMetadataIndex is the application-metadata picks built from one
// tlast_over_time vector. Empty maps (never nil) mean the vector contributed
// nothing. Callers that did not read the metric leave the graph maps nil
// instead of storing this value. unparsedDeployTimes counts non-empty
// deploy-time values that failed to parse on rows sharing the winning
// last-seen time and user. It is zero when every such value parsed or the
// label is absent.
type appMetadataIndex struct {
	nsOwners            map[appNamespaceKey]string
	nsGroups            map[appNamespaceKey]nsGroupPick
	nsAliases           map[appNamespaceKey]string
	deployers           map[appDeployerKey]string
	deployTimes         map[appDeployerKey]time.Time
	unparsedDeployTimes int

	// present is set for every field whose configured label carried a
	// non-empty value on at least one row, whatever the row's namespace or
	// app held. It is read from the row itself, never from the picks'
	// conditional reads (ns_group_owner is read only beside ns_group,
	// deploy_time only beside app and user).
	present [appFieldCount]bool
	// nsSkipped counts rows with an empty namespace, which feed no pick.
	// appSkipped counts the rows of a non-empty namespace with an empty app,
	// which feed no deployer or deploy-time pick. The two are exclusive.
	nsSkipped, appSkipped int
}

// appField is one of the eight configured labels of the application-metadata
// source, in the fixed order the missing-label Warn is emitted in.
type appField int

const (
	appFieldApp appField = iota
	appFieldUser
	appFieldNSOwner
	appFieldNamespace
	appFieldDeployTime
	appFieldNSGroup
	appFieldNSGroupOwner
	appFieldNSAlias
	appFieldCount
)

// appFieldNames are the field names `--app-metadata-labels` uses.
var appFieldNames = [appFieldCount]string{
	"app", "user", "ns_owner", "namespace", "deploy_time", "ns_group", "ns_group_owner", "ns_alias",
}

// appFieldLabel is the label field f is bound to in src.
func appFieldLabel(src promql.AppMetadataSource, f appField) string {
	switch f {
	case appFieldApp:
		return src.App
	case appFieldUser:
		return src.User
	case appFieldNSOwner:
		return src.NSOwner
	case appFieldNamespace:
		return src.Namespace
	case appFieldDeployTime:
		return src.DeployTime
	case appFieldNSGroup:
		return src.NSGroup
	case appFieldNSGroupOwner:
		return src.NSGroupOwner
	default:
		return src.NSAlias
	}
}

// missingAppLabel is a field whose configured label no row of the build read
// carried.
type missingAppLabel struct {
	field appField
	label string
}

// missingLabels lists, in field order, the fields no row carried a label for.
func (idx appMetadataIndex) missingLabels(src promql.AppMetadataSource) []missingAppLabel {
	var out []missingAppLabel
	for f := range appFieldCount {
		if !idx.present[f] {
			out = append(out, missingAppLabel{field: f, label: appFieldLabel(src, f)})
		}
	}
	return out
}

type appMetadataSeen struct {
	value string
	at    model.SampleValue
}

type groupCandidate struct {
	name  string
	owner string
	at    model.SampleValue
}

// deployerCandidate is the winning (last-seen, user) cohort of one
// Application. when / ok are the best deploy time of that cohort, and
// unparsed counts its rows whose non-empty deploy time failed to parse.
type deployerCandidate struct {
	user     string
	at       model.SampleValue
	when     time.Time
	ok       bool
	unparsed int
}

// resolveAppMetadata builds the indexes from one vector. Each pick skips an
// empty value before it records, so an empty row never masks a populated
// sibling. No row is joined to a pod: the metric supplies namespace and
// Application group metadata only. Namespace owner and namespace alias are the
// latest-seen value, with the lexically-smallest value breaking an exact
// timestamp tie. The namespace group and its owner are one pick: latest
// non-empty group, then the lexically-smallest group, then a non-empty owner
// before an empty one, then the lexically-smallest owner. The owner is never
// borrowed from another row. The deployer and its deploy time are one pick
// keyed by the row's own app label: latest non-empty user, then the
// lexically-smallest user, then a parsable deploy time before an unparsable
// one, then the later parsed instant. Cluster keys go through clusterResolver.bucket. The
// sample and its Metric map are read only.
func resolveAppMetadata(vec model.Vector, src promql.AppMetadataSource, mc *clusterResolver) appMetadataIndex {
	picks := newAppMetadataPicks(len(vec))
	for _, s := range vec {
		picks.add(s, src, mc.bucket(promql.QAppMetadata, s.Metric))
	}
	return picks.index()
}

// appMetadataPicks accumulates the in-progress picks of one vector.
type appMetadataPicks struct {
	owners    map[appNamespaceKey]appMetadataSeen
	aliases   map[appNamespaceKey]appMetadataSeen
	groups    map[appNamespaceKey]groupCandidate
	deployers map[appDeployerKey]deployerCandidate

	present               [appFieldCount]bool
	nsSkipped, appSkipped int
}

func newAppMetadataPicks(n int) *appMetadataPicks {
	return &appMetadataPicks{
		owners:    make(map[appNamespaceKey]appMetadataSeen, n),
		aliases:   make(map[appNamespaceKey]appMetadataSeen, n),
		groups:    make(map[appNamespaceKey]groupCandidate, n),
		deployers: make(map[appDeployerKey]deployerCandidate, n),
	}
}

// add feeds one row, already bucketed to cluster, into every pick it can
// contribute to.
func (p *appMetadataPicks) add(s *model.Sample, src promql.AppMetadataSource, cluster string) {
	// Presence is read before any skip: a row with no namespace still shows
	// which labels the metric carries.
	for f := range appFieldCount {
		if metricLabel(s.Metric, appFieldLabel(src, f)) != "" {
			p.present[f] = true
		}
	}
	ns := metricLabel(s.Metric, src.Namespace)
	if ns == "" {
		// No join key: the row feeds no pick, so no {cluster, ""} entry exists.
		p.nsSkipped++
		return
	}
	app := metricLabel(s.Metric, src.App)
	if app == "" {
		p.appSkipped++
	}
	nsKey := appNamespaceKey{cluster, ns}
	if owner := metricLabel(s.Metric, src.NSOwner); owner != "" {
		keepLatest(p.owners, nsKey, owner, s.Value)
	}
	if group := metricLabel(s.Metric, src.NSGroup); group != "" {
		keepGroup(p.groups, nsKey, group, metricLabel(s.Metric, src.NSGroupOwner), s.Value)
	}
	if alias := metricLabel(s.Metric, src.NSAlias); alias != "" {
		keepLatest(p.aliases, nsKey, alias, s.Value)
	}
	if user := metricLabel(s.Metric, src.User); app != "" && user != "" {
		keepDeployer(p.deployers, appDeployerKey{cluster, ns, app}, user, metricLabel(s.Metric, src.DeployTime), s.Value)
	}
}

// index freezes the picks into the index the callers read.
func (p *appMetadataPicks) index() appMetadataIndex {
	out := appMetadataIndex{
		nsOwners:    make(map[appNamespaceKey]string, len(p.owners)),
		nsGroups:    make(map[appNamespaceKey]nsGroupPick, len(p.groups)),
		nsAliases:   make(map[appNamespaceKey]string, len(p.aliases)),
		deployers:   make(map[appDeployerKey]string, len(p.deployers)),
		deployTimes: make(map[appDeployerKey]time.Time),

		present:    p.present,
		nsSkipped:  p.nsSkipped,
		appSkipped: p.appSkipped,
	}
	for key, seen := range p.owners {
		out.nsOwners[key] = seen.value
	}
	for key, seen := range p.groups {
		out.nsGroups[key] = nsGroupPick{name: seen.name, owner: seen.owner}
	}
	for key, seen := range p.aliases {
		out.nsAliases[key] = seen.value
	}
	for key, seen := range p.deployers {
		out.deployers[key] = seen.user
		if seen.ok {
			out.deployTimes[key] = seen.when
		}
		out.unparsedDeployTimes += seen.unparsed
	}
	return out
}

// namespaceMetadataOf copies the namespace picks onto the graph's key. The
// returned map is non-nil, including when nothing contributed. An entry
// exists only when at least one field resolved.
func namespaceMetadataOf(idx appMetadataIndex) map[graph.NamespaceRef]graph.NamespaceMeta {
	out := make(map[graph.NamespaceRef]graph.NamespaceMeta, len(idx.nsOwners)+len(idx.nsGroups)+len(idx.nsAliases))
	for key, owner := range idx.nsOwners {
		ref := graph.NamespaceRef{Cluster: key.cluster, Namespace: key.namespace}
		meta := out[ref]
		meta.Owner = owner
		out[ref] = meta
	}
	for key, group := range idx.nsGroups {
		ref := graph.NamespaceRef{Cluster: key.cluster, Namespace: key.namespace}
		meta := out[ref]
		meta.Group = group.name
		meta.GroupOwner = group.owner
		out[ref] = meta
	}
	for key, alias := range idx.nsAliases {
		ref := graph.NamespaceRef{Cluster: key.cluster, Namespace: key.namespace}
		meta := out[ref]
		meta.Alias = alias
		out[ref] = meta
	}
	return out
}

// applicationMetadataOf copies the deployer pick onto the graph's key. The
// returned map is non-nil, including when nothing contributed. An entry
// exists only when the deployer resolved. DeployedAt is zero when no deploy
// time on the winning rows parsed.
func applicationMetadataOf(idx appMetadataIndex) map[graph.ApplicationRef]graph.ApplicationMeta {
	out := make(map[graph.ApplicationRef]graph.ApplicationMeta, len(idx.deployers))
	for key, user := range idx.deployers {
		out[graph.ApplicationRef{Cluster: key.cluster, Namespace: key.namespace, Application: key.app}] = graph.ApplicationMeta{
			DeployedBy: user,
			DeployedAt: idx.deployTimes[key],
		}
	}
	return out
}

// keepGroup records the group when it is newer, or equal in time and a
// smaller name, or the same group with a better owner. An empty group is the
// caller's concern. The owner travels with the group and is never taken from
// a row that did not win.
func keepGroup(dst map[appNamespaceKey]groupCandidate, key appNamespaceKey, name, owner string, at model.SampleValue) {
	cur, ok := dst[key]
	if !ok {
		dst[key] = groupCandidate{name: name, owner: owner, at: at}
		return
	}
	if at < cur.at || (at == cur.at && name > cur.name) {
		return
	}
	if at == cur.at && name == cur.name && !betterOwner(owner, cur.owner) {
		return
	}
	dst[key] = groupCandidate{name: name, owner: owner, at: at}
}

// betterOwner reports whether next should replace cur on an exact group tie.
// A non-empty owner beats an empty one. Otherwise the lexically-smallest
// owner wins. An equal owner keeps the current row.
func betterOwner(next, cur string) bool {
	if (next != "") != (cur != "") {
		return next != ""
	}
	return next < cur
}

// keepDeployer records the user when it is newer, or equal in time and a
// smaller name. A row of the current (time, user) cohort refines its deploy
// time instead: a parsable time beats an unparsable one, and a later parsed
// instant beats an earlier one. A non-empty raw value that fails to parse is
// counted against its cohort, so only the winning cohort's failures survive.
// An empty user is the caller's concern.
//
// The (time, user) comparison runs first and a row that loses it returns
// before its deploy time is parsed: the metric returns one row per past
// deploy, and every one but the newest loses.
func keepDeployer(dst map[appDeployerKey]deployerCandidate, key appDeployerKey, user, raw string, at model.SampleValue) {
	cur, exists := dst[key]
	replace := !exists || at > cur.at || (at == cur.at && user < cur.user)
	refine := !replace && at == cur.at && user == cur.user
	if !replace && !refine {
		return
	}
	var when time.Time
	var parsed bool
	if raw != "" {
		when, parsed = parseDeployTime(raw)
	}
	failed := 0
	if raw != "" && !parsed {
		failed = 1
	}
	if replace {
		dst[key] = deployerCandidate{user: user, at: at, when: when, ok: parsed, unparsed: failed}
		return
	}
	if parsed && (!cur.ok || when.After(cur.when)) {
		cur.when, cur.ok = when, true
	}
	cur.unparsed += failed
	dst[key] = cur
}

func metricLabel(m model.Metric, name string) string {
	if name == "" {
		return ""
	}
	return string(m[model.LabelName(name)])
}

// keepLatest records value when it is newer than the current pick, or equal
// in time and lexically smaller. An empty value is the caller's concern.
func keepLatest[K comparable](dst map[K]appMetadataSeen, key K, value string, at model.SampleValue) {
	cur, ok := dst[key]
	if ok && (at < cur.at || (at == cur.at && value >= cur.value)) {
		return
	}
	dst[key] = appMetadataSeen{value: value, at: at}
}

// warnMissingAppMetadataLabels logs one Warn per field whose configured label
// no row of the build carried, at most once per field for the life of the
// Builder. It runs only after a topology read succeeded, so a cancelled, timed
// out or failed read never spends the once, and a degraded read (no vector)
// has nothing to report. The Warn names the field and its label and never the
// metric. Rows are read exactly as without it; the body does not change.
func (b *Builder) warnMissingAppMetadataLabels(ctx context.Context, t Topology) {
	for _, m := range t.appMetadataMissing {
		if !b.appMetadataWarned[m.field].CompareAndSwap(false, true) {
			continue
		}
		slog.WarnContext(ctx, "application-metadata label absent from every row read",
			"query", string(promql.QAppMetadata),
			"field", appFieldNames[m.field],
			"label", m.label)
	}
}
