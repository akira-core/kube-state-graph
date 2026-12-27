package kubegraph_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
)

// An unknown source reaches both the builder and the node detail request, so
// each is rejected with nothing sent upstream.
func TestEngine_ApplicationSourceReachesBuildAndNodeDetail(t *testing.T) {
	backend := &nodeDetailBackend{}
	engine := routedNodeDetailEngine(t, backend, kubegraph.Options{ApplicationSource: build.ApplicationSource("both")})

	_, err := engine.BuildFromValues(t.Context(), map[string][]string{
		"start": {"2026-09-15T11:00:00Z"}, "end": {"2026-09-15T12:00:00Z"},
	})
	require.ErrorContains(t, err, `"both"`)

	_, err = engine.NodeDetailFromValues(t.Context(), nodeDetailParams(nil))
	require.ErrorIs(t, err, build.ErrInvalidNodeDetailRequest)
	require.ErrorContains(t, err, `"both"`)

	assert.Empty(t, backend.queries())
}
