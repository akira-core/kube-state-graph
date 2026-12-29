package promql

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	promapi "github.com/prometheus/client_golang/api"
	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
)

// onePassMinBytes is the shortest response body decoded in one pass. A shorter
// one holds a handful of rows, where setting up the decoder costs as much as it
// saves (BenchmarkInstantDecode), so client_golang reads it whole.
const onePassMinBytes = 1024

// onePassAPI is client_golang's API with the rows of an instant vector decoded
// in one pass. client_golang still builds the request, falls back to GET,
// decides every error and decodes the whole envelope around the rows.
type onePassAPI struct {
	v1.API
	client promapi.Client
}

func newOnePassAPI(c promapi.Client) v1.API {
	return onePassAPI{API: v1.NewAPI(c), client: c}
}

// Query returns exactly what client_golang's Query returns for the same answer.
func (a onePassAPI) Query(ctx context.Context, query string, ts time.Time, opts ...v1.Option) (model.Value, v1.Warnings, v1.Infos, error) {
	rows := &rowsClient{Client: a.client}
	val, warns, infos, err := v1.NewAPI(rows).Query(ctx, query, ts, opts...)
	if _, ok := val.(model.Vector); ok && rows.vec != nil {
		val = rows.vec
	}
	return val, warns, infos, err
}

// rowsClient serves one query. It takes the rows out of a successful vector
// answer into vec and passes client_golang the same body with an empty
// result; any other answer passes through untouched, with vec nil.
type rowsClient struct {
	promapi.Client
	vec model.Vector
}

func (c *rowsClient) Do(ctx context.Context, req *http.Request) (*http.Response, []byte, error) {
	c.vec = nil
	resp, body, err := c.Client.Do(ctx, req)
	if err != nil || resp.StatusCode/100 != 2 || len(body) < onePassMinBytes {
		return resp, body, err
	}
	vec, envelope, ok := decodeVector(body)
	if !ok {
		return resp, body, nil
	}
	c.vec = vec
	return resp, envelope, nil
}

// errNotPlain stops a one-pass decode of an answer that client_golang must
// read instead. It never leaves this file.
var errNotPlain = errors.New("not a plain vector answer")

// decodeVector decodes the rows of an instant vector answer. envelope is body
// with the result array emptied. ok is false, and body is left as it was, for
// anything but a complete JSON document whose rows each hold one string-valued
// metric object and one [timestamp, "value"] pair: a histogram, a null, an
// unknown or repeated member, invalid UTF-8 or a number client_golang rejects.
func decodeVector(body []byte) (vec model.Vector, envelope []byte, ok bool) {
	d := vectorDecoder{
		// A repeated label name keeps its last value, as in client_golang.
		dec:  jsontext.NewDecoder(bytes.NewBuffer(body), jsontext.AllowDuplicateNames(true)),
		text: map[string]string{},
	}
	if err := d.document(); err != nil {
		return nil, nil, false
	}
	return d.vec, slices.Concat(body[:d.start], []byte("[]"), body[d.end:]), true
}

// vectorDecoder is the state of one decodeVector call.
type vectorDecoder struct {
	dec *jsontext.Decoder
	vec model.Vector
	// start and end delimit the result array in the body.
	start, end int64
	// text holds one copy of every distinct label name and value. A copy, so
	// that a label never keeps the response buffer alive.
	text map[string]string
	// unquoted is scratch space for strings holding an escape.
	unquoted []byte
	// stampText is the last timestamp read and stamp its value: the rows of an
	// instant answer share one.
	stampText []byte
	stamp     model.Time
}

// document reads the envelope: exactly one data member and nothing after it.
func (d *vectorDecoder) document() error {
	seen := false
	err := d.members(func(name string) error {
		switch {
		case name == "data" && !seen:
			seen = true
			return d.data()
		case strings.EqualFold(name, "data"):
			return errNotPlain // client_golang matches names in any letter case
		}
		return d.dec.SkipValue()
	})
	if err != nil {
		return err
	}
	if !seen {
		return errNotPlain
	}
	if _, err := d.dec.ReadToken(); !errors.Is(err, io.EOF) {
		return errNotPlain
	}
	return nil
}

