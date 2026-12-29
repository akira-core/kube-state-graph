package promql

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

	promapi "github.com/prometheus/client_golang/api"
	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cannedTransport answers the nth request with the nth answer and keeps the
// requests, so a test can tell one request from two. The last answer repeats.
type cannedTransport struct {
	answers []cannedAnswer
	got     []*http.Request
}

type cannedAnswer struct {
	code int
	body []byte
}

func (c *cannedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	a := c.answers[min(len(c.got), len(c.answers)-1)]
	c.got = append(c.got, req)
	return &http.Response{
		StatusCode: a.code,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(a.body)),
		Request:    req,
	}, nil
}

// queryOutcome is everything v1.API's Query returns.
type queryOutcome struct {
	val   model.Value
	warns v1.Warnings
	infos v1.Infos
	err   error
}

// queryBoth asks the same canned answers through client_golang alone and
// through the one-pass API, and returns both outcomes and the requests each
// one sent.
func queryBoth(tb testing.TB, answers ...cannedAnswer) (library, onePass queryOutcome, libraryReqs, onePassReqs []*http.Request) {
	tb.Helper()
	ask := func(build func(promapi.Client) v1.API) (queryOutcome, []*http.Request) {
		rt := &cannedTransport{answers: answers}
		c, err := promapi.NewClient(promapi.Config{Address: "http://upstream.invalid", RoundTripper: rt})
		require.NoError(tb, err)
		var out queryOutcome
		out.val, out.warns, out.infos, out.err = build(c).Query(tb.Context(), "up", time.Unix(1000, 0))
		return out, rt.got
	}
	library, libraryReqs = ask(v1.NewAPI)
	onePass, onePassReqs = ask(newOnePassAPI)
	return library, onePass, libraryReqs, onePassReqs
}

// diffOutcomes describes how two outcomes differ, "" when they do not. Values
// are compared by their bits, so -0 differs from 0 and NaN equals itself.
func diffOutcomes(a, b queryOutcome) string {
	var aAPI, bAPI *v1.Error
	switch {
	case (a.err == nil) != (b.err == nil) || a.err != nil && a.err.Error() != b.err.Error():
		return fmt.Sprintf("error: %v against %v", a.err, b.err)
	case errors.As(a.err, &aAPI) != errors.As(b.err, &bAPI) || aAPI != nil && *aAPI != *bAPI:
		return fmt.Sprintf("API error: %#v against %#v", aAPI, bAPI)
	case !reflect.DeepEqual(a.warns, b.warns):
		return fmt.Sprintf("warnings: %#v against %#v", a.warns, b.warns)
	case !reflect.DeepEqual(a.infos, b.infos):
		return fmt.Sprintf("infos: %#v against %#v", a.infos, b.infos)
	}
	av, aok := a.val.(model.Vector)
	bv, bok := b.val.(model.Vector)
	if !aok || !bok {
		if reflect.TypeOf(a.val) != reflect.TypeOf(b.val) || fmt.Sprint(a.val) != fmt.Sprint(b.val) {
			return fmt.Sprintf("value: %#v against %#v", a.val, b.val)
		}
		return ""
	}
	if len(av) != len(bv) || (av == nil) != (bv == nil) {
		return fmt.Sprintf("vector: %#v against %#v", av, bv)
	}
	for i := range av {
		if d := diffSamples(av[i], bv[i]); d != "" {
			return fmt.Sprintf("sample %d: %s", i, d)
		}
	}
	return ""
}

func diffSamples(a, b *model.Sample) string {
	if a == nil || b == nil {
		if a != b {
			return fmt.Sprintf("%v against %v", a, b)
		}
		return ""
	}
	if !reflect.DeepEqual(a.Metric, b.Metric) || a.Timestamp != b.Timestamp ||
		math.Float64bits(float64(a.Value)) != math.Float64bits(float64(b.Value)) ||
		fmt.Sprint(a.Histogram) != fmt.Sprint(b.Histogram) {
		return fmt.Sprintf("%#v against %#v", *a, *b)
	}
	return ""
}

func vectorBody(rows string) string {
	return `{"status":"success","data":{"resultType":"vector","result":[` + rows + `]}}`
}

