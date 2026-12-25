package build

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/common/model"
	"golang.org/x/sync/errgroup"

	"github.com/akira-core/kube-state-graph/pkg/graph"
)

// defaultListenerPort is the listener-port fallback when neither the peer-address
// value nor the optional port dimensions carry a listener port. 443 rather
// than 80: a Gateway declaring only :443 (or an httpsRedirect :80 stub) is the
// common global-FQDN ingress shape, and a wrong guess fails as "no listener"
// (→ external), never as a wrong destination.
const defaultListenerPort = 443

// peerLabels bundles the client-recorded peer dimensions of one service-graph
// sample that feed the unknown-server enrichment: the three peer-address labels
// the peer-address precedence reads, plus the two OPTIONAL dimensions route
// resolution reads (destination IPs and listener port).
// client_network_peer_port is deliberately NOT read — a port participates in
// neither peer identification nor node naming; the listener-port dimensions
// below are the older client_server_port / client_net_peer_port pair used only
// by route resolution.
type peerLabels struct {
	serverAddress      string // client_server_address (checked first)
	networkPeerAddress string // client_network_peer_address (checked second)
	netPeerName        string // client_net_peer_name (checked third)
	dnsAnswers         string // client_dns_answers — raw label, parsed lazily
	serverPort         string // client_server_port
	netPeerPort        string // client_net_peer_port
}

// peerLabelsOf extracts the bundle from one sample's metric.
func peerLabelsOf(m model.Metric) peerLabels {
	return peerLabels{
		serverAddress:      string(m["client_server_address"]),
		networkPeerAddress: string(m["client_network_peer_address"]),
		netPeerName:        string(m["client_net_peer_name"]),
		dnsAnswers:         string(m["client_dns_answers"]),
		serverPort:         string(m["client_server_port"]),
		netPeerPort:        string(m["client_net_peer_port"]),
	}
}

// serverPeerLabelsOf extracts the SERVER-side mirror bundle of one span-link
// sample's metric: the exporter records the consumer side's own broker peer
// address under server_-prefixed mirrors of the client labels. v1 emits no
// server_network_peer_address and no server_net_peer_port, so those fields stay
// empty — peerLabels.value() and derivePort skip empty fields, which keeps the
// peer-address precedence and the listener-port ladder applicable unchanged
// (one struct, two constructors, zero forked logic).
func serverPeerLabelsOf(m model.Metric) peerLabels {
	return peerLabels{
		serverAddress: string(m["server_server_address"]),
		netPeerName:   string(m["server_net_peer_name"]),
		dnsAnswers:    string(m["server_dns_answers"]),
		serverPort:    string(m["server_server_port"]),
	}
}

// value returns the peer-address value under the peer-address precedence:
// client_server_address first, client_network_peer_address second,
// client_net_peer_name third. The first non-empty wins outright — a non-empty
// higher-precedence label that fails to classify does NOT fall through to a
// lower-precedence one. "" when all three are absent.
func (p peerLabels) value() string {
	if p.serverAddress != "" {
		return p.serverAddress
	}
	if p.networkPeerAddress != "" {
		return p.networkPeerAddress
	}
	return p.netPeerName
}

// truncateBracketSuffix implements the bracket-suffix rule: cut a peer-address
// value at the first '[' whose index is > 0, discarding
// that byte and everything after it. Runs BEFORE splitPeerAddressPort so
// net.SplitHostPort sees a well-formed authority.
//
// Why needed: some instrumentations append a bracketed connection/session
// identifier to the authority (observed shape: "mongo.com:27017[-181]").
// net.SplitHostPort rejects a port segment containing '[' with "unexpected
// '[' in address" and returns the value unchanged, and classifyK8sDNS performs
// no DNS-1123 validation, so such a value would garbage-classify into a
// namespace that can never match (service="mongo", namespace="com:27017[-181]").
//
// Why the index-0 guard: a leading '[' is the IPv6 bracket form
// ([2001:db8::1]:8080), which net.SplitHostPort ALREADY handles correctly —
// it strips the brackets and yields a host net.ParseIP accepts, so a
// dual-stack cluster's IPv6 ClusterIP peer resolves. An unconditional
// first-'[' cut would truncate that value to the empty string and regress a
// peer that currently resolves. The guard is a property of the value's
// shape, not of which label supplied it — this function is called uniformly
// on all three peer-address labels, keeping the resolver provenance-free.
func truncateBracketSuffix(value string) string {
	if i := strings.IndexByte(value, '['); i > 0 {
		return value[:i]
	}
	return value
}

