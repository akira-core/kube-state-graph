package promql

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// labelFamilies are the instance-label families with the label each identifies
// its object by. The Job family's is job_name, not job.
var labelFamilies = []struct {
	q          Query
	name       string
	identity   string
	scoped     []Query // the scoped list holding the family, nil for a family no build scopes
	rootScoped bool    // readable by Application value
}{
	{QDeploymentLabels, "deployment", "deployment", ControllerScopedQueries, true},
	{QStatefulSetLabels, "statefulset", "statefulset", ControllerScopedQueries, true},
	{QDaemonSetLabels, "daemonset", "daemonset", ControllerScopedQueries, true},
	{QReplicaSetLabels, "replicaset", "replicaset", ControllerScopedQueries, true},
	{QJobLabels, "job", "job_name", ControllerScopedQueries, true},
	{QCronJobLabels, "cronjob", "cronjob", ControllerScopedQueries, true},
	{QPVCLabels, "persistentvolumeclaim", "persistentvolumeclaim", ClaimScopedQueries, true},
	{QServiceLabels, "service", "service", nil, false},
}

func TestInstanceLabelFamilies(t *testing.T) {
	t.Parallel()
	sel := Selector{
		AZ: []string{"zone-a"}, Env: []string{"prod"},
		Cluster: []string{"c1"}, Namespace: []string{"shop"},
	}
	const fixed = `label_app_kubernetes_io_instance!=""`
	const matchers = `az="zone-a",env="prod",cluster="c1",namespace="shop"`
	for _, f := range labelFamilies {
		t.Run(string(f.q), func(t *testing.T) {
			assert.Equal(t, "kube_"+f.name+"_labels", string(f.q))
			assert.Equal(t, dimsNamespaced, queryDims[f.q])
			assert.Equal(t, FamilyKSM, queryFamily[f.q])
			assert.Equal(t, `last_over_time(`+string(f.q)+`{`+fixed+`}[1m])`,
				rangeRead(Render(f.q, time.Minute, LabelKeys{}, Selector{})))
			assert.Equal(t, `last_over_time(`+string(f.q)+`{`+fixed+`,`+matchers+`}[1m])`,
				rangeRead(Render(f.q, time.Minute, LabelKeys{}, sel)))

			got, ok := RenderScoped(f.q, time.Minute, LabelKeys{}, sel, []string{"b", "a"})
			if f.scoped == nil {
				assert.False(t, ok)
				assert.NotContains(t, ControllerScopedQueries, f.q)
				assert.NotContains(t, ClaimScopedQueries, f.q)
				return
			}
			assert.Contains(t, f.scoped, f.q)
			require.True(t, ok)
			assert.Equal(t, `last_over_time(`+string(f.q)+`{`+fixed+`,`+matchers+`,`+f.identity+`=~"a|b"}[1m])`, got)
		})
	}
}

func TestRenderInstanceLabelScoped(t *testing.T) {
	t.Parallel()
	sel := Selector{AZ: []string{"zone-a"}, Env: []string{"prod"}}
	for _, f := range labelFamilies {
		if !f.rootScoped {
			_, ok := RenderInstanceLabelScoped(f.q, time.Minute, LabelKeys{}, sel, []string{"a"})
			assert.False(t, ok, "%s is not read by Application", f.q)
			continue
		}
		prefix := `last_over_time(` + string(f.q) + `{label_app_kubernetes_io_instance!="",az="zone-a",env="prod",`

		one, ok := RenderInstanceLabelScoped(f.q, time.Minute, LabelKeys{}, sel, []string{"checkout"})
		require.True(t, ok, string(f.q))
		assert.Equal(t, prefix+`label_app_kubernetes_io_instance="checkout"}[1m])`, one)

		two, ok := RenderInstanceLabelScoped(f.q, time.Minute, LabelKeys{}, sel, []string{"b.c", "a", "a"})
		require.True(t, ok, string(f.q))
		assert.Equal(t, prefix+`label_app_kubernetes_io_instance=~"a|b\\.c"}[1m])`, two)

		_, ok = RenderInstanceLabelScoped(f.q, time.Minute, LabelKeys{}, sel, []string{""})
		assert.False(t, ok, "an empty value set renders nothing")
	}
	for _, q := range []Query{QDeploymentAnnotations, QPVCAnnotations, QNodeLabels, QEndpointSliceLabels, QPodOwner} {
		_, ok := RenderInstanceLabelScoped(q, time.Minute, LabelKeys{}, sel, []string{"a"})
		assert.False(t, ok, "%s is not an instance-label family", q)
	}
}