// onePassBodies are 2xx bodies. rows says whether the one-pass decoder reads
// the rows itself; the others go to client_golang whole.
var onePassBodies = []struct {
	name string
	body string
	rows bool
}{
	{"plain rows", vectorBody(`{"metric":{"__name__":"up","job":"a"},"value":[1767000000.123,"1"]},{"metric":{"__name__":"up","job":"b"},"value":[1767000000.123,"0.5"]}`), true},
	{"empty result", vectorBody(``), true},
	{"empty label set", vectorBody(`{"metric":{},"value":[1767000000,"1e-7"]}`), true},
	{"empty label name and value", vectorBody(`{"metric":{"":"x","a":""},"value":[1,"1"]}`), true},
	{"label name outside the legacy set", vectorBody(`{"metric":{"a.b/c":"x"},"value":[1,"1"]}`), true},
	{"value before metric", vectorBody(`{"value":[1,"1"],"metric":{"a":"b"}}`), true},
	{"escapes", vectorBody(`{"metric":{"a":"q\"\u003cx\\\/\b\f\n\r\t\u0000é","\u0062":"c"},"value":[1,"1"]}`), true},
	{"surrogate pair", vectorBody(`{"metric":{"a":"\ud83d\ude00😀"},"value":[1,"1"]}`), true},
	{"duplicate label name", vectorBody(`{"metric":{"a":"1","a":"2"},"value":[1,"1"]}`), true},
	{"NaN and infinities", vectorBody(`{"metric":{"a":"1"},"value":[1,"NaN"]},{"metric":{"a":"2"},"value":[1,"+Inf"]},{"metric":{"a":"3"},"value":[1,"-Inf"]}`), true},
	{"negative zero", vectorBody(`{"metric":{},"value":[1,"-0"]}`), true},
	{"hexadecimal and underscore values", vectorBody(`{"metric":{},"value":[1,"0x1p-2"]}`), true},
	{"timestamp digits", vectorBody(`{"metric":{},"value":[1.5,"1"]},{"metric":{},"value":[1.05,"1"]},{"metric":{},"value":[1.0059,"1"]},{"metric":{},"value":[-1.25,"1"]},{"metric":{},"value":[-0.5,"1"]},{"metric":{},"value":[0,"1"]}`), true},
	{"data before status", `{"data":{"result":[{"metric":{"a":"b"},"value":[1,"1"]}],"resultType":"vector"},"status":"success"}`, true},
	{"stats and unknown members", `{"status":"success","isPartial":false,"data":{"resultType":"vector","result":[{"metric":{"a":"b"},"value":[1,"1"]}],"stats":{"x":[1,{}]}},"stats":{"seriesFetched":"2","executionTimeMsec":1},"other":null}`, true},
	{"white space", " \n{ \"status\" : \"success\" ,\t\"data\" : { \"resultType\" : \"vector\" , \"result\" : [ { \"metric\" : { \"a\" : \"b\" } , \"value\" : [ 1 , \"1\" ] } ] } } \n", true},
	{"warnings", `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"a":"b"},"value":[1,"1"]}]},"warnings":["partial","two"]}`, true},
	{"infos", `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"a":"b"},"value":[1,"1"]}]},"infos":["not a counter"]}`, true},
	{"null warnings", `{"status":"success","data":{"resultType":"vector","result":[]},"warnings":null,"infos":[]}`, true},
	{"warnings of the wrong type", `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"a":"b"},"value":[1,"1"]}]},"warnings":"x"}`, true},
	{"status error beside rows", `{"status":"error","errorType":"execution","error":"boom","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}]}}`, true},
	{"status of the wrong type", `{"status":5,"data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}]}}`, true},
	{"status missing", `{"data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}]}}`, true},
	{"duplicate status", `{"status":"success","status":"error","error":"late","data":{"resultType":"vector","result":[]}}`, true},

	{"status error", `{"status":"error","errorType":"bad_data","error":"parse error"}`, false},
	{"invalid UTF-8 value", vectorBody("{\"metric\":{\"a\":\"x\xffy\"},\"value\":[1,\"1\"]}"), false},
	{"invalid UTF-8 name", vectorBody("{\"metric\":{\"a\xff\":\"x\"},\"value\":[1,\"1\"]}"), false},
	{"lone surrogate", vectorBody(`{"metric":{"a":"\ud83dx"},"value":[1,"1"]}`), false},
	{"exponent timestamp", vectorBody(`{"metric":{},"value":[1e3,"1"]}`), false},
	{"fractional exponent timestamp", vectorBody(`{"metric":{},"value":[1.5e3,"1"]}`), false},
	{"timestamp out of range", vectorBody(`{"metric":{},"value":[99999999999999999999,"1"]}`), false},
	{"value out of range", vectorBody(`{"metric":{},"value":[1,"1e999"]}`), false},
	{"value not a number", vectorBody(`{"metric":{},"value":[1,"abc"]}`), false},
	{"escaped value", vectorBody(`{"metric":{},"value":[1,"\u0031"]}`), false},
	{"unquoted value", vectorBody(`{"metric":{},"value":[1,1]}`), false},
	{"quoted timestamp", vectorBody(`{"metric":{},"value":["1","1"]}`), false},
	{"short value", vectorBody(`{"metric":{},"value":[1]}`), false},
	{"empty value", vectorBody(`{"metric":{},"value":[]}`), false},
	{"long value", vectorBody(`{"metric":{},"value":[1,"1",2]}`), false},
	{"null value", vectorBody(`{"metric":{},"value":null}`), false},
	{"null in value", vectorBody(`{"metric":{},"value":[null,null]}`), false},
	{"null metric", vectorBody(`{"metric":null,"value":[1,"1"]}`), false},
	{"null label", vectorBody(`{"metric":{"a":null},"value":[1,"1"]}`), false},
	{"numeric label", vectorBody(`{"metric":{"a":1},"value":[1,"1"]}`), false},
	{"null row", vectorBody(`null`), false},
	{"row without metric", vectorBody(`{"value":[1,"1"]}`), false},
	{"row without value", vectorBody(`{"metric":{"a":"b"}}`), false},
	{"duplicate metric", vectorBody(`{"metric":{"a":"1"},"metric":{"b":"2"},"value":[1,"1"]}`), false},
	{"duplicate value", vectorBody(`{"metric":{},"value":[1,"1"],"value":[2,"2"]}`), false},
	{"other letter case in a row", vectorBody(`{"Metric":{"a":"1"},"VALUE":[1,"1"]}`), false},
	{"escaped member name in a row", vectorBody(`{"m\u0065tric":{"a":"1"},"value":[1,"1"]}`), false},
	{"unknown member in a row", vectorBody(`{"metric":{},"value":[1,"1"],"x":1}`), false},
	{"histogram", vectorBody(`{"metric":{"a":"b"},"histogram":[1,{"count":"2","sum":"3","buckets":[[0,"1","2","2"]]}]}`), false},
	{"matrix", `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"a":"b"},"values":[[1,"1"],[2,"2"]]}]}}`, false},
	{"matrix holding vector rows", `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"a":"b"},"value":[1,"1"]}]}}`, false},
	{"scalar", `{"status":"success","data":{"resultType":"scalar","result":[1,"1"]}}`, false},
	{"string", `{"status":"success","data":{"resultType":"string","result":[1,"x"]}}`, false},
	{"unknown result type", `{"status":"success","data":{"resultType":"other","result":[]}}`, false},
	{"escaped result type", `{"status":"success","data":{"resultType":"v\u0065ctor","result":[]}}`, false},
	{"no result type", `{"status":"success","data":{"result":[]}}`, false},
	{"no result", `{"status":"success","data":{"resultType":"vector"}}`, false},
	{"null result", `{"status":"success","data":{"resultType":"vector","result":null}}`, false},
	{"null data", `{"status":"success","data":null}`, false},
	{"data of the wrong type", `{"status":"success","data":[1]}`, false},
	{"no data", `{"status":"success"}`, false},
	{"duplicate data", `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}]},"data":{"resultType":"vector","result":[]}}`, false},
	{"duplicate result", `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}],"result":[]}}`, false},
	{"duplicate result type", `{"status":"success","data":{"resultType":"matrix","resultType":"vector","result":[]}}`, false},
	{"other letter case of data", `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}]},"DATA":{"resultType":"vector","result":[]}}`, false},
	{"other letter case of result", `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}],"Result":[]}}`, false},
	{"folded letter of result", `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}],"reſult":[]}}`, false},
	{"escaped name of data", `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}]},"d\u0061ta":{"resultType":"vector","result":[]}}`, false},
	{"empty body", ``, false},
	{"top-level null", `null`, false},
	{"top-level array", `[]`, false},
	{"byte order mark", "\ufeff" + vectorBody(``), false},
	{"truncated in a row", vectorBody(`{"metric":{"a":"b"},"value":[1,"1"]}`)[:80], false},
	{"truncated at the end", strings.TrimSuffix(vectorBody(`{"metric":{"a":"b"},"value":[1,"1"]}`), "}"), false},
	{"trailing garbage", vectorBody(`{"metric":{"a":"b"},"value":[1,"1"]}`) + `x`, false},
	{"trailing second value", vectorBody(`{"metric":{"a":"b"},"value":[1,"1"]}`) + `{}`, false},
	{"syntax error after the rows", `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}]},"stats":{x}}`, false},
	{"trailing comma", vectorBody(`{"metric":{},"value":[1,"1"]},`), false},
}

