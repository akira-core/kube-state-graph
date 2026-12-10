package promql

import (
	"cmp"
	"fmt"
	"strings"
	"time"
)

// Default label names of the eight application-metadata fields. A field left
// empty on AppMetadataSource reads its default (OrDefault).
const (
	DefaultAppMetadataAppLabel          = "argocd_app"
	DefaultAppMetadataUserLabel         = "user"
	DefaultAppMetadataNSOwnerLabel      = "owner"
	DefaultAppMetadataNamespaceLabel    = "namespace"
	DefaultAppMetadataDeployTimeLabel   = "deploy_time"
	DefaultAppMetadataNSGroupLabel      = "namespace_group"
	DefaultAppMetadataNSGroupOwnerLabel = "namespace_group_owner"
	DefaultAppMetadataNSAliasLabel      = "namespace_alias"
)

// AppMetadataSource is the operator's application-metadata metric: the series
// name plus the eight label names its rows are read through. A nil pointer at
// the build options is the off switch; this value is only constructed once a
// metric name is configured. An empty label field means its default; the
// build and the lookup apply OrDefault before reading the value.
//
// Cluster is not a field: every row is read from the label "cluster".
// Availability zone and environment use the process-wide LabelKeys, the same
// keys kube-state-metrics series use.
//
// Label names are rendered into PromQL verbatim. internal/config runs
// Validate at startup; an embedder constructing the value directly is trusted
// code, as with LabelKeys, and should call Validate itself.
type AppMetadataSource struct {
	Metric       string
	App          string
	User         string
	NSOwner      string
	Namespace    string
	DeployTime   string
	NSGroup      string
	NSGroupOwner string
	NSAlias      string
}

// OrDefault returns a copy with every empty label field set to its default.
// Metric is never defaulted.
func (s AppMetadataSource) OrDefault() AppMetadataSource {
	s.App = cmp.Or(s.App, DefaultAppMetadataAppLabel)
	s.User = cmp.Or(s.User, DefaultAppMetadataUserLabel)
	s.NSOwner = cmp.Or(s.NSOwner, DefaultAppMetadataNSOwnerLabel)
	s.Namespace = cmp.Or(s.Namespace, DefaultAppMetadataNamespaceLabel)
	s.DeployTime = cmp.Or(s.DeployTime, DefaultAppMetadataDeployTimeLabel)
	s.NSGroup = cmp.Or(s.NSGroup, DefaultAppMetadataNSGroupLabel)
	s.NSGroupOwner = cmp.Or(s.NSGroupOwner, DefaultAppMetadataNSGroupOwnerLabel)
	s.NSAlias = cmp.Or(s.NSAlias, DefaultAppMetadataNSAliasLabel)
	return s
}

// Validate checks the value after OrDefault: Metric is a legal metric name,
// every label a legal label name, no two fields share a label, and no field
// uses "cluster" or the az / env key of keys. Each error names the field by
// its configuration name (app, user, ns_owner, namespace,
// deploy_time, ns_group, ns_group_owner, ns_alias), checked in that order, so
// a collision names the earlier field first. The label "pod" is not reserved:
// any field may bind it.
func (s AppMetadataSource) Validate(keys LabelKeys) error {
	if !metricNameRe.MatchString(s.Metric) {
		return fmt.Errorf("metric %q is not a valid Prometheus metric name", s.Metric)
	}
	keys = keys.OrDefault()
	s = s.OrDefault()
	used := make(map[string]string, 8)
	for _, f := range []struct{ field, label string }{
		{"app", s.App}, {"user", s.User}, {"ns_owner", s.NSOwner},
		{"namespace", s.Namespace},
		{"deploy_time", s.DeployTime}, {"ns_group", s.NSGroup},
		{"ns_group_owner", s.NSGroupOwner}, {"ns_alias", s.NSAlias},
	} {
		if !labelNameRe.MatchString(f.label) {
			return fmt.Errorf("label for field %q is not a valid PromQL label name: %q", f.field, f.label)
		}
		if f.label == "cluster" || f.label == keys.AZ || f.label == keys.Env {
			return fmt.Errorf("field %q uses label %q, which collides with cluster or the configured az/env label", f.field, f.label)
		}
		if other, ok := used[f.label]; ok {
			return fmt.Errorf("label %q is used by both %q and %q", f.label, other, f.field)
		}
		used[f.label] = f.field
	}
	return nil
}

