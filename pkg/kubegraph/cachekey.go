package kubegraph

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"time"

	"github.com/akira-core/kube-state-graph/pkg/graph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// BodyVersion numbers the bodies this module produces. It is part of every
// CacheKey, so bodies stored by a release that produced different ones are never
// served by this one.
//
// Raise it in every change that can alter a body for the same request and the
// same upstream data: a new attribute, another join rule, a different rounding.
// A golden body that changes without it fails
// TestGolden_BodyVersionCoversEveryGolden in internal/api; the goldens do not
// cover every build rule, so the rest is up to the author of the change.
const BodyVersion = 4

// CacheKey names the request the way a cache of finished bodies needs it: equal
// for two requests that mean the same graph, different for any two that do not.
// It issues no query. The form is
//
//	v<BodyVersion>:<endpoint>:<64 hex digits>
//
// Order, repetition and empty values of a filter or root, a default written out,
// the notation of start and end, and parameters the endpoint ignores do not
// change the key. Neither does moving the whole window within one
// Options.EndAlign step of its end. A fixed start with a moving end is another
// window each time, and another key.
//
// The key describes the request ONLY. It says nothing about the engine:
// upstreams, credentials, route store, configured label names, the Application
// source, or the tenant it builds for. A store shared by engines that differ in
// any of them MUST have the caller's own namespace in front of the key, or one
// engine is served another's graph.
//
// Parameters the endpoint rejects have no key and return the same *ParseError as
// a build. A request that parses but that the build refuses (a root set over the
// per-request cap) has one: its build returns an error, and an error is not
// something to store.
func (e *Engine) CacheKey(ep Endpoint, v url.Values) (string, error) {
	r, err := e.resolve(ep, v)
	if err != nil {
		return "", err
	}
	// The whole request is encoded rather than a list of its fields: a field
	// added to a request type later is then part of the key without anyone
	// remembering it. JSON quotes every value and sorts map keys, so the
	// encoding is unambiguous and deterministic. The instants are integers
	// because time.Time refuses to encode a year above 9999, which the parsers
	// accept.
	raw, err := json.Marshal(struct {
		Start, End instant
		Request    any
	}{instantOf(r.start), instantOf(r.end), r.canonical})
	if err != nil {
		return "", fmt.Errorf("kubegraph: encode cache key: %w", err)
	}
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("v%d:%s:%s", BodyVersion, ep, hex.EncodeToString(sum[:])), nil
}

// instant is a time as Unix seconds and nanoseconds, whatever its location.
type instant struct {
	Sec  int64
	Nsec int
}

func instantOf(t time.Time) instant { return instant{Sec: t.Unix(), Nsec: t.Nanosecond()} }

// canonicalSelector sorts each value list and drops repeated and empty values,
// which is what rendering a list does. The lists are new: the parsed ones are
// the caller's own url.Values slices.
func canonicalSelector(s promql.Selector) promql.Selector {
	s.AZ = nonEmptySorted(s.AZ)
	s.Env = nonEmptySorted(s.Env)
	s.Cluster = nonEmptySorted(s.Cluster)
	s.Namespace = nonEmptySorted(s.Namespace)
	return s
}

// canonicalStorageScope makes an empty filter set nil. The roots need nothing:
// graph.NewStorageScope already sorts and de-duplicates them.
func canonicalStorageScope(s graph.StorageScope) graph.StorageScope {
	s.Clusters, s.Namespaces = canonicalSet(s.Clusters), canonicalSet(s.Namespaces)
	return s
}

// canonicalSet maps the two spellings of "no filter" — no set, and a set left
// empty by `?cluster=` — to one.
func canonicalSet(set map[string]struct{}) map[string]struct{} {
	if len(set) == 0 {
		return nil
	}
	return set
}