// padBody makes a body long enough for the one-pass decoder with white space
// JSON ignores.
func padBody(body string) []byte {
	return []byte(strings.Repeat(" ", onePassMinBytes) + body)
}

func TestOnePass_SameOutcomeAsClientGolang(t *testing.T) {
	for _, tc := range onePassBodies {
		t.Run(tc.name, func(t *testing.T) {
			_, _, ok := decodeVector([]byte(tc.body))
			assert.Equal(t, tc.rows, ok, "whether the one-pass decoder reads the rows")

			for _, body := range [][]byte{[]byte(tc.body), padBody(tc.body)} {
				for _, code := range []int{http.StatusOK, http.StatusAccepted} {
					library, onePass, _, reqs := queryBoth(t, cannedAnswer{code, body})
					assert.Empty(t, diffOutcomes(library, onePass))
					assert.Len(t, reqs, 1, "a body handed to client_golang is not asked for again")
				}
			}
		})
	}
}

func TestOnePass_StatusCodesStayTheLibrarys(t *testing.T) {
	bodies := []string{
		`{"status":"error","errorType":"bad_data","error":"parse error"}`,
		`{"status":"error","errorType":"timeout","error":"late","warnings":["w"],"infos":["i"]}`,
		vectorBody(`{"metric":{"a":"b"},"value":[1,"1"]}`),
		`not json`,
		``,
	}
	for _, code := range []int{204, 400, 401, 403, 404, 405, 422, 429, 500, 501, 503} {
		for _, body := range bodies {
			library, onePass, libraryReqs, onePassReqs := queryBoth(t, cannedAnswer{code, padBody(body)})
			assert.Empty(t, diffOutcomes(library, onePass), "%d %s", code, body)
			assertSameRequests(t, libraryReqs, onePassReqs)
		}
	}
}