// splitPeerAddressPort best-effort splits a trailing ":<port>" suffix off a
// peer-address value (after truncateBracketSuffix has already removed any
// bracketed connection identifier). net.SplitHostPort fails on a plain
// hostname/IP with no port (no colon) or on an unbracketed IPv6 literal
// (ambiguous colon) — either failure yields the raw, unsplit value as the host
// and "" as the port. A bracketed IPv6 authority ([<ipv6>]:<port>) is the one
// bracketed shape this function handles correctly on its own — it strips the
// brackets and the port together — which is why truncateBracketSuffix guards
// index 0 rather than cutting unconditionally. This is the pre-change
// stripPeerAddressPort with the port RETURNED instead of discarded (step 1 of
// the listener-port precedence); every classification caller keeps using the
// host alone, so their behaviour is unchanged.
func splitPeerAddressPort(value string) (host, port string) {
	h, p, err := net.SplitHostPort(value)
	if err != nil {
		return value, ""
	}
	return h, p
}

// derivePort implements the listener-port precedence: (1) the
// ":<port>" split off the peer-address value, (2) the optional
// client_server_port then client_net_peer_port dimension, (3) 443. A value
// that does not parse as a port number falls through to the next step.
func derivePort(hostPort string, p peerLabels) int {
	for _, cand := range []string{hostPort, p.serverPort, p.netPeerPort} {
		if cand == "" {
			continue
		}
		if n, err := strconv.Atoi(cand); err == nil && n > 0 && n <= 65535 {
			return n
		}
	}
	return defaultListenerPort
}

// parseDNSAnswers parses the optional client_dns_answers dimension into the
// destination-IP list. Exporters flatten the OTel string-array attribute in
// several shapes ("10.0.0.1", "10.0.0.1,10.0.0.2", "[10.0.0.1 10.0.0.2]"), so
// the parse is permissive: brackets stripped, split on commas/semicolons/
// whitespace, non-IP tokens dropped, order preserved, duplicates removed.
// Order matters only for determinism of the joined key — the resolver selects
// one ingress cluster per IP and requires the selections to agree, which is
// order-free.
func parseDNSAnswers(raw string) []string {
	raw = strings.Trim(raw, "[]")
	if raw == "" {
		return nil
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t'
	})
	var out []string
	seen := map[string]bool{}
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f == "" || seen[f] || net.ParseIP(f) == nil {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	return out
}

// routeKey identifies one distinct route-resolution question within a build.
// The resolution instant is deliberately absent — it is constant per build — so
// multiple samples naming the same (caller cluster, host, port, IPs) share
// one engine invocation. The caller cluster stays a key dimension even though
// it no longer scopes the store: two callers in different
// clusters may legitimately resolve the same host to different ingress
// clusters via the family-first selection. ips is the parsed answer list
// joined by "," (order preserved from the label, so the key is a pure
// function of the sample).
type routeKey struct {
	callerCluster string
	host          string
	path          string
	port          int
	ips           string
}

// routeEntry is one resolved routeKey: the outcome (and destination on a hit)
// or the fact that the resolver errored. Misses are recorded too, so the
// parse can log the precise route_engine_* reason without re-consulting the
// resolver (the parse stays I/O-free).
type routeEntry struct {
	dest    RouteDestination
	outcome RouteOutcome
	failed  bool // resolver returned an error — logged as route_engine_error
}

// routeIndex is the prefetched answer set handed into parseServiceGraphRoutes.
// A nil index means route resolution is off (no resolver, or nothing to ask).
type routeIndex map[routeKey]routeEntry

