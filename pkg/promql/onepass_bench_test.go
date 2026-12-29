package promql

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"
	"time"

	promapi "github.com/prometheus/client_golang/api"
	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/stretchr/testify/require"
)

// podInfoBody is an instant answer shaped like kube_pod_info: a few labels
// shared by every row and a few unique to it.
func podInfoBody(rows int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"status":"success","data":{"resultType":"vector","result":[`)
	for i := range rows {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"metric":{"__name__":"kube_pod_info","az":"az-a","cluster":"alpha","container":"kube-state-metrics","created_by_kind":"ReplicaSet","created_by_name":"web-%d-6f9c7d5b8","endpoint":"http","env":"prod","host_ip":"10.0.%d.%d","host_network":"false","instance":"10.1.2.3:8080","job":"kube-state-metrics","namespace":"team-%d","node":"node-%d","pod":"web-%d-6f9c7d5b8-%05d","pod_ip":"10.%d.%d.%d","uid":"0a0a0a0a-0000-4000-8000-%012d"},"value":[1767000000,"1"]}`,
			i/3, i%500/250, i%250, i%200, i%500, i/3, i, i>>16, i>>8&255, i&255, i)
	}
	b.WriteString(`]},"stats":{"seriesFetched": "1","executionTimeMsec":12}}`)
	return b.Bytes()
}

// BenchmarkInstantDecode compares client_golang alone with the one-pass API
// over the same canned answer, request handling included.
func BenchmarkInstantDecode(b *testing.B) {
	for _, rows := range []int{0, 1, 3, 10, 100, 5000, 50000} {
		body := podInfoBody(rows)
		for _, api := range []struct {
			name  string
			build func(promapi.Client) v1.API
		}{{"library", v1.NewAPI}, {"onepass", newOnePassAPI}} {
			b.Run(fmt.Sprintf("rows=%d/%s", rows, api.name), func(b *testing.B) {
				c, err := promapi.NewClient(promapi.Config{
					Address:      "http://upstream.invalid",
					RoundTripper: &cannedTransport{answers: []cannedAnswer{{http.StatusOK, body}}},
				})
				require.NoError(b, err)
				a := api.build(c)
				b.SetBytes(int64(len(body)))
				b.ReportAllocs()
				for b.Loop() {
					if _, _, _, err := a.Query(b.Context(), "up", time.Unix(1000, 0)); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
