package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/internal/config"
	"github.com/akira-core/kube-state-graph/pkg/promql"
	promqlmocks "github.com/akira-core/kube-state-graph/pkg/promql/mocks"
)

// nodeDetailUpstream is what the one upstream store answers to the node
// detail's queries, dispatched by logical query name. A query without an entry
// matches nothing.
type nodeDetailUpstream struct {
	// rows answer the pod label query.
	rows []model.Metric
	vecs map[promql.Query]model.Vector
	errs map[string]error
	// hooks replace the answer of one query.
	hooks map[string]func(context.Context) (model.Vector, error)

	mu     sync.Mutex
	issued []issuedAt
}

// issuedAt is one query and the instant it was evaluated at.
type issuedAt struct {
	issuedQuery
	at time.Time
}

func newNodeDetailUpstream() *nodeDetailUpstream {
	return &nodeDetailUpstream{
		vecs:  map[promql.Query]model.Vector{},
		errs:  map[string]error{},
		hooks: map[string]func(context.Context) (model.Vector, error){},
	}
}

func (u *nodeDetailUpstream) querier(t *testing.T) *promqlmocks.MockQuerier {
	t.Helper()
	q := promqlmocks.NewMockQuerier(t)
	q.EXPECT().Instant(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(ctx context.Context, name, query string, at time.Time) (model.Vector, error) {
			u.mu.Lock()
			u.issued = append(u.issued, issuedAt{issuedQuery{name, query}, at.UTC()})
			u.mu.Unlock()
			if hook := u.hooks[name]; hook != nil {
				return hook(ctx)
			}
			if err := u.errs[name]; err != nil {
				return nil, err
			}
			if name == promql.QueryNameLabelQuery {
				out := make(model.Vector, 0, len(u.rows))
				for _, m := range u.rows {
					out = append(out, &model.Sample{Metric: m, Value: 1})
				}
				return out, nil
			}
			return u.vecs[promql.Query(name)], nil
		}).
		Maybe()
	return q
}

func (u *nodeDetailUpstream) queries() []issuedAt {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.issued)
}

// add appends one sample of q; labels are name / value pairs.
func (u *nodeDetailUpstream) add(q promql.Query, value float64, labels ...string) {
	m := model.Metric{}
	for i := 0; i+1 < len(labels); i += 2 {
		m[model.LabelName(labels[i])] = model.LabelValue(labels[i+1])
	}
	u.vecs[q] = append(u.vecs[q], &model.Sample{Metric: m, Value: model.SampleValue(value)})
}

// listPod makes kube-state-metrics list shop/name on the node.
func (u *nodeDetailUpstream) listPod(namespace, name string) {
	u.rows = append(u.rows, model.Metric{
		"namespace": model.LabelValue(namespace), "pod": model.LabelValue(name),
		"uid": model.LabelValue("uid-" + name), "host_network": "false",
	})
}

// steps states the number of counted steps in every read of plain sums but the
// ones whose series the store lacks.
func (u *nodeDetailUpstream) steps(n float64, lacking ...promql.Query) {
	for _, q := range []promql.Query{
		promql.QNodeDetailNodeUsage, promql.QNodeDetailPodCPU, promql.QNodeDetailPodMemory,
		promql.QNodeDetailPodPressure, promql.QNodeDetailContainerPressure,
	} {
		if !slices.Contains(lacking, q) {
			u.add(q, n, "signal", promql.SignalSteps)
		}
	}
}

// onePodUpstream is a node with one listed pod that used CPU and memory and no
// pressure data: the smallest upstream the route answers 200 for.
func onePodUpstream() *nodeDetailUpstream {
	u := newNodeDetailUpstream()
	u.listPod("shop", "web-0")
	u.add(promql.QNodeDetailPodCPU, 30, "namespace", "shop", "pod", "web-0")
	u.add(promql.QNodeDetailPodMemory, 6e9, "namespace", "shop", "pod", "web-0")
	u.steps(60, promql.QNodeDetailPodPressure, promql.QNodeDetailContainerPressure)
	u.add(promql.QNodeDetailNodeUsage, 120, "signal", promql.ResourceCPU)
	return u
}

func nodeDetailQuery(replace url.Values) url.Values {
	v := url.Values{
		"start": {"1700000010"}, "end": {"1700003610"},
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

func nodeDetailServer(t *testing.T, u *nodeDetailUpstream, override func(*config.Config)) *Server {
	t.Helper()
	return newServerWithMocks(t, u.querier(t), override)
}

// serveNodeDetail runs one request through the server's handler.
func serveNodeDetail(t *testing.T, s *Server, params url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/node-detail?"+params.Encode(), nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func readBody(t *testing.T, r io.Reader) string {
	t.Helper()
	b, err := io.ReadAll(r)
	require.NoError(t, err)
	return string(b)
}