// answersAll reports whether every collected key got an answer. A key the
// resolver failed on has a failed entry; a key the cap dropped, the batch left
// unanswered or a batch panic swallowed has none. A miss is an entry like any
// other, so it counts as answered.
func (idx routeIndex) answersAll(keys []routeKey) bool {
	return !slices.ContainsFunc(keys, func(k routeKey) bool {
		entry, ok := idx[k]
		return !ok || entry.failed
	})
}

// peerRouteKey derives the routeKey for one unknown-server endpoint from the
// already-resolved client pod and the sample's peer labels. ok=false when the
// sample carries no peer-address value (nothing to resolve — the endpoint
// drops exactly as before). Shared by the collectRouteQueries prescan and by
// resolveUnknownServerPeer so the two can never derive different keys for the
// same sample (the anti-drift requirement).
func peerRouteKey(anchorCluster string, peer peerLabels) (routeKey, bool) {
	value := peer.value()
	if value == "" {
		return routeKey{}, false
	}
	// Truncate before the port split so both the route-key host and the
	// classify host in resolveUnknownServerPeer stay identical (anti-drift).
	host, portStr := splitPeerAddressPort(truncateBracketSuffix(value))
	return routeKey{
		callerCluster: anchorCluster,
		host:          host,
		path:          "/", // the metric carries no HTTP path dimension
		port:          derivePort(portStr, peer),
		ips:           strings.Join(parseDNSAnswers(peer.dnsAnswers), ","),
	}, true
}

// request expands a routeKey back into the RouteRequest posed to the engine.
// at is the build window's end — the single instant the engine evaluates at.
func (k routeKey) request(at time.Time) RouteRequest {
	var ips []string
	if k.ips != "" {
		ips = strings.Split(k.ips, ",")
	}
	return RouteRequest{
		CallerCluster: k.callerCluster,
		Host:          k.host,
		Path:          k.path,
		Port:          k.port,
		IPs:           ips,
		At:            at,
	}
}

// collectRouteQueries is the pure prescan over the service-graph vector: it
// returns the deduped routeKey set for every endpoint that WOULD fall to an
// external node in resolveUnknownServerPeer — i.e. every endpoint route
// resolution could still save. It mirrors the parse loop's per-sample
// preconditions (zero-rate drop, self-loop UID guard, wholly-empty-side drop,
// the unknown-server trigger) and the classification ladder via the same
// sgResolver methods the parse uses (lookupClientPod, classifyPeerHost,
// anchorHolds), so the two cannot drift. It materialises nothing: only the
// resolver's immutable topology indexes are consulted.
//
// Collection deliberately covers ALL THREE external branches: a
// host no grammar matches, an IP literal with no ClusterIP hit, AND a
// classified (namespace, service) the anchor cluster does not hold — the
// branch a global FQDN like api.example.com actually takes. An endpoint with
// no parseable client_dns_answers IP is NOT collected: the IPs
// select the ingress cluster, so without them the engine has nothing to
// select with — the parse records route_engine_no_ip and falls external.
func collectRouteQueries(vec model.Vector, topology Topology) []routeKey {
	if len(vec) == 0 {
		return nil
	}
	// The prescan is pure lookup — it materialises nothing — so the filtered
	// flag is irrelevant here; ReadServiceGraph shares its own resolver anyway.
	return collectRouteQueriesWith(vec, newSGResolver(topology, false))
}

