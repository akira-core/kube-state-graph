package kubegraph_test

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
)

// nodeDetailParams is a valid request with the given parameters replaced; a nil
// value removes one.
func nodeDetailParams(replace url.Values) url.Values {
	v := url.Values{
		"start": {"1700000000"}, "end": {"1700003600"},
		"cluster": {"c1"}, "az": {"zone-a"}, "env": {"prod"}, "node": {"worker-1"},
	}
	for name, values := range replace {
		if values == nil {
			delete(v, name)
			continue
		}
		v[name] = values
	}
	return v
}

func TestParseNodeDetailValues(t *testing.T) {
	want := build.NodeDetailRequest{
		Cluster: "c1", AZ: "zone-a", Env: "prod", Node: "worker-1",
		Start: time.Unix(1_700_000_000, 0).UTC(), End: time.Unix(1_700_003_600, 0).UTC(),
	}
	for name, params := range map[string]url.Values{
		"plain":              nil,
		"repeated identical": {"node": {"worker-1", "worker-1"}},
		"empty beside value": {"node": {"", "worker-1"}},
		"extra ignored":      {"namespace": {"shop"}, "prune": {"nonsense"}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := kubegraph.ParseNodeDetailValues(nodeDetailParams(params))
			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}

	for name, params := range map[string]url.Values{
		"shortest window":        {"end": {"1700000120"}},
		"253 bytes":              {"node": {strings.Repeat("n", 253)}},
		"fraction of a second":   {"start": {"2026-05-01T12:00:00.5Z"}, "end": {"2026-05-01T12:05:00Z"}},
		"cluster named Unknown2": {"cluster": {"unknown2"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := kubegraph.ParseNodeDetailValues(nodeDetailParams(params))
			assert.NoError(t, err)
		})
	}
}

func TestParseNodeDetailValues_Errors(t *testing.T) {
	long := strings.Repeat("n", 254)
	tests := []struct {
		name    string
		params  url.Values
		reason  string
		message string
	}{
		{"missing start wins", url.Values{"start": nil, "node": nil}, "missing_start", "start"},
		{"missing end wins", url.Values{"end": nil, "node": nil}, "missing_end", "end"},
		{"bad start", url.Values{"start": {"x"}, "node": nil}, "invalid_start", ""},
		{"bad end", url.Values{"end": {"x"}, "node": nil}, "invalid_end", ""},
		{"reversed", url.Values{"end": {"1699999999"}}, "invalid_range", "after"},
		{"119 seconds", url.Values{"end": {"1700000119"}}, "invalid_range", "2 minutes"},
		{"90 seconds without node", url.Values{"end": {"1700000090"}, "node": nil}, "invalid_range", "2 minutes"},
		{
			"just under 2 minutes",
			url.Values{"start": {"2026-05-01T12:00:00.5Z"}, "end": {"2026-05-01T12:02:00Z"}},
			"invalid_range", "2 minutes",
		},
		{"absurd window", url.Values{"end": {"9000000000000"}, "start": {"-9000000000000"}}, "invalid_range", "too long"},
		{"cluster first", url.Values{"cluster": nil, "az": nil, "env": nil, "node": nil}, "missing_cluster", "cluster"},
		{"az second", url.Values{"az": nil, "env": nil, "node": nil}, "missing_az", "az"},
		{"env third", url.Values{"env": {""}, "node": nil}, "missing_env", "env"},
		{"node last", url.Values{"node": nil}, "missing_node", "node"},
		{"missing wins over conflict", url.Values{"cluster": {"a", "b"}, "node": nil}, "missing_node", "node"},
		{"two nodes", url.Values{"node": {"worker-1", "worker-2"}}, "invalid_scope", "node"},
		{"two zones", url.Values{"az": {"zone-a", "zone-b"}}, "invalid_scope", "az"},
		{"254 bytes", url.Values{"node": {long}}, "invalid_scope", "253"},
		{"control character", url.Values{"env": {"pr\nod"}}, "invalid_scope", "control character"},
		{"invalid UTF-8", url.Values{"az": {"\xff"}}, "invalid_scope", "UTF-8"},
		{"unknown cluster", url.Values{"cluster": {"unknown"}}, "invalid_scope", "unknown"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := kubegraph.ParseNodeDetailValues(nodeDetailParams(tc.params))

			var pe *kubegraph.ParseError
			require.ErrorAs(t, err, &pe)
			assert.Equal(t, tc.reason, pe.Reason)
			assert.Contains(t, pe.Message, tc.message)
			assert.NotContains(t, pe.Message, long, "a rejected value is not echoed")
		})
	}
}
