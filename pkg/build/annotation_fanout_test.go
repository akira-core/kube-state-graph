package build

import (
	"flag"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/graph"
	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
)

var updateAnnotationFanOut = flag.Bool("update-annotation-fanout", false, "rewrite pkg/build/testdata/annotation_fanout.golden")

const annotationFanOutGolden = "testdata/annotation_fanout.golden"

// TestFanOutUnderAnnotationSource pins every query the annotation source issues
// on the by-reference endpoints, the application= recovery included. It was
// recorded while the label source still fell back to the annotation, so it
// shows that making the two exclusive left this one alone. Refresh with
// `go test ./pkg/build -run TestFanOutUnderAnnotationSource -update-annotation-fanout`
// only for an INTENDED change.
func TestFanOutUnderAnnotationSource(t *testing.T) {
	opts := Options{ApplicationSource: ApplicationSourceAnnotation}
	var sb strings.Builder
	sb.WriteString(storageFanOut(t, opts, true))
	for _, tc := range []struct {
		kind graph.StorageRootKind
		root string
	}{
		{graph.StorageRootNode, "worker-1"},
		{graph.StorageRootPod, "shop/job-cronjob-0"},
		{graph.StorageRootPod, "shop/beta-rwx-0"},
	} {
		q := promqlfake.New(planEstate())
		_, err := New(q, opts, nil, nil).
			BuildK8s(t.Context(), time.Minute, vlrEnd, vlrSel, vlrScope(t, tc.kind, []string{tc.root}).Roots)
		require.NoError(t, err)
		sb.WriteString("## k8s " + string(tc.kind) + " " + tc.root + "\n" + strings.Join(allFanOut(q), "\n") + "\n\n")
	}
	if *updateAnnotationFanOut {
		require.NoError(t, os.WriteFile(annotationFanOutGolden, []byte(sb.String()), 0o644))
		return
	}
	want, err := os.ReadFile(annotationFanOutGolden)
	require.NoError(t, err, "run with -update-annotation-fanout to create the golden file")
	require.Equal(t, string(want), sb.String())
}
