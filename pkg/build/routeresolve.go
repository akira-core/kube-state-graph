package build

import (
	"context"
	"time"
)

// RouteRequest is one route-resolution question posed to a RouteResolver: which
// Kubernetes Service did the Istio ingress config route (Host, Path, Port) to
// AT the instant At? The ingress cluster is not an input — the resolver
// selects it from the destination IPs, with CallerCluster feeding
// only the family key and the collision tie-break.
//
// It is assembled by the collectRouteQueries prescan in ReadServiceGraph for
// every server="unknown" endpoint that would otherwise fall back to an
// external node.
type RouteRequest struct {
	// CallerCluster is the already-resolved client pod's own cluster. It is
	// used ONLY to derive the cluster-family key and to break candidate ties
	// during ingress-cluster selection — it never scopes a
	// route-store snapshot load by itself.
	CallerCluster string
	// Host is the peer FQDN with any trailing ":<port>" already split off.
	Host string
	// Path is the HTTP path to match. The service-graph metric carries no
	// path dimension, so this is fixed to "/" today.
	Path string
	// Port is the ingress listener port; it selects WHICH RouteConfiguration
	// (http.<port> / https.<port>...) the gateway config is translated to.
	// Derived by the listener-port precedence: peer-address ":<port>" → optional
	// client_server_port / client_net_peer_port label → default 443.
	Port int
	// IPs are the destination IPs from the client_dns_answers dimension.
	// They are REQUIRED: they select the ingress cluster before
	// any snapshot is loaded, and the prescan never emits an IP-less request —
	// an endpoint with no parseable IP falls external without consulting the
	// engine at all.
	IPs []string
	// At is the instant the config is evaluated at: the END of the build's own
	// time window, the same instant the service-graph samples are evaluated at.
	// The resolver consults exactly the resource versions live at At — it never
	// resolves per-version across the window, so exactly one outcome is
	// produced.
	At time.Time
}

// RouteDestination is a resolved route target: the Kubernetes Service an
// Envoy cluster string (outbound|<port>|<subset>|<svc>.<ns>.svc.cluster.local)
// names, in the engine-selected ingress cluster. Cluster, Namespace and
// Service feed the graph — the triple is handed to resolveServiceLevel, the
// same family-wide resolution every other service path uses, anchored on
// Cluster. The ingress ENTRY POINT (the chain's first hop, and the
// LB fallback's destination) instead goes through the locked-cluster variant:
// an ingress address is per-cluster, so a family sibling's same-named Service
// is not behind it. Port and Subset are parsed but unused in v1 (labels
// stay strict typological metadata; a typed attribute would be a separate
// change).
type RouteDestination struct {
	// Cluster is the ingress cluster the engine selected from the destination
	// IPs — the cluster whose Gateway + VirtualService config
	// produced this destination, and the cluster the parse anchors on. It may
	// differ from the caller's cluster.
	Cluster   string
	Namespace string
	Service   string
	Port      uint32
	Subset    string

	// IngressNamespace / IngressService identify the ingress LB Service the
	// destination IPs uniquely mapped to in the selected cluster's snapshot —
	// the entry-point hop in front of the routed backend. Populated on RouteHit
	// when the snapshot pins exactly one identity (same as-of dedup as the LB
	// fallback) and, for uniformity, on RouteIngressLBService (where they equal
	// Namespace/Service). Empty when no unique identity exists — the parse then
	// degrades to the direct caller→backend shape; an ambiguous or absent
	// identity NEVER demotes a hit.
	IngressNamespace string
	IngressService   string
}

// RouteOutcome classifies one ResolveRoute answer. Every non-hit degrades to
// the caller's existing external-node fallback; the outcome only picks WHICH
// diagnostic reason is recorded, so a mis-derived listener port
// (RouteNoListenerOnPort) is distinguishable in the logs from a
// host no gateway serves, a path no route matches, or an ingress-cluster
// selection that found nothing / could not converge.
type RouteOutcome string

const (
	// RouteHit — the config routed (host, path, port) to a Service.
	RouteHit RouteOutcome = "hit"
	// RouteNoGateway — no gateway in the selected ingress cluster is
	// reachable from the supplied destination IPs and serves the host at the
	// request instant.
	RouteNoGateway RouteOutcome = "no_gateway"
	// RouteNoListenerOnPort — a gateway serves the host, but NO server
	// listens on the derived port at all (or the server winning the host
	// there has no HTTP RDS route: TLS passthrough, TCP). The listener-port
	// signature of a mis-guessed port. Mutually exclusive with
	// RouteNoServerForHost, which fires only when servers DO listen on the
	// port.
	RouteNoListenerOnPort RouteOutcome = "no_listener_on_port"
	// RouteNoServerForHost — servers listen on the derived port, but none of
	// their hosts serve the request host (Istio exact/wildcard match). The
	// port guess was right; the listener never served this host. Since istiod
	// builds each vhost from the server-hosts ∩ VS-hosts intersection, such a
	// request can match no vhost either — reported without a translate
	// round-trip, and kept distinct from both RouteNoListenerOnPort (wrong
	// port) and RouteNoRoute (right listener, no matching path).
	RouteNoServerForHost RouteOutcome = "no_server_for_host"
	// RouteNoRoute — the listener exists but no route matched the path (or
	// the matched cluster string was not a parseable in-cluster Service).
	RouteNoRoute RouteOutcome = "no_route"
	// RouteNoIngress — no cluster had an ingress Service carrying any of the
	// destination IPs live at the request instant. Occurs before
	// any snapshot is loaded.
	RouteNoIngress RouteOutcome = "no_ingress"
	// RouteAmbiguousIngress — the ingress-cluster candidates could not be
	// reduced to one cluster by the family-first selection (an unresolvable
	// tie, or multi-IP selections that disagree). Occurs before
	// any snapshot is loaded. Deliberately degrades rather than guessing:
	// never a wrong cluster.
	RouteAmbiguousIngress RouteOutcome = "ambiguous_ingress_cluster"
	// RouteIngressLBService — the Istio pipeline missed, but the destination
	// IPs map to exactly ONE ingress LB Service inside the selected ingress
	// cluster's snapshot (the ingress LB-Service fallback). The
	// destination is that Service — the LB *entry point* (e.g. an nginx ingress
	// controller's Service), NOT a routed backend: host, path, and port play no
	// part. Resolved by the parse exactly like RouteHit.
	RouteIngressLBService RouteOutcome = "ingress_lb_service"
	// RouteAmbiguousIngressService — the Istio pipeline missed and the
	// fallback found MORE than one ingress LB Service identity for the
	// destination IPs live at the request instant within the selected cluster
	// (a same-IP collision, or destination IPs whose owners disagree).
	// Degrades rather than guessing — never a wrong Service.
	RouteAmbiguousIngressService RouteOutcome = "ambiguous_ingress_service"
)