// viaRouteKey derives the route key for one endpoint anchored on its OWN
// already-resolved topology pod, applying the prescan's full skip chain: no
// peer value, an in-cluster classification the anchor holds, a Pod-IP-
// resolvable host (an AMBIGUOUS family deliberately does not skip — the
// parse falls external there, so the engine should get its chance), or no
// destination IPs (the ingress cluster cannot be selected without one) all
// yield ok=false — the parse never consults the route index for such
// an endpoint, so the engine must not be asked about it either. Shared by the
// unknown-server collection branch and the span-link via-key branch so the
// two cannot drift, and mirrored lookup-only by viaNodeID in the parse.
func (r *sgResolver) viaRouteKey(ownPod *graph.PodNode, peer peerLabels) (routeKey, bool) {
	anchorCluster := ownPod.Labels()["cluster"]
	key, ok := peerRouteKey(anchorCluster, peer)
	if !ok {
		return routeKey{}, false // no peer value — the endpoint drops, nothing to resolve
	}
	// Skip endpoints the existing in-cluster ladder already resolves: the
	// route engine is consulted ONLY where the parse would fall external.
	if ns, svc, classified := r.classifyPeerHost(key.host, ownPod.Labels()["namespace"], anchorCluster); classified && r.anchorHolds(anchorCluster, ns, svc) {
		return routeKey{}, false
	}
	// Same reason, for the pod-IP peer step: an IP
	// literal that resolves to a pod in the anchor cluster's family never
	// reaches the parse's external fallback.
	if pod, _ := r.lookupPeerPodIP(anchorCluster, key.host); pod != nil {
		return routeKey{}, false
	}
	if key.ips == "" {
		return routeKey{}, false
	}
	return key, true
}