func assertSameRequests(t *testing.T, want, got []*http.Request) {
	t.Helper()
	require.Len(t, got, len(want))
	for i := range want {
		assert.Equal(t, want[i].Method, got[i].Method)
		assert.Equal(t, want[i].URL.String(), got[i].URL.String())
		assert.Equal(t, want[i].Header, got[i].Header)
		assert.Equal(t, want[i].ContentLength, got[i].ContentLength)
	}
}

func TestOnePass_GetFallbackAnswerIsDecoded(t *testing.T) {
	rows := vectorBody(`{"metric":{"a":"b"},"value":[1,"7"]}`)
	for _, code := range []int{http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusNotImplemented} {
		library, onePass, libraryReqs, reqs := queryBoth(t,
			cannedAnswer{code, []byte("no")}, cannedAnswer{http.StatusOK, padBody(rows)})
		require.NoError(t, onePass.err)
		assert.Empty(t, diffOutcomes(library, onePass))
		require.Len(t, onePass.val, 1)
		require.Len(t, reqs, 2)
		assert.Equal(t, http.MethodPost, reqs[0].Method)
		assert.Equal(t, http.MethodGet, reqs[1].Method)
		assertSameRequests(t, libraryReqs, reqs)
	}
}

// The client New builds decodes in one pass: a bad query keeps its type and an
// oversized answer keeps its error through the whole transport chain.
func TestClient_OnePassKeepsErrorTypes(t *testing.T) {
	c, err := New("http://upstream.invalid", nil)
	require.NoError(t, err)
	api, ok := c.api.(onePassAPI)
	require.True(t, ok, "New wires the one-pass API")
	assert.NotNil(t, api.client)

	_, onePass, _, _ := queryBoth(t, cannedAnswer{http.StatusBadRequest, []byte(`{"status":"error","errorType":"bad_data","error":"unknown function"}`)})
	assert.True(t, IsBadQuery(fmt.Errorf("prom query x: %w", onePass.err)))

	rt := &responseLimitTransport{inner: &cannedTransport{answers: []cannedAnswer{{http.StatusOK, padBody(vectorBody(``))}}}, max: 10}
	pc, err := promapi.NewClient(promapi.Config{Address: "http://upstream.invalid", RoundTripper: rt})
	require.NoError(t, err)
	_, _, _, err = newOnePassAPI(pc).Query(t.Context(), "up", time.Unix(1, 0))
	assert.ErrorIs(t, err, ErrResponseTooLarge)
}