// RouteResolver answers RouteRequests against a versioned Istio-config store.
// A nil RouteResolver means the feature is OFF: the prescan collects nothing
// and the service-graph reader behaves byte-for-byte as it did before route
// resolution existed. This is the default and the regression safety net.
//
// The concrete implementation lives in pkg/route, which pkg/build MUST NOT
// import (dependency hygiene: pkg/route links istio.io/istio,
// clickhouse-go, and envoy protos, and an embedder of pkg/kubegraph must not
// inherit them). Only cmd/kube-state-graph (or an embedder that opts in)
// constructs one and injects it via Options.RouteResolver.
//
// ResolveRoute returns (destination, RouteHit, nil) on a hit; (zero, <miss
// outcome>, nil) when the config yields no destination; and a non-nil error
// only for infrastructure failures (store unreachable, tool failure, timeout).
// Every non-hit — miss or error — degrades to the caller's existing
// external-node fallback; a resolution failure can never fail a build.
type RouteResolver interface {
	ResolveRoute(ctx context.Context, req RouteRequest) (RouteDestination, RouteOutcome, error)
}

// BuildScopedRouteResolver is an OPTIONAL upgrade interface a RouteResolver may
// implement to mint a per-build scope carrying request-invariant memoisation.
// The engine's ingress-cluster probe (store.ClustersWithIngressIP) depends only
// on (ip, at), both constant across one build's keys, yet the base
// resolver re-runs it once per (key, ip) — the same cross-cluster store read
// repeated whenever keys share a destination IP. resolveRouteQueries upgrades
// when this is implemented and drives every ResolveRoute of that build through
// the returned scope, so identical probes collapse to one store read.
//
// The scope lives for exactly ONE build, but within it the prescan resolves
// keys CONCURRENTLY (up to routeResolveConcurrency at once), so the scope MUST
// be safe for concurrent use, exactly like the base resolver, which is shared
// across concurrent builds. Per-build memoisation belongs in the scope because
// that is its natural lifetime; anything the base resolver keeps across builds
// must be bounded.
//
// This is an optional interface (idiomatic Go, cf. http.Flusher) so the base
// RouteResolver contract is unchanged: a resolver that does not implement it
// (including mocks and any embedder's resolver) runs exactly as before.
type BuildScopedRouteResolver interface {
	RouteResolver
	// BuildScoped returns a resolver scoped to a single build. Callers use it
	// for the duration of one build and then discard it.
	BuildScoped() RouteResolver
}

// RouteBatchLimits carries the prescan's own bounds into a batch resolution:
// at most Concurrency requests (or matcher groups) in progress at once, and
// each request's preparation and each group's matcher run bounded by
// PerCallTimeout independently (zero = the batch context only).
type RouteBatchLimits struct {
	Concurrency    int
	PerCallTimeout time.Duration
}

// RouteAnswer is one request's result in a batch: the same (destination,
// outcome, error) triple ResolveRoute returns, under the same contract (an
// error carries no meaningful outcome). Answered is false when the batch
// never reached the request — the batch context ended first — and such a
// request gets no index entry, exactly like a key the per-key loop never
// reached.
type RouteAnswer struct {
	Dest     RouteDestination
	Outcome  RouteOutcome
	Err      error
	Answered bool
}

// BatchRouteResolver is an OPTIONAL upgrade interface a RouteResolver (or the
// scope a BuildScopedRouteResolver mints) may implement to receive a build's
// whole key set at once. The engine in pkg/route uses it to run ONE matcher
// invocation per distinct RouteConfiguration instead of one per key.
// resolveRouteQueries uses it when available and otherwise resolves key by
// key, so a resolver without it — mocks and embedders included — runs exactly
// as before.
//
// ResolveRoutes returns one RouteAnswer per request, in request order. Each
// answer MUST equal what ResolveRoute returns for that request alone, and the
// implementation MUST NOT panic out of goroutines it starts.
type BatchRouteResolver interface {
	RouteResolver
	ResolveRoutes(ctx context.Context, reqs []RouteRequest, limits RouteBatchLimits) []RouteAnswer
}
