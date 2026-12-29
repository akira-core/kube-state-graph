package build

import (
	"slices"
	"testing"

	"github.com/prometheus/common/model"

	"github.com/akira-core/kube-state-graph/pkg/internal/promqlfake"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

var bothSources = []ApplicationSource{ApplicationSourceLabel, ApplicationSourceAnnotation}

// forEachSource runs one test under each Application source.
func forEachSource(t *testing.T, run func(*testing.T, ApplicationSource)) {
	t.Helper()
	for _, source := range bothSources {
		t.Run(string(source), func(t *testing.T) { run(t, source) })
	}
}

// appQuery is the family source reads for one kind.
func appQuery(source ApplicationSource, kind string) promql.Query {
	for _, f := range source.families().all() {
		if f.kind == kind {
			return f.query
		}
	}
	panic("no Application family for kind " + kind)
}

// appQueries is every family source reads.
func appQueries(source ApplicationSource) []promql.Query {
	families := source.families().all()
	out := make([]promql.Query, 0, len(families))
	for _, f := range families {
		out = append(out, f.query)
	}
	return out
}

// presence is the fixed matcher of source's families.
func presence(source ApplicationSource) string {
	return string(source.families().valueLabel) + `!=""`
}

// bothApps gives every annotated object of fx an instance label naming the same
// Application, unless fx labels it itself.
func bothApps(fx map[promql.Query]model.Vector) map[promql.Query]model.Vector {
	return promqlfake.WithInstanceLabels(fx, nil)
}

// ctrlApp is a row of source's family for a controller of namespace ns.
func ctrlApp(source ApplicationSource, nameLabel, ns, name, app string) model.Sample {
	if source == ApplicationSourceAnnotation {
		return ctrlAnn(nameLabel, ns, name, app+":x/y:"+ns+"/"+name)
	}
	return ctrlLabel(nameLabel, ns, name, app)
}

// readUnder drops the families of the source that is not selected.
func readUnder(source ApplicationSource, queries []promql.Query) []promql.Query {
	return slices.DeleteFunc(slices.Clone(queries), source.other().families().reads)
}

// ctrlAppKSM is ctrlApp in the zone-a / prod / c1 estate, namespace shop.
func ctrlAppKSM(source ApplicationSource, nameLabel, name, app string) *model.Sample {
	value := app
	if source == ApplicationSourceAnnotation {
		value += ":group/Kind:shop/" + name
	}
	return planKSM("namespace", "shop", nameLabel, name, string(source.families().valueLabel), value)
}
