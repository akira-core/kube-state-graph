package build

import (
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/graph"
	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/internal/testlog"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

const missingLabelMsg = "application-metadata label absent from every row read"

// warnedFields is the set of fields the captured log named in a missing-label
// Warn, in the order they were logged.
func warnedFields(log string) []string {
	var out []string
	for _, line := range strings.Split(log, "\n") {
		if !strings.Contains(line, missingLabelMsg) {
			continue
		}
		for _, part := range strings.Fields(line) {
			if v, ok := strings.CutPrefix(part, "field="); ok {
				out = append(out, v)
			}
		}
	}
	return out
}

func missingFieldNames(t Topology) []string {
	out := make([]string, 0, len(t.appMetadataMissing))
	for _, m := range t.appMetadataMissing {
		out = append(out, appFieldNames[m.field])
	}
	return out
}

func parseAppRows(src promql.AppMetadataSource, rows ...*model.Sample) Topology {
	return parseTopology(topologyVectors{AppMetadata: model.Vector(rows), AppMetadataSource: &src}, promql.LabelKeys{})
}

var shopSel = promql.Selector{Namespace: []string{"shop"}}

func buildWithRows(t *testing.T, b *Builder) *graph.Graph {
	t.Helper()
	g, err := b.Build(t.Context(), 0, vlrEnd, shopSel)
	require.NoError(t, err)
	return g
}

func newRowBuilder(rows ...*model.Sample) *Builder {
	src := defaultAppMetadata()
	return New(promqlfake.New(map[promql.Query]model.Vector{promql.QAppMetadata: rows}),
		Options{AppMetadata: &src}, nil, nil)
}

// Spec: "A missing label is warned once". Two builds on one Builder warn once.
func TestWarnMissingAppMetadataLabels_OncePerBuilder(t *testing.T) {
	buf := testlog.Capture(t)
	row := appMetaSample(appMetaBase("web-1", "checkout", "team-a", "alice"), 1)
	b := newRowBuilder(row)
	buildWithRows(t, b)
	buildWithRows(t, b)
	got := warnedFields(buf.String())
	assert.Equal(t, 1, strings.Count(strings.Join(got, ","), "deploy_time"))
	assert.Len(t, got, len(slicesUnique(got)), "no field is warned twice")
	assert.Contains(t, buf.String(), "label=deploy_time")
	assert.Contains(t, buf.String(), "query=app_metadata")
	assert.NotContains(t, buf.String(), "argocd_app_pod_info", "the Warn never names the metric")

	// A second Builder has its own state.
	buf2 := testlog.Capture(t)
	buildWithRows(t, newRowBuilder(row))
	assert.Contains(t, warnedFields(buf2.String()), "deploy_time")
}

func slicesUnique(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// Spec: two concurrent builds on one Builder warn exactly once per field.
func TestWarnMissingAppMetadataLabels_ConcurrentBuildsWarnOnce(t *testing.T) {
	buf := testlog.Capture(t)
	b := newRowBuilder(appMetaSample(appMetaBase("web-1", "checkout", "team-a", "alice"), 1))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, err := b.Build(t.Context(), 0, vlrEnd, shopSel)
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	got := warnedFields(buf.String())
	assert.Len(t, got, len(slicesUnique(got)), "every field warned exactly once")
	assert.Contains(t, got, "deploy_time")
}

// Spec: "A label present on some row is not warned".
func TestWarnMissingAppMetadataLabels_LabelOnOneOfTwoRowsIsNotMissing(t *testing.T) {
	buf := testlog.Capture(t)
	withAlias := appMetaBase("web-1", "checkout", "team-a", "alice")
	withAlias["namespace_alias"] = "Shop"
	b := newRowBuilder(
		appMetaSample(appMetaBase("web-2", "checkout", "team-a", "alice"), 1),
		appMetaSample(withAlias, 1))
	buildWithRows(t, b)
	got := warnedFields(buf.String())
	assert.NotContains(t, got, "ns_alias")
	assert.Contains(t, got, "deploy_time")
}

// A build that read no row, and a degraded one, have nothing to warn about.
func TestWarnMissingAppMetadataLabels_NoRowsNoWarn(t *testing.T) {
	t.Run("empty non-nil vector", func(t *testing.T) {
		buf := testlog.Capture(t)
		buildWithRows(t, newRowBuilder())
		assert.NotContains(t, buf.String(), missingLabelMsg)
	})
	t.Run("degraded read", func(t *testing.T) {
		buf := testlog.Capture(t)
		src := defaultAppMetadata()
		q := promqlfake.New(map[promql.Query]model.Vector{
			promql.QAppMetadata: {appMetaSample(appMetaBase("web-1", "checkout", "team-a", "alice"), 1)},
		})
		q.Fail = failAppMetadata("down")
		buildWithRows(t, New(q, Options{AppMetadata: &src}, nil, nil))
		assert.NotContains(t, buf.String(), missingLabelMsg)
	})
}

// Spec: "A row excluded upstream is not seen" — rows lacking az / env never
// leave the zone matcher, so a filtered build that reads none logs nothing.
func TestWarnMissingAppMetadataLabels_RowExcludedUpstreamIsNotSeen(t *testing.T) {
	buf := testlog.Capture(t)
	row := appMetaSample(map[string]string{"cluster": "c1", "namespace": "shop", "owner": "team-a"}, 1)
	b := newRowBuilder(row)
	sel := promql.Selector{Namespace: []string{"shop"}, AZ: []string{"us"}, Env: []string{"dev"}}
	_, err := b.Build(t.Context(), 0, vlrEnd, sel)
	require.NoError(t, err)
	assert.NotContains(t, buf.String(), missingLabelMsg)

	// Control: without the zone matcher the same row is read and warned about.
	buildWithRows(t, newRowBuilder(row))
	assert.Contains(t, buf.String(), missingLabelMsg, "the row is readable, so the silence above is the matcher's")
}

// Spec: a failed read never spends the once.
func TestWarnMissingAppMetadataLabels_FailedBuildDoesNotSpendTheOnce(t *testing.T) {
	buf := testlog.Capture(t)
	src := defaultAppMetadata()
	q := promqlfake.New(map[promql.Query]model.Vector{
		promql.QAppMetadata: {appMetaSample(appMetaBase("web-1", "checkout", "team-a", "alice"), 1)},
	})
	b := New(q, Options{AppMetadata: &src}, nil, nil)

	q.Fail = func(name, _ string) error {
		if name == string(promql.QPodInfo) {
			return assert.AnError
		}
		return nil
	}
	_, err := b.Build(t.Context(), 0, vlrEnd, shopSel)
	require.Error(t, err)
	assert.NotContains(t, buf.String(), missingLabelMsg)

	q.Fail = nil
	buildWithRows(t, b)
	assert.Equal(t, 1, strings.Count(strings.Join(warnedFields(buf.String()), ","), "deploy_time"))
}

// Spec: presence is read from the row itself, not from the picks' reads.
func TestParseTopology_LabelPresenceIsIndependentOfThePicks(t *testing.T) {
	src := defaultAppMetadata()
	// ns_group_owner without ns_group, deploy_time without app and user.
	tp := parseAppRows(src, appMetaSample(map[string]string{
		"cluster": "c", "namespace": "shop",
		"namespace_group_owner": "bob", "deploy_time": "2025/10/08 13:14:15",
	}, 1))
	assert.Equal(t, []string{"app", "user", "ns_owner", "ns_group", "ns_alias"}, missingFieldNames(tp))
	for _, m := range tp.appMetadataMissing {
		assert.Equal(t, appFieldLabel(src, m.field), m.label)
	}
}

func TestParseTopology_NoRowsStashesNothing(t *testing.T) {
	assert.Empty(t, parseAppRows(defaultAppMetadata()).appMetadataMissing)
}

// Spec: "Skipped rows are counted" — exclusively, and a namespace-less row
// still shows which labels the metric carries.
func TestParseTopology_SkippedRowsAreCountedExclusively(t *testing.T) {
	buf := testlog.CaptureLevel(t, slog.LevelDebug)
	src := defaultAppMetadata()
	tp := parseAppRows(src,
		appMetaSample(map[string]string{"cluster": "c", "owner": "team-x", "namespace_alias": "Nowhere"}, 1),
		appMetaSample(map[string]string{"cluster": "c", "user": "carol"}, 1),
		appMetaSample(map[string]string{"cluster": "c", "namespace": "shop", "user": "bob"}, 1),
	)
	out := buf.String()
	require.Contains(t, out, "app_metadata_rows_skipped")
	assert.Contains(t, out, "namespace_missing=2")
	assert.Contains(t, out, "app_missing=1")
	assert.NotContains(t, missingFieldNames(tp), "ns_alias", "a namespace-less row still counts toward presence")
	assert.NotContains(t, missingFieldNames(tp), "ns_owner")
	assert.Empty(t, tp.ApplicationMetadata, "bob is the deployer of no Application")
}

func TestParseTopology_NoSkippedRowsLogsNoTally(t *testing.T) {
	buf := testlog.CaptureLevel(t, slog.LevelDebug)
	parseAppRows(defaultAppMetadata(), appMetaSample(appMetaBase("web-1", "checkout", "team-a", "alice"), 1))
	assert.NotContains(t, buf.String(), "app_metadata_rows_skipped")
}

// Spec: "A row without an Application still sets namespace fields".
func TestParseTopology_RowWithoutAppStillSetsNamespaceOwner(t *testing.T) {
	tp := parseAppRows(defaultAppMetadata(),
		appMetaSample(map[string]string{"cluster": "c", "namespace": "shop", "owner": "team-a"}, 1))
	assert.Equal(t, "team-a", tp.NamespaceMetadata[graph.NamespaceRef{Cluster: "c", Namespace: "shop"}].Owner)
}

// An empty-namespace row feeds no pick, so no {cluster, ""} entry exists.
func TestParseTopology_EmptyNamespaceRowAddsNoGroupEntry(t *testing.T) {
	tp := parseAppRows(defaultAppMetadata(),
		appMetaSample(map[string]string{
			"cluster": "c", "owner": "team-a", "namespace_group": "retail",
			"namespace_alias": "Shop", "argocd_app": "checkout", "user": "bob",
		}, 1))
	assert.NotNil(t, tp.NamespaceMetadata)
	assert.Empty(t, tp.NamespaceMetadata)
	assert.NotNil(t, tp.ApplicationMetadata)
	assert.Empty(t, tp.ApplicationMetadata)
}