func TestRowsClient_TakesRowsFromLongAnswersOnly(t *testing.T) {
	short := vectorBody(`{"metric":{"a":"b"},"value":[1,"1"]}`)
	long := string(padBody(short))
	for _, tc := range []struct {
		name string
		body string
		rows model.Vector
		want string
	}{
		{"short answer", short, nil, short},
		{"long answer", long, model.Vector{{Metric: model.Metric{"a": "b"}, Timestamp: 1000, Value: 1}}, string(padBody(vectorBody(``)))},
		{"long answer without rows", string(padBody(vectorBody(``))), model.Vector{}, string(padBody(vectorBody(``)))},
		{"long answer that is not a vector", string(padBody(`{"status":"success"}`)), nil, string(padBody(`{"status":"success"}`))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pc, err := promapi.NewClient(promapi.Config{
				Address:      "http://upstream.invalid",
				RoundTripper: &cannedTransport{answers: []cannedAnswer{{http.StatusOK, []byte(tc.body)}}},
			})
			require.NoError(t, err)
			c := &rowsClient{Client: pc}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://upstream.invalid/", http.NoBody)
			require.NoError(t, err)
			_, body, err := c.Do(t.Context(), req) //nolint:bodyclose // promapi.Client closes the body
			require.NoError(t, err)
			assert.Equal(t, tc.rows, c.vec)
			assert.Equal(t, tc.want, string(body))
		})
	}
}

func TestDecodeVector_LabelStringsAreSharedAndDetached(t *testing.T) {
	body := []byte(vectorBody(`{"metric":{"cluster":"alpha","pod":"p1"},"value":[1,"1"]},{"metric":{"cluster":"alpha","pod":"p2"},"value":[1,"2"]}`))
	vec, envelope, ok := decodeVector(body)
	require.True(t, ok)
	assert.JSONEq(t, vectorBody(``), string(envelope))

	for i := range body {
		body[i] = 'X'
	}
	assert.Equal(t, model.Metric{"cluster": "alpha", "pod": "p1"}, vec[0].Metric, "a label string aliases the response buffer")
	assert.Equal(t, model.Metric{"cluster": "alpha", "pod": "p2"}, vec[1].Metric)
	assert.Same(t, stringData(vec[0].Metric["cluster"]), stringData(vec[1].Metric["cluster"]), "a repeated value is stored once")
}

func stringData(s model.LabelValue) *byte { return unsafe.StringData(string(s)) }

func FuzzOnePass_SameOutcomeAsClientGolang(f *testing.F) {
	for _, tc := range onePassBodies {
		f.Add([]byte(tc.body))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		library, onePass, _, reqs := queryBoth(t, cannedAnswer{http.StatusOK, padBody(string(body))})
		if d := diffOutcomes(library, onePass); d != "" {
			t.Fatalf("%q: %s", body, d)
		}
		if len(reqs) != 1 {
			t.Fatalf("%q: %d requests", body, len(reqs))
		}
	})
}