// RenderAppMetadata renders the unscoped application-metadata leg:
//
//	tlast_over_time(<metric>{…}[w])
//
// The metric name is src.Metric, never the logical query name app_metadata.
// Request matchers follow queryDims for QAppMetadata (az, env, cluster,
// namespace), with the namespace matcher on src.Namespace. A zero selector
// renders no braces.
func RenderAppMetadata(src AppMetadataSource, window time.Duration, keys LabelKeys, sel Selector) string {
	return formatAppMetadata(src, window, appMetadataRequestMatchers(src, keys, sel))
}

// RenderAppMetadataByNamespace renders the metric restricted to one cluster
// and its namespaces: the request matchers first, then the cluster
// restriction, then the namespace alternation. cluster is a bucketed
// kube-state-metrics cluster name, so ClusterUnknownValue renders the
// unknown-or-absent form. The namespace restriction uses src.Namespace, so a
// request that also carries ?namespace= produces two matchers on that label,
// and a request ?cluster= likewise composes with the cluster restriction.
//
// ok is false when cluster is empty, namespaces holds no non-empty value, or
// the namespace label is unset. The caller MUST skip the query: an empty
// scope is not a licence to read the metric unscoped.
func RenderAppMetadataByNamespace(src AppMetadataSource, window time.Duration, keys LabelKeys, sel Selector, cluster string, namespaces []string) (string, bool) {
	if src.Namespace == "" || cluster == "" || len(normaliseValues(namespaces)) == 0 {
		return "", false
	}
	matchers := appMetadataClusterMatchers(src, keys, sel, cluster)
	return formatAppMetadata(src, window, appendMatcher(matchers, src.Namespace, namespaces)), true
}

// AppMetadataClusterMatcherCost is the rendered byte length of the request
// matchers plus the cluster restriction that RenderAppMetadataByNamespace
// repeats in every chunk of one cluster's restricted read. The joining comma a
// chunker splices is not added. It is never zero.
func AppMetadataClusterMatcherCost(src AppMetadataSource, keys LabelKeys, sel Selector, cluster string) int {
	return len(strings.Join(appMetadataClusterMatchers(src, keys, sel, cluster), ","))
}

func formatAppMetadata(src AppMetadataSource, window time.Duration, matchers []string) string {
	body := ""
	if len(matchers) > 0 {
		body = "{" + strings.Join(matchers, ",") + "}"
	}
	return fmt.Sprintf("tlast_over_time(%s%s[%s])", src.Metric, body, FormatDuration(window))
}

// appMetadataClusterMatchers is the request matchers followed by the cluster
// restriction of a namespace-restricted read.
func appMetadataClusterMatchers(src AppMetadataSource, keys LabelKeys, sel Selector, cluster string) []string {
	return appendClusterMatcher(appMetadataRequestMatchers(src, keys, sel), []string{cluster})
}

// appMetadataRequestMatchers renders az, env, cluster, then namespace, in
// that order. The namespace key is the configured label, not the literal
// "namespace". Cluster keeps the unknown-bucket form appendClusterMatcher
// already uses for every other dimCluster query.
func appMetadataRequestMatchers(src AppMetadataSource, keys LabelKeys, sel Selector) []string {
	keys = keys.OrDefault()
	var out []string
	out = appendMatcher(out, keys.AZ, sel.AZ)
	out = appendMatcher(out, keys.Env, sel.Env)
	out = appendClusterMatcher(out, sel.Cluster)
	if src.Namespace != "" {
		out = appendMatcher(out, src.Namespace, sel.Namespace)
	}
	return out
}