// data reads the data member: one resultType "vector" and one result.
func (d *vectorDecoder) data() error {
	typed := false
	err := d.members(func(name string) error {
		switch {
		case name == "resultType" && !typed:
			typed = true
			v, err := d.dec.ReadValue()
			if err == nil && string(v) != `"vector"` {
				err = errNotPlain
			}
			return err
		case name == "result" && d.vec == nil:
			return d.result()
		case strings.EqualFold(name, "resultType"), strings.EqualFold(name, "result"):
			return errNotPlain
		}
		return d.dec.SkipValue()
	})
	if err == nil && (!typed || d.vec == nil) {
		err = errNotPlain
	}
	return err
}

// members reads one object, calling member after each name to read its value.
func (d *vectorDecoder) members(member func(name string) error) error {
	if err := d.expect('{'); err != nil {
		return err
	}
	for d.dec.PeekKind() != '}' {
		name, err := d.readString()
		if err != nil {
			return err
		}
		if err := member(name); err != nil {
			return err
		}
	}
	return d.expect('}')
}

func (d *vectorDecoder) result() error {
	if err := d.expect('['); err != nil {
		return err
	}
	d.start = d.dec.InputOffset() - 1
	d.vec = model.Vector{}
	for d.dec.PeekKind() != ']' {
		s, err := d.sample()
		if err != nil {
			return err
		}
		d.vec = append(d.vec, s)
	}
	if err := d.expect(']'); err != nil {
		return err
	}
	d.end = d.dec.InputOffset()
	return nil
}

func (d *vectorDecoder) sample() (*model.Sample, error) {
	if err := d.expect('{'); err != nil {
		return nil, err
	}
	s := &model.Sample{}
	valued := false
	for d.dec.PeekKind() != '}' {
		name, err := d.dec.ReadValue()
		if err != nil {
			return nil, err
		}
		switch {
		case string(name) == `"metric"` && s.Metric == nil:
			s.Metric, err = d.metric()
		case string(name) == `"value"` && !valued:
			valued = true
			err = d.value(s)
		default:
			err = errNotPlain
		}
		if err != nil {
			return nil, err
		}
	}
	if s.Metric == nil || !valued {
		return nil, errNotPlain
	}
	return s, d.expect('}')
}

func (d *vectorDecoder) metric() (model.Metric, error) {
	if err := d.expect('{'); err != nil {
		return nil, err
	}
	// The rows of one answer carry about the same label names.
	size := 0
	if n := len(d.vec); n > 0 {
		size = len(d.vec[n-1].Metric)
	}
	m := make(model.Metric, size)
	for d.dec.PeekKind() != '}' {
		name, err := d.readString()
		if err != nil {
			return nil, err
		}
		value, err := d.readString()
		if err != nil {
			return nil, err
		}
		m[model.LabelName(name)] = model.LabelValue(value)
	}
	return m, d.expect('}')
}

// value reads [timestamp, "value"] with the parsers client_golang uses.
func (d *vectorDecoder) value(s *model.Sample) error {
	if err := d.expect('['); err != nil {
		return err
	}
	stamp, err := d.dec.ReadValue()
	if err != nil {
		return err
	}
	if !bytes.Equal(stamp, d.stampText) {
		if err := d.stamp.UnmarshalJSON(stamp); err != nil {
			return err
		}
		d.stampText = append(d.stampText[:0], stamp...)
	}
	s.Timestamp = d.stamp
	value, err := d.dec.ReadValue()
	if err != nil {
		return err
	}
	if err := s.Value.UnmarshalJSON(value); err != nil {
		return err
	}
	return d.expect(']')
}

// readString reads a JSON string and returns the answer's one copy of it.
func (d *vectorDecoder) readString() (string, error) {
	raw, err := d.dec.ReadValue()
	if err != nil {
		return "", err
	}
	if raw.Kind() != '"' {
		return "", errNotPlain
	}
	text := []byte(raw[1 : len(raw)-1])
	if bytes.IndexByte(text, '\\') >= 0 {
		d.unquoted, err = jsontext.AppendUnquote(d.unquoted[:0], raw)
		if err != nil {
			return "", err
		}
		text = d.unquoted
	}
	if s, ok := d.text[string(text)]; ok {
		return s, nil
	}
	s := string(text)
	d.text[s] = s
	return s, nil
}

func (d *vectorDecoder) expect(kind jsontext.Kind) error {
	t, err := d.dec.ReadToken()
	if err == nil && t.Kind() != kind {
		err = errNotPlain
	}
	return err
}