// collectRouteQueriesWith is the prescan over an already-built resolver.
// ReadServiceGraph shares ONE resolver between the prescan and the parse: the
// indexes consulted here are immutable and read-only, and building them scans
// every pod and Service across every cluster.
func collectRouteQueriesWith(vec model.Vector, r *sgResolver) []routeKey {
	if len(vec) == 0 {
		return nil
	}

	var keys []routeKey
	seen := map[routeKey]bool{}
	add := func(key routeKey) {
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	for _, s := range vec {
		if !(s.Value > 0) {
			continue
		}
		clientLabel := string(s.Metric["client"])
		serverLabel := string(s.Metric["server"])
		// Through the SAME ladder the parse uses, tally-free: the prescan
		// re-reads this vector, and lookupClientPod's cluster-scoped fast path
		// must key on the identity or the prescan would decide a different
		// client pod than the parse does.
		traceCluster := r.clusters.identify(s.Metric)
		clientUID := string(s.Metric["client_k8s_pod_uid"])
		serverUID := string(s.Metric["server_k8s_pod_uid"])
		clientUID, serverUID = normalizeSelfLoopUIDs(clientUID, serverUID, clientLabel, serverLabel)
		if (clientUID == "" && clientLabel == "") || (serverUID == "" && serverLabel == "") {
			continue // wholly-empty side: the parse drops the series pre-resolution
		}

		// Span-link series: each side whose own
		// pod resolves may consult the route index for its broker peer address
		// (viaNodeID in the parse), so its key must be collected — anchored on
		// that side's own pod cluster. Mirrors the parse's no-consumer guard: a
		// link series whose server side is the "unknown" sentinel with no
		// resolvable pod contributes no via markers in the parse,
		// so the link branch skips it here too — the unknown-server branch
		// below still derives the identical key for the enrichment path, so
		// the collected set is unchanged either way (`seen` would unify them).
		if string(s.Metric["edge_relation"]) == relationLink {
			serverPod, serverKnown := (*graph.PodNode)(nil), false
			if serverUID != "" {
				serverPod, serverKnown = r.podByUID[serverUID]
			}
			if serverLabel != sentinelUnknown || serverKnown {
				if clientPod := r.lookupClientPod(traceCluster, clientUID); clientPod != nil {
					if key, ok := r.viaRouteKey(clientPod, peerLabelsOf(s.Metric)); ok {
						add(key)
					}
				}
				if serverKnown {
					if key, ok := r.viaRouteKey(serverPod, serverPeerLabelsOf(s.Metric)); ok {
						add(key)
					}
				}
			}
		}

		if serverLabel != sentinelUnknown {
			continue
		}
		if serverUID != "" {
			if _, known := r.podByUID[serverUID]; known {
				continue // server resolves to a real pod — enrichment never fires
			}
		}
		clientPod := r.lookupClientPod(traceCluster, clientUID)
		if clientPod == nil {
			continue // trigger requires a REAL topology client pod
		}
		if key, ok := r.viaRouteKey(clientPod, peerLabelsOf(s.Metric)); ok {
			add(key)
		}
	}
	// Deterministic resolution order: sorted, not vector-arrival order.
	slices.SortFunc(keys, func(a, b routeKey) int {
		return cmp.Or(
			cmp.Compare(a.callerCluster, b.callerCluster),
			cmp.Compare(a.host, b.host),
			cmp.Compare(a.port, b.port),
			cmp.Compare(a.ips, b.ips),
		)
	})
	return keys
}

// Bounds on the per-build route-resolution work. A key can cost one
// cross-cluster probe, a handful of ClickHouse round-trips per destination IP,
// one in-process istiod translation and one router_check_tool fork/exec
// (~50-60ms), all on the request path. A resolver may amortise that — the
// engine in pkg/route shares work per build, caches answers across builds and
// bounds its own work process-wide — but these bounds hold for any resolver.
//
// routeResolveConcurrency is a fixed constant rather than a flag: the useful
// value is bounded by the matcher's process cost, not by anything an operator
// can observe, and the repo does not add tuning knobs speculatively.
//
// maxRouteKeys is a backstop against a build whose service graph carries an
// unbounded number of distinct external FQDNs. Keys are resolved in the
// prescan's deterministic sorted order, so the truncation point is a function of
// the data rather than of scheduling — and it is always logged.
const (
	routeResolveConcurrency = 4
	maxRouteKeys            = 512
)

// errRouteCallTimeout is the cause stamped on each per-key resolution context,
// so a failed call's debug line tells its own timeout apart from the build's
// deadline, whose cause propagates down to the per-call context.
var errRouteCallTimeout = errors.New("route resolution exceeded its per-call timeout")

// resolveRouteQueries answers the prescan's keys against the injected
// RouteResolver with bounded concurrency, each call bounded by perCallTimeout
// (zero = inherit ctx only). Errors and misses are recorded in the index —
// never returned — so a resolution failure can never fail a build; the
// parse logs the per-endpoint reason off the recorded entry.
//
// Concurrency cannot change the index's CONTENTS: entries are keyed by routeKey
// and each key's answer is independent of every other key's. What it changes is
// which keys are answered when the build deadline fires first — already
// wall-clock dependent in the serial version, and a successful build answers
// every key either way.
//
// With a resolver configured the returned index is ALWAYS non-nil (possibly
// empty): nil means "engine off", non-nil-empty means "engine on, nothing
// collected". The parse uses the distinction ONLY to pick the diagnostic
// reason for IP-less endpoints (route_engine_no_ip vs the original classify
// reason) — graph output MUST NOT depend on it.
func resolveRouteQueries(ctx context.Context, resolver RouteResolver, perCallTimeout time.Duration, keys []routeKey, at time.Time) routeIndex {
	if resolver == nil {
		return nil
	}
	if len(keys) > maxRouteKeys {
		// Never a silent cap: the dropped keys fall back to their pre-change
		// external behaviour, which is indistinguishable from "the engine had
		// nothing to say" unless it is said out loud.
		slog.Warn("route-engine key set exceeds the per-build cap; the remainder degrades to external nodes",
			"collected", len(keys), "resolved", maxRouteKeys, "dropped", len(keys)-maxRouteKeys)
		keys = keys[:maxRouteKeys]
	}
	// Upgrade to a per-build scope when the resolver offers one: keys sharing a
	// destination IP then collapse to a single ingress-cluster store read
	// (BuildScopedRouteResolver). The scope lives for this build only.
	if s, ok := resolver.(BuildScopedRouteResolver); ok {
		resolver = s.BuildScoped()
	}
	// Upgrade again when the (scoped) resolver takes the whole key set at once
	// (BatchRouteResolver): the engine then matches every key that shares a
	// RouteConfiguration in one router_check_tool run.
	if b, ok := resolver.(BatchRouteResolver); ok {
		return resolveRouteBatch(ctx, b, perCallTimeout, keys, at)
	}
	idx := make(routeIndex, len(keys))
	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(routeResolveConcurrency)
	for _, k := range keys {
		if gctx.Err() != nil {
			// Build deadline hit: stop asking. Uncollected keys simply have no
			// entry and fall back to their pre-change external reasons.
			break
		}
		g.Go(func() error {
			callCtx, cancel := ctx, context.CancelFunc(func() {})
			if perCallTimeout > 0 {
				callCtx, cancel = context.WithTimeoutCause(ctx, perCallTimeout, errRouteCallTimeout)
			}
			dest, outcome, err := resolveRouteRecovering(callCtx, resolver, k.request(at))
			// Read before cancel(), which would otherwise stamp context.Canceled.
			cause := context.Cause(callCtx)
			cancel()

			entry, record := routeEntry{dest: dest, outcome: outcome}, true
			if err != nil {
				slog.Debug("route-engine resolution errored (endpoint degrades to external)",
					"caller_cluster", k.callerCluster, "host", k.host, "port", k.port, "ips", k.ips,
					"error", err, "cause", cause)
				// A build-deadline cancellation is not an engine failure:
				// record nothing, so the endpoint keeps the pre-change external
				// reason a key the loop never reached would have had.
				entry, record = routeEntry{failed: true}, ctx.Err() == nil
			}
			if record {
				mu.Lock()
				idx[k] = entry
				mu.Unlock()
			}
			// The error is deliberately swallowed: route resolution can never
			// fail a build; it is recorded per key instead.
			return nil
		})
	}
	_ = g.Wait() // no goroutine returns an error; resolution never fails a build
	return idx
}

// resolveRouteBatch is resolveRouteQueries' batch branch: the whole (capped,
// sorted) key set goes to the resolver in one call, carrying the prescan's own
// concurrency and per-call timeout, and the answers are recorded under exactly
// the per-key rules — an unanswered key and an error after the build deadline
// record nothing, any other error records a failed entry.
func resolveRouteBatch(ctx context.Context, resolver BatchRouteResolver, perCallTimeout time.Duration, keys []routeKey, at time.Time) routeIndex {
	reqs := make([]RouteRequest, len(keys))
	for i, k := range keys {
		reqs[i] = k.request(at)
	}
	answers := resolveRoutesRecovering(ctx, resolver, reqs,
		RouteBatchLimits{Concurrency: routeResolveConcurrency, PerCallTimeout: perCallTimeout})

	idx := make(routeIndex, len(keys))
	for i, k := range keys {
		if i >= len(answers) || !answers[i].Answered {
			continue // never reached: keeps the pre-change external reason
		}
		a := answers[i]
		if a.Err != nil {
			slog.Debug("route-engine resolution errored (endpoint degrades to external)",
				"caller_cluster", k.callerCluster, "host", k.host, "port", k.port, "ips", k.ips,
				"error", a.Err)
			if ctx.Err() == nil {
				idx[k] = routeEntry{failed: true}
			}
			continue
		}
		idx[k] = routeEntry{dest: a.Dest, outcome: a.Outcome}
	}
	return idx
}

// resolveRoutesRecovering is resolver.ResolveRoutes with a panic on the
// calling goroutine turned into "no key answered" — every endpoint keeps its
// pre-change external reason, and the build goes on.
func resolveRoutesRecovering(ctx context.Context, resolver BatchRouteResolver, reqs []RouteRequest, limits RouteBatchLimits) (answers []RouteAnswer) {
	defer func() {
		if rec := recover(); rec != nil {
			slog.ErrorContext(ctx, "panic in batched route resolution (every endpoint degrades to external)",
				"keys", len(reqs), "panic", fmt.Sprint(rec), "stack", string(debug.Stack()))
			answers = nil
		}
	}()
	return resolver.ResolveRoutes(ctx, reqs, limits)
}

// errRoutePanic marks a key whose resolution panicked: recorded like any other
// engine error (route_engine_error), never propagated.
var errRoutePanic = errors.New("route resolution panicked")

// resolveRouteRecovering is resolver.ResolveRoute with a panic turned into that
// key's engine error. Route resolution can never fail a build, and a goroutine
// panic that escapes the errgroup would end the process: errgroup does not
// propagate a goroutine panic to Wait, and the engine links istiod, whose
// translation is far from panic-free on unexpected config.
func resolveRouteRecovering(ctx context.Context, resolver RouteResolver, req RouteRequest) (dest RouteDestination, outcome RouteOutcome, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			slog.ErrorContext(ctx, "panic in route resolution (endpoint degrades to external)",
				"caller_cluster", req.CallerCluster, "host", req.Host, "port", req.Port,
				"panic", fmt.Sprint(rec), "stack", string(debug.Stack()))
			dest, outcome, err = RouteDestination{}, "", fmt.Errorf("%w: %v", errRoutePanic, rec)
		}
	}()
	return resolver.ResolveRoute(ctx, req)
}

// routeIndexResolve is the parse-side consult: given the entry for one
// endpoint's key, it resolves a hit through the same resolveServiceLevel every
// other path uses, and otherwise records the precise route_engine_* reason
// before the caller falls back to the external node. ids is nil when the
// endpoint stays external; noted reports whether a route_engine_* reason was
// recorded (so the caller does not double-count the endpoint under its
// classify reason too — the classify reason survives as the classify_reason
// attribute).
func (r *sgResolver) routeIndexResolve(key routeKey, value, origReason string, t sgTrace) (ids []string, noted bool) {
	if r.routes == nil {
		return nil, false // engine off: pre-change behaviour
	}
	if key.ips == "" {
		// No destination IPs ⇒ the prescan never asked the engine.
		// Same outward result as engine-off (external), but with a distinct
		// reason so the missing client_dns_answers dimension is visible.
		r.noteExternal("route_engine_no_ip", t, "host", key.host, "port", key.port,
			"peer_address", value, "caller_cluster", key.callerCluster,
			"classify_reason", origReason)
		return nil, true
	}
	entry, ok := r.routes[key]
	if !ok {
		return nil, false // uncollected (build deadline hit): pre-change behaviour
	}
	// The route store's cluster column carries no az/env labels, so its names
	// resolve through the ladder's steps 2-3 only: an identity passes straight
	// through, a raw name is adopted while unambiguous, and anything else
	// stands verbatim and simply misses the topology lookups below — degrading
	// through the existing route_engine_dest_cluster_lacks_service path rather
	// than a new outcome.
	dest := entry.dest
	dest.Cluster = r.clusters.resolveForeign(dest.Cluster)

	switch {
	case entry.failed:
		r.noteExternal("route_engine_error", t, "host", key.host, "port", key.port,
			"peer_address", value, "caller_cluster", key.callerCluster, "classify_reason", origReason)
	case entry.outcome == RouteHit:
		// Anchor on the engine-selected ingress cluster, which may differ
		// from the caller's — the resulting pod-calls-service edge may cross
		// clusters. The backend resolves FIRST (family-wide, unchanged): a
		// backend topology miss keeps the existing external path with the
		// ingress never materialised.
		if ids := r.resolveServiceLevel(dest.Cluster, dest.Namespace, dest.Service); len(ids) > 0 {
			chain := false
			// When the destination carries the ingress LB Service identity and
			// every chain precondition holds, the endpoint resolves to BOTH the
			// ingress service and the backend: the caller's edges target the
			// entry point AND the routed backend directly (so the
			// caller→backend dependency survives the ingress hop), while the
			// locked-cluster ingress pods fan in between. Any precondition
			// failure keeps ids = the backend alone — today's direct shape.
			if chainIDs, ok := r.resolveRouteChain(dest, ids[0], t); ok {
				chainIDs = append(chainIDs, ids[0]) // [ingress, backend]
				ids, chain = chainIDs, true
			}
			slog.Debug("service-graph unknown-server peer resolved via route engine",
				"side", t.side, "peer_address", value, "host", key.host, "port", key.port,
				"outcome", string(entry.outcome), "chain", chain,
				"service", entry.dest.Service, "namespace", entry.dest.Namespace,
				"ingress_namespace", dest.IngressNamespace, "ingress_service", dest.IngressService,
				"ingress_cluster", dest.Cluster, "caller_cluster", key.callerCluster,
				"service_id", ids[0], "client", t.clientLabel, "server", t.serverLabel)
			return ids, true
		}
		// The engine's destination is not a Service the selected ingress
		// cluster holds in topology (config store and kube_service_info
		// disagree) — external.
		r.noteExternal("route_engine_dest_cluster_lacks_service", t,
			"service", entry.dest.Service, "namespace", entry.dest.Namespace,
			"host", key.host, "port", key.port, "ingress_cluster", dest.Cluster,
			"caller_cluster", key.callerCluster)
	case entry.outcome == RouteIngressLBService:
		// The ingress LB-Service fallback destination is the LB entry point
		// itself — "which ingress LB Service owns this IP" — so its
		// service-selects-pod fan-out is LOCKED to the selected cluster's own
		// endpoints (the pods actually behind the IP; a family sibling's
		// same-named Service is not). No synthesized edges: there is no routed
		// backend behind the entry point. The outcome dimension in the log
		// keeps the coarser semantics distinguishable from a routed hit.
		if ids := r.resolveServiceLevelInCluster(dest.Cluster, dest.Namespace, dest.Service); len(ids) > 0 {
			r.markIngressService(ids[0], roleIngressLB)
			slog.Debug("service-graph unknown-server peer resolved via route engine",
				"side", t.side, "peer_address", value, "host", key.host, "port", key.port,
				"outcome", string(entry.outcome),
				"service", entry.dest.Service, "namespace", entry.dest.Namespace,
				"ingress_cluster", dest.Cluster, "caller_cluster", key.callerCluster,
				"service_id", ids[0], "client", t.clientLabel, "server", t.serverLabel)
			return ids, true
		}
		r.noteExternal("route_engine_dest_cluster_lacks_service", t,
			"service", entry.dest.Service, "namespace", entry.dest.Namespace,
			"host", key.host, "port", key.port, "ingress_cluster", dest.Cluster,
			"caller_cluster", key.callerCluster)
	case entry.outcome == RouteNoListenerOnPort:
		// The mis-derived-listener-port signature, kept distinct from an
		// ordinary route miss so operators can spot a bad port guess.
		r.noteExternal("route_engine_no_listener_on_port", t, "host", key.host,
			"port", key.port, "peer_address", value, "caller_cluster", key.callerCluster)
	case entry.outcome == RouteNoServerForHost:
		// Servers listen on the port but none serves this host — the port
		// guess was right, so keep it distinct from no_listener_on_port.
		r.noteExternal("route_engine_no_server_for_host", t, "host", key.host,
			"port", key.port, "peer_address", value, "caller_cluster", key.callerCluster)
	case entry.outcome == RouteNoIngress:
		// No cluster had an ingress Service carrying any of the
		// destination IPs at the resolution instant.
		r.noteExternal("route_engine_no_ingress", t, "host", key.host, "port", key.port,
			"ips", key.ips, "peer_address", value, "caller_cluster", key.callerCluster,
			"classify_reason", origReason)
	case entry.outcome == RouteAmbiguousIngress:
		// Ingress-cluster selection: candidates could not be reduced to one cluster
		// (unresolvable tie or disagreeing multi-IP selections).
		r.noteExternal("route_engine_ambiguous_ingress_cluster", t, "host", key.host,
			"port", key.port, "ips", key.ips, "peer_address", value,
			"caller_cluster", key.callerCluster, "classify_reason", origReason)
	case entry.outcome == RouteAmbiguousIngressService:
		// Ingress LB-Service fallback: the Istio pipeline missed at gateway
		// resolution and the destination IPs matched MORE than one ingress LB
		// Service identity in the selected cluster at the instant — degrade rather
		// than guess, mirroring the ambiguous-ingress-cluster spirit.
		r.noteExternal("route_engine_ambiguous_ingress_service", t, "host", key.host,
			"port", key.port, "ips", key.ips, "peer_address", value,
			"caller_cluster", key.callerCluster, "classify_reason", origReason)
	default: // RouteNoGateway / RouteNoRoute
		r.noteExternal("route_engine_miss", t, "host", key.host, "port", key.port,
			"outcome", string(entry.outcome), "peer_address", value,
			"caller_cluster", key.callerCluster, "classify_reason", origReason)
	}
	return nil, true
}
