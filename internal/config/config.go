package config

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// Config holds the parsed runtime configuration for the kube-state-graph server.
type Config struct {
	PromURL               string
	ListenAddr            string
	BuildTimeout          time.Duration
	APITimeout            time.Duration
	APIKeysFile           string
	APIKeys               string
	APIKeysReloadInterval time.Duration
	LogLevel              string
	// RouteStoreDSN is the ClickHouse DSN of the versioned Istio-config store
	// backing global-FQDN route resolution.
	// Empty (the default) disables the feature entirely: no store is dialed, no
	// RouteResolver is constructed, and the service-graph reader behaves
	// byte-for-byte as it did before route resolution existed.
	RouteStoreDSN string
	// RouterCheckBin is the path to the native Envoy router_check_tool binary
	// the route engine execs for route matching. Verified executable at
	// startup when RouteStoreDSN is set; ignored otherwise.
	RouterCheckBin string
	// RouteResolveTimeout bounds each individual route-engine call made during
	// a build's pre-parse resolution pass — under batched matching, a key's
	// preparation and each router_check_tool run separately. Zero means each
	// call inherits only the build deadline (--build-timeout).
	RouteResolveTimeout time.Duration
	// RouteStoreUniqueRows enables the route store's pruned read mode: the
	// valid_to predicate is pushed back into SQL, so closed versions are
	// skipped server-side. ONLY safe when the exporter writes one physical
	// row per version (closeMode=update, after historical convergence);
	// enabling it against the default rewrite-close exporter resurrects
	// stale open rows — see pkg/route/store's CH doc. Default false.
	RouteStoreUniqueRows bool
	// RouteStoreUsername / RouteStorePassword are optional ClickHouse native
	// auth credentials for the route store. Env-only (KSG_ROUTE_STORE_USERNAME /
	// KSG_ROUTE_STORE_PASSWORD) — deliberately NO CLI flags, since
	// credential-carrying flags leak through process listings and container
	// specs. Both must be set together or both left empty; Validate rejects a
	// half-configured pair. When set, they override any userinfo embedded in
	// RouteStoreDSN at dial time. Rotation requires a restart (no hot reload).
	RouteStoreUsername string
	RouteStorePassword string
	// PromUsername / PromPassword are optional HTTP Basic Auth credentials for
	// the upstream VictoriaMetrics endpoint. Env-only (KSG_PROM_USERNAME /
	// KSG_PROM_PASSWORD) — deliberately NO CLI flags, since credential-carrying
	// flags leak through process listings and container specs. Both must be set
	// together or both left empty; Validate rejects a half-configured pair.
	// Rotation requires a restart (no hot reload).
	PromUsername string
	PromPassword string
	// AZLabel / EnvLabel name the UPSTREAM labels the `az` and `env` request
	// parameters are matched against (KSG_AZ_LABEL / KSG_ENV_LABEL,
	// --az-label / --env-label). The request parameter names themselves are
	// fixed — only the label binding moves, so a deployment whose scrape
	// config stamps e.g. `topology_zone` configures it here rather than
	// asking clients to rename their queries. Validated as PromQL label names
	// and required to differ.
	AZLabel  string
	EnvLabel string
	// AppMetadataMetric names the application-metadata series
	// (--app-metadata-metric / KSG_APP_METADATA_METRIC). Empty disables the
	// feature: no query is issued.
	AppMetadataMetric string
	// AppMetadataLabels is a comma-separated field=label list overriding any
	// subset of the eight default bindings (--app-metadata-labels /
	// KSG_APP_METADATA_LABELS). Empty keeps every default. It is an error
	// without AppMetadataMetric.
	AppMetadataLabels string
	// NetAppVolumeKeyRewrite is the ordered list of `<pattern>=<replacement>`
	// rewrite rules deriving the Harvest match token from a PVC's bound
	// PersistentVolume name (--netapp-volume-key-rewrite, repeatable;
	// KSG_NETAPP_VOLUME_KEY_REWRITE, semicolon-separated). Each entry splits on
	// its FIRST `=`; a pattern needing a literal `=` writes `\x3d`. Nil (the
	// default) adopts build.DefaultVolumeKeyRules — replace `-` with `_`, the
	// transformation a CSI provisioner performs to make a `pvc-<uuid>` PV name
	// a legal ONTAP volume name. An explicitly empty value is an identity
	// rewrite.
	NetAppVolumeKeyRewrite []string
	// NetAppQoSScopeBatchBytes bounds every data-derived alternation one query
	// carries — the scoped QoS workload read's `volume` and the storage
	// build's `pod`, `node` and controller-name (ReplicaSet / Job /
	// Deployment / StatefulSet / DaemonSet / CronJob) scopes
	// (--netapp-qos-scope-batch-bytes / KSG_NETAPP_QOS_SCOPE_BATCH_BYTES) — so
	// a large estate is split across several queries instead of exceeding the
	// upstream's query-length limit. Independently of it, a literal alternation
	// never carries more than promql.MaxAlternationValues values.
	NetAppQoSScopeBatchBytes int
	// BackendsFile is the path to the mounted routing table declaring the
	// upstream backends queries are dispatched across (--backends-file /
	// KSG_BACKENDS_FILE). Empty (the default) synthesises a single implicit
	// backend addressed at PromURL, serving every family with no zones, so a
	// deployment that configures nothing new behaves exactly as it did before
	// backend routing existed.
	//
	// When set, it takes precedence over PromURL, which is then ignored.
	BackendsFile string
	// BackendsReloadInterval is how often the routing table file is re-read.
	// Zero disables reloading: the table read at startup serves for the
	// process lifetime. Mirrors APIKeysReloadInterval, the existing
	// mounted-file hot-reload precedent.
	BackendsReloadInterval time.Duration
	// UpstreamMaxConcurrency bounds the upstream queries in flight to each
	// backend store, process-wide (--upstream-max-concurrency /
	// KSG_UPSTREAM_MAX_CONCURRENCY). A query finding its store saturated
	// waits for a slot until its build deadline. 0 disables the bound.
	UpstreamMaxConcurrency int
	// UpstreamMaxResponseBytes bounds every upstream response body
	// (--upstream-max-response-bytes / KSG_UPSTREAM_MAX_RESPONSE_BYTES). A
	// larger answer fails its query like any upstream error. 0 disables the
	// bound.
	UpstreamMaxResponseBytes int64
	// QueryCacheMaxSeries is the upstream query-result cache's total
	// resident-series budget (--query-cache-max-series /
	// KSG_QUERY_CACHE_MAX_SERIES). 0 disables the cache.
	QueryCacheMaxSeries int
	// QueryCacheTTL is how long a cached upstream result may be served
	// (--query-cache-ttl / KSG_QUERY_CACHE_TTL).
	QueryCacheTTL time.Duration
	// EndAlign is the grid a graph request's end is floored to, start shifted
	// by the same amount (--end-align / KSG_END_ALIGN). 0 passes start/end
	// through verbatim.
	EndAlign time.Duration
	// APIKeysFromFlag is derived, not configured: Parse sets it when
	// --api-keys appeared on the command line (KSG_API_KEYS leaves it false).
	// Keys passed that way are visible in the process listing, so the server
	// warns at startup. It carries no key value.
	APIKeysFromFlag bool
	// MaxInflightBuilds bounds the /v1/* requests admitted at once
	// (--max-inflight-builds / KSG_MAX_INFLIGHT_BUILDS). A request arriving at
	// the bound is answered 503 overloaded immediately. 0 disables the bound.
	MaxInflightBuilds int
	// MaxWindow caps a graph request's caller-supplied end - start
	// (--max-window / KSG_MAX_WINDOW); a longer window is 400 invalid_range.
	// 0 (the default) applies no cap.
	MaxWindow time.Duration
}

// DefaultMaxInflightBuilds is the default admission bound. It matches
// promql.DefaultMaxConcurrency, so a replica holds no more graphs in memory
// than it can have upstream queries in flight to one store.
const DefaultMaxInflightBuilds = 32

// LookupEnvFunc matches os.LookupEnv signature so tests can inject env values.
type LookupEnvFunc func(string) (string, bool)

// Defaults returns a Config populated with the documented v1 defaults.
func Defaults() Config {
	return Config{
		PromURL:               "http://localhost:8428",
		ListenAddr:            ":8080",
		BuildTimeout:          15 * time.Second,
		APITimeout:            5 * time.Second,
		APIKeysFile:           "",
		APIKeys:               "",
		APIKeysReloadInterval: 30 * time.Second,
		LogLevel:              "info",
		RouteStoreDSN:         "",
		RouterCheckBin:        "/usr/local/bin/router_check_tool",
		RouteResolveTimeout:   5 * time.Second,
		RouteStoreUniqueRows:  false,
		RouteStoreUsername:    "",
		RouteStorePassword:    "",
		PromUsername:          "",
		PromPassword:          "",
		AZLabel:               promql.DefaultAZLabel,
		EnvLabel:              promql.DefaultEnvLabel,
		// Nil, not an empty slice: nil means "the operator configured none"
		// and adopts build.DefaultVolumeKeyRules, while an explicitly empty
		// list is an identity rewrite.
		NetAppVolumeKeyRewrite:   nil,
		NetAppQoSScopeBatchBytes: build.DefaultQoSScopeBatchBytes,
		BackendsFile:             "",
		// Matches APIKeysReloadInterval: the same mounted-file cadence, so an
		// operator reasons about one reload period, not two.
		BackendsReloadInterval: 30 * time.Second,
		// The library's exported defaults, so the server and an embedder that
		// writes no option run with identical limits.
		UpstreamMaxConcurrency:   promql.DefaultMaxConcurrency,
		UpstreamMaxResponseBytes: promql.DefaultMaxResponseBytes,
		QueryCacheMaxSeries:      promql.DefaultQueryCacheMaxSeries,
		QueryCacheTTL:            promql.DefaultQueryCacheTTL,
		EndAlign:                 kubegraph.DefaultEndAlign,
		MaxInflightBuilds:        DefaultMaxInflightBuilds,
		MaxWindow:                0,
	}
}

// Parse parses CLI args + env vars into a Config and validates it.
// Env vars override defaults; flags override env vars.
func Parse(args []string, lookup LookupEnvFunc) (Config, error) {
	cfg := Defaults()
	if err := applyEnv(&cfg, lookup); err != nil {
		return Config{}, err
	}

	fs := flag.NewFlagSet("kube-state-graph", flag.ContinueOnError)
	fs.StringVar(&cfg.PromURL, "prom-url", cfg.PromURL, "VictoriaMetrics Prometheus-compatible URL.")
	fs.StringVar(&cfg.ListenAddr, "listen-addr", cfg.ListenAddr, "HTTP listen address.")
	fs.DurationVar(&cfg.BuildTimeout, "build-timeout", cfg.BuildTimeout, "Per-build context timeout for /v1/graph.")
	fs.DurationVar(&cfg.APITimeout, "api-timeout", cfg.APITimeout, "Per-request context timeout for upstream calls outside a graph build (/readyz probe, outside-retention probe).")
	fs.StringVar(&cfg.APIKeysFile, "api-keys-file", cfg.APIKeysFile, "Path to a file holding accepted API keys (one per line, # comments allowed). Reloaded periodically. Takes precedence over --api-keys.")
	fs.StringVar(&cfg.APIKeys, "api-keys", cfg.APIKeys, "Comma-separated list of accepted API keys. Used when --api-keys-file is unset.")
	fs.DurationVar(&cfg.APIKeysReloadInterval, "api-keys-reload-interval", cfg.APIKeysReloadInterval, "How often to re-read --api-keys-file. Set to 0 to disable hot reload.")
	fs.StringVar(&cfg.LogLevel, "log-level", cfg.LogLevel, "Log level: debug, info, warn, error.")
	fs.StringVar(&cfg.BackendsFile, "backends-file", cfg.BackendsFile, "Path to the routing table (YAML or JSON) declaring the upstream backends queries are dispatched across. Unset uses a single implicit backend at --prom-url.")
	fs.DurationVar(&cfg.BackendsReloadInterval, "backends-reload-interval", cfg.BackendsReloadInterval, "How often to re-read --backends-file. Set to 0 to disable hot reload.")
	fs.StringVar(&cfg.AZLabel, "az-label", cfg.AZLabel, "Upstream label the ?az= request parameter is matched against on every topology query.")
	fs.StringVar(&cfg.EnvLabel, "env-label", cfg.EnvLabel, "Upstream label the ?env= request parameter is matched against on every topology query.")
	fs.StringVar(&cfg.AppMetadataMetric, "app-metadata-metric", cfg.AppMetadataMetric, "Per-pod application-metadata metric. Empty disables the feature.")
	fs.StringVar(&cfg.AppMetadataLabels, "app-metadata-labels", cfg.AppMetadataLabels, "Comma-separated field=label overrides for the application-metadata metric. Fields: app, user, ns_owner, namespace, deploy_time, ns_group, ns_group_owner, ns_alias. Omitted fields keep their defaults.")
	fs.Var(&volumeKeyRewriteFlag{dst: &cfg.NetAppVolumeKeyRewrite}, "netapp-volume-key-rewrite", "Ordered `<regex>=<replacement>` rule deriving the Harvest match token from a PVC's bound PV name. Repeat for several rules, applied in order. Unset uses `-=_`. Splits on the first `=`; write \\x3d for a literal one.")
	fs.IntVar(&cfg.NetAppQoSScopeBatchBytes, "netapp-qos-scope-batch-bytes", cfg.NetAppQoSScopeBatchBytes, "Byte budget for one data-derived alternation: a scoped QoS query's `volume`, a storage-graph pod/node/controller-name read's scope, an application recovery's tracking-id or owner-name alternation, or a storage-rooted volume_labels read's aggregate / cluster / token set. A larger set is split across several queries; a literal alternation is also split at 100 values, independently of this budget.")
	fs.IntVar(&cfg.UpstreamMaxConcurrency, "upstream-max-concurrency", cfg.UpstreamMaxConcurrency, "Maximum upstream queries in flight to each backend store, shared by every request. Excess queries wait until their build deadline. 0 disables the bound.")
	fs.Int64Var(&cfg.UpstreamMaxResponseBytes, "upstream-max-response-bytes", cfg.UpstreamMaxResponseBytes, "Maximum size of one upstream response body; a larger answer fails its query like any upstream error. 0 disables the bound.")
	fs.IntVar(&cfg.QueryCacheMaxSeries, "query-cache-max-series", cfg.QueryCacheMaxSeries, "Total series the in-process upstream query-result cache may hold (least-recently-used eviction). 0 disables the cache.")
	fs.DurationVar(&cfg.QueryCacheTTL, "query-cache-ttl", cfg.QueryCacheTTL, "How long a cached upstream query result may be served.")
	fs.DurationVar(&cfg.EndAlign, "end-align", cfg.EndAlign, "Grid a graph request's end is floored to (start shifted by the same amount, window length kept), so requests within one step share cached upstream results. 0 passes start/end through verbatim.")
	fs.IntVar(&cfg.MaxInflightBuilds, "max-inflight-builds", cfg.MaxInflightBuilds, "Maximum /v1/* graph requests admitted at once per replica. A request past the bound is answered 503 (reason overloaded, Retry-After: 1) immediately. 0 disables the bound.")
	fs.DurationVar(&cfg.MaxWindow, "max-window", cfg.MaxWindow, "Longest graph request window (end - start) accepted; a longer one is 400 invalid_range. 0 applies no cap.")
	fs.StringVar(&cfg.RouteStoreDSN, "route-store-dsn", cfg.RouteStoreDSN, "ClickHouse DSN of the versioned Istio-config store for global-FQDN route resolution (e.g. clickhouse://host:9000/routing). Prefer KSG_ROUTE_STORE_USERNAME / KSG_ROUTE_STORE_PASSWORD for credentials. Empty (default) disables route resolution entirely.")
	fs.StringVar(&cfg.RouterCheckBin, "router-check-bin", cfg.RouterCheckBin, "Path to the native Envoy router_check_tool binary used by route resolution. Only consulted when --route-store-dsn is set.")
	fs.DurationVar(&cfg.RouteResolveTimeout, "route-resolve-timeout", cfg.RouteResolveTimeout, "Timeout for each route-engine call during a build: a key's preparation, and each batched router_check_tool run. 0 inherits the build deadline only.")
	fs.BoolVar(&cfg.RouteStoreUniqueRows, "route-store-unique-rows", cfg.RouteStoreUniqueRows, "Enable the route store's pruned read mode (server-side valid_to filtering). ONLY when the exporter guarantees one physical row per version (closeMode=update); never against the default rewrite-close exporter.")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	// Visit walks only the flags actually set on the command line, so this
	// answers every spelling (-api-keys, --api-keys=…, --api-keys …) without
	// re-parsing argv.
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "api-keys" {
			cfg.APIKeysFromFlag = true
		}
	})
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func applyEnv(cfg *Config, lookup LookupEnvFunc) error {
	getStr := func(env string, dst *string) {
		if v, ok := lookup(env); ok {
			*dst = v
		}
	}
	// getDur surfaces a parse error instead of silently keeping the default, so
	// a misconfigured duration env (e.g. KSG_BUILD_TIMEOUT=15 with no unit)
	// fails loudly at startup — parity with the flag path (flag.DurationVar).
	getDur := func(env string, dst *time.Duration) error {
		if v, ok := lookup(env); ok {
			d, err := time.ParseDuration(v)
			if err != nil {
				return fmt.Errorf("invalid %s=%q: must be a Go duration such as 15s or 2m", env, v)
			}
			*dst = d
		}
		return nil
	}
	// getInt mirrors getDur: a non-numeric value fails at startup rather than
	// silently keeping the default.
	getInt := func(env string, dst *int) error {
		if v, ok := lookup(env); ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				return fmt.Errorf("invalid %s=%q: must be an integer", env, v)
			}
			*dst = n
		}
		return nil
	}

	getInt64 := func(env string, dst *int64) error {
		if v, ok := lookup(env); ok {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return fmt.Errorf("invalid %s=%q: must be an integer", env, v)
			}
			*dst = n
		}
		return nil
	}

	getStr("KSG_PROM_URL", &cfg.PromURL)
	// Env-only by design — no matching flags are registered in Parse.
	getStr("KSG_PROM_USERNAME", &cfg.PromUsername)
	getStr("KSG_PROM_PASSWORD", &cfg.PromPassword)
	getStr("KSG_LISTEN_ADDR", &cfg.ListenAddr)
	if err := getDur("KSG_BUILD_TIMEOUT", &cfg.BuildTimeout); err != nil {
		return err
	}
	if err := getDur("KSG_API_TIMEOUT", &cfg.APITimeout); err != nil {
		return err
	}
	getStr("KSG_API_KEYS_FILE", &cfg.APIKeysFile)
	getStr("KSG_API_KEYS", &cfg.APIKeys)
	if err := getDur("KSG_API_KEYS_RELOAD_INTERVAL", &cfg.APIKeysReloadInterval); err != nil {
		return err
	}
	getStr("KSG_BACKENDS_FILE", &cfg.BackendsFile)
	if err := getDur("KSG_BACKENDS_RELOAD_INTERVAL", &cfg.BackendsReloadInterval); err != nil {
		return err
	}
	getStr("KSG_LOG_LEVEL", &cfg.LogLevel)
	getStr("KSG_AZ_LABEL", &cfg.AZLabel)
	getStr("KSG_ENV_LABEL", &cfg.EnvLabel)
	getStr("KSG_APP_METADATA_METRIC", &cfg.AppMetadataMetric)
	getStr("KSG_APP_METADATA_LABELS", &cfg.AppMetadataLabels)
	// Semicolon-separated, not comma-separated: a regular expression may
	// legitimately contain a comma (`a{2,3}`) but a semicolon is far rarer, and
	// the flag form exists for anything the separator cannot express.
	if v, ok := lookup("KSG_NETAPP_VOLUME_KEY_REWRITE"); ok {
		cfg.NetAppVolumeKeyRewrite = splitAndTrimOn(v, ";")
	}
	if err := getInt("KSG_NETAPP_QOS_SCOPE_BATCH_BYTES", &cfg.NetAppQoSScopeBatchBytes); err != nil {
		return err
	}
	if err := getInt("KSG_UPSTREAM_MAX_CONCURRENCY", &cfg.UpstreamMaxConcurrency); err != nil {
		return err
	}
	if err := getInt64("KSG_UPSTREAM_MAX_RESPONSE_BYTES", &cfg.UpstreamMaxResponseBytes); err != nil {
		return err
	}
	if err := getInt("KSG_QUERY_CACHE_MAX_SERIES", &cfg.QueryCacheMaxSeries); err != nil {
		return err
	}
	if err := getDur("KSG_QUERY_CACHE_TTL", &cfg.QueryCacheTTL); err != nil {
		return err
	}
	if err := getDur("KSG_END_ALIGN", &cfg.EndAlign); err != nil {
		return err
	}
	if err := getInt("KSG_MAX_INFLIGHT_BUILDS", &cfg.MaxInflightBuilds); err != nil {
		return err
	}
	if err := getDur("KSG_MAX_WINDOW", &cfg.MaxWindow); err != nil {
		return err
	}
	getStr("KSG_ROUTE_STORE_DSN", &cfg.RouteStoreDSN)
	// Env-only by design — no matching flags are registered in Parse
	// (same rationale as KSG_PROM_USERNAME / KSG_PROM_PASSWORD).
	getStr("KSG_ROUTE_STORE_USERNAME", &cfg.RouteStoreUsername)
	getStr("KSG_ROUTE_STORE_PASSWORD", &cfg.RouteStorePassword)
	getStr("KSG_ROUTER_CHECK_BIN", &cfg.RouterCheckBin)
	if err := getDur("KSG_ROUTE_RESOLVE_TIMEOUT", &cfg.RouteResolveTimeout); err != nil {
		return err
	}
	if v, ok := lookup("KSG_ROUTE_STORE_UNIQUE_ROWS"); ok {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid KSG_ROUTE_STORE_UNIQUE_ROWS=%q: must be a boolean", v)
		}
		cfg.RouteStoreUniqueRows = b
	}
	return nil
}

// Validate checks Config invariants.
func (c Config) Validate() error {
	if c.PromURL == "" {
		return errors.New("prom-url is required")
	}
	u, err := url.Parse(c.PromURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		// RedactURL, never %q of the raw value: a URL carrying userinfo would
		// otherwise put its password in the fatal startup error.
		return fmt.Errorf("prom-url is not a valid URL: %s", RedactURL(c.PromURL))
	}
	// Upstream basic-auth credentials must be configured as a pair. The error
	// names the env vars only — never echo the configured values.
	if (c.PromUsername == "") != (c.PromPassword == "") {
		return errors.New("KSG_PROM_USERNAME and KSG_PROM_PASSWORD must be set together (or both left unset)")
	}
	// RFC 7617 forbids ':' in basic-auth user-ids: SetBasicAuth encodes
	// user+":"+pass, so a colon silently shifts everything after it into the
	// password and every upstream request 401s with no client-visible hint
	// (the raw 401 detail is redacted to server logs). Fail fast at startup.
	if strings.Contains(c.PromUsername, ":") {
		return errors.New("KSG_PROM_USERNAME must not contain ':' (RFC 7617 basic-auth user-id)")
	}
	if c.ListenAddr == "" {
		return errors.New("listen-addr is required")
	}
	if c.BuildTimeout <= 0 {
		return errors.New("build-timeout must be positive")
	}
	if c.UpstreamMaxConcurrency < 0 {
		return errors.New("upstream-max-concurrency must not be negative (0 disables the bound)")
	}
	if c.UpstreamMaxResponseBytes < 0 {
		return errors.New("upstream-max-response-bytes must not be negative (0 disables the bound)")
	}
	if c.QueryCacheMaxSeries < 0 {
		return errors.New("query-cache-max-series must not be negative (0 disables the cache)")
	}
	if c.QueryCacheMaxSeries > 0 && c.QueryCacheTTL <= 0 {
		return errors.New("query-cache-ttl must be positive when the query cache is enabled")
	}
	if c.EndAlign < 0 {
		return errors.New("end-align must not be negative (0 disables alignment)")
	}
	if c.APITimeout <= 0 {
		return errors.New("api-timeout must be positive")
	}
	if c.MaxInflightBuilds < 0 {
		return errors.New("max-inflight-builds must not be negative (0 disables the bound)")
	}
	if c.MaxWindow < 0 {
		return errors.New("max-window must not be negative (0 applies no cap)")
	}
	if c.APIKeysReloadInterval < 0 {
		return errors.New("api-keys-reload-interval must be >= 0 (0 disables hot reload)")
	}
	if c.BackendsReloadInterval < 0 {
		return errors.New("backends-reload-interval must be >= 0 (0 disables hot reload)")
	}
	switch strings.ToLower(c.LogLevel) {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("invalid log-level: %q", c.LogLevel)
	}
	// Route-store credentials must be configured as a pair. The error names
	// the env vars only — never echo the configured values.
	if (c.RouteStoreUsername == "") != (c.RouteStorePassword == "") {
		return errors.New("KSG_ROUTE_STORE_USERNAME and KSG_ROUTE_STORE_PASSWORD must be set together (or both left unset)")
	}
	// Route-resolution knobs are only meaningful with a store DSN; the binary
	// path itself is verified executable at startup (matchcheck.NewRunner), not
	// here — Validate stays filesystem-free.
	if c.RouteStoreDSN != "" && c.RouterCheckBin == "" {
		return errors.New("router-check-bin is required when route-store-dsn is set")
	}
	if c.RouteResolveTimeout < 0 {
		return errors.New("route-resolve-timeout must be >= 0 (0 inherits the build deadline)")
	}
	// The az / env label keys are rendered verbatim into every topology query,
	// so an invalid key would produce a PromQL parse error on every request
	// instead of a startup failure. Reject it here, naming the setting.
	if !labelNameRE.MatchString(c.AZLabel) {
		return fmt.Errorf("az-label (KSG_AZ_LABEL) is not a valid PromQL label name: %q", c.AZLabel)
	}
	if !labelNameRE.MatchString(c.EnvLabel) {
		return fmt.Errorf("env-label (KSG_ENV_LABEL) is not a valid PromQL label name: %q", c.EnvLabel)
	}
	if c.AZLabel == c.EnvLabel {
		return fmt.Errorf("az-label and env-label must differ (both %q): one matcher would overwrite the other", c.AZLabel)
	}
	// The derivation decides which FlexVol every claim joins, so an
	// uncompilable pattern fails HERE rather than resolving a different estate
	// than the operator declared. Compiling it also proves the value handed to
	// build.Options is usable.
	if _, err := c.VolumeKeyRewriter(); err != nil {
		return fmt.Errorf("netapp volume key derivation is invalid: %w", err)
	}
	if c.NetAppQoSScopeBatchBytes <= 0 {
		return fmt.Errorf(
			"netapp-qos-scope-batch-bytes (KSG_NETAPP_QOS_SCOPE_BATCH_BYTES) must be > 0, got %d",
			c.NetAppQoSScopeBatchBytes)
	}
	if _, err := c.AppMetadata(); err != nil {
		return err
	}
	return nil
}

// labelNameRE is the PromQL label-name grammar.
var labelNameRE = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// appMetadataDefaults are the eight field=label bindings an operator keeps
// by omitting them from --app-metadata-labels, in the order a label collision
// names the earlier field first.
var appMetadataDefaults = []struct{ field, label string }{
	{"app", promql.DefaultAppMetadataAppLabel},
	{"user", promql.DefaultAppMetadataUserLabel},
	{"ns_owner", promql.DefaultAppMetadataNSOwnerLabel},
	{"namespace", promql.DefaultAppMetadataNamespaceLabel},
	{"deploy_time", promql.DefaultAppMetadataDeployTimeLabel},
	{"ns_group", promql.DefaultAppMetadataNSGroupLabel},
	{"ns_group_owner", promql.DefaultAppMetadataNSGroupOwnerLabel},
	{"ns_alias", promql.DefaultAppMetadataNSAliasLabel},
}

// appMetadataRemovedFields are logical fields that no longer exist. Naming one
// in --app-metadata-labels is a startup error that says so, distinct from the
// unknown-field error. The set lives here, not in pkg/promql: an embedder
// never parses these flags.
var appMetadataRemovedFields = map[string]struct{}{
	"pod": {},
}

// AppMetadata resolves the application-metadata source. A nil source with a
// nil error means the feature is off. Parsing lives here: an embedder
// constructs promql.AppMetadataSource directly and never reads these flags.
func (c Config) AppMetadata() (*promql.AppMetadataSource, error) {
	if c.AppMetadataMetric == "" {
		if strings.TrimSpace(c.AppMetadataLabels) != "" {
			return nil, errors.New("app-metadata-labels (KSG_APP_METADATA_LABELS) requires app-metadata-metric (KSG_APP_METADATA_METRIC)")
		}
		return nil, nil
	}
	labels := make(map[string]string, len(appMetadataDefaults))
	for _, d := range appMetadataDefaults {
		labels[d.field] = d.label
	}
	if strings.TrimSpace(c.AppMetadataLabels) != "" {
		seen := make(map[string]struct{}, len(appMetadataDefaults))
		for _, part := range strings.Split(c.AppMetadataLabels, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				return nil, errors.New("app-metadata-labels: empty entry")
			}
			field, label, ok := strings.Cut(part, "=")
			field = strings.TrimSpace(field)
			label = strings.TrimSpace(label)
			if !ok || field == "" {
				return nil, fmt.Errorf("app-metadata-labels: entry %q has no field=label separator", part)
			}
			if _, removed := appMetadataRemovedFields[field]; removed {
				return nil, fmt.Errorf("app-metadata-labels: field %q was removed", field)
			}
			if _, known := labels[field]; !known {
				return nil, fmt.Errorf("app-metadata-labels: unknown field %q", field)
			}
			if _, dup := seen[field]; dup {
				return nil, fmt.Errorf("app-metadata-labels: field %q is repeated", field)
			}
			seen[field] = struct{}{}
			labels[field] = label
		}
	}
	for _, d := range appMetadataDefaults {
		if labels[d.field] == "" {
			return nil, fmt.Errorf("app-metadata-labels: field %q has an empty label", d.field)
		}
	}
	src := &promql.AppMetadataSource{
		Metric:       c.AppMetadataMetric,
		App:          labels["app"],
		User:         labels["user"],
		NSOwner:      labels["ns_owner"],
		Namespace:    labels["namespace"],
		DeployTime:   labels["deploy_time"],
		NSGroup:      labels["ns_group"],
		NSGroupOwner: labels["ns_group_owner"],
		NSAlias:      labels["ns_alias"],
	}
	if err := src.Validate(promql.LabelKeys{AZ: c.AZLabel, Env: c.EnvLabel}); err != nil {
		return nil, fmt.Errorf("app-metadata (KSG_APP_METADATA_METRIC / KSG_APP_METADATA_LABELS): %w", err)
	}
	return src, nil
}

// volumeKeyRewriteFlag collects repeated --netapp-volume-key-rewrite values in
// declaration order. The FIRST occurrence discards the default (nil) rather
// than appending to it, so a deployment that configures any rule configures the
// whole ordered list — a half-inherited default would apply a rewrite the
// operator never wrote.
type volumeKeyRewriteFlag struct {
	dst  *[]string
	seen bool
}

func (f *volumeKeyRewriteFlag) String() string {
	if f == nil || f.dst == nil {
		return ""
	}
	return strings.Join(*f.dst, ";")
}

func (f *volumeKeyRewriteFlag) Set(v string) error {
	if !f.seen {
		// Discard whatever the default or the environment supplied: the first
		// flag occurrence starts the list. Appending instead would apply an
		// inherited rule the operator never wrote, in a position they never
		// chose — and order is load-bearing here.
		*f.dst = nil
		f.seen = true
	}
	*f.dst = append(*f.dst, v)
	return nil
}

// ParseVolumeKeyRules turns the configured `<pattern>=<replacement>` entries
// into build rules. Splitting on the FIRST `=` keeps a replacement free to
// contain one; a PATTERN needing a literal `=` writes the escape `\x3d`, which
// Go's regexp accepts.
//
// A nil input stays nil — "the operator configured none", which
// build.NewVolumeKeyRewriter resolves to the defaults. A non-nil empty input
// stays a non-nil empty slice: an explicit identity rewrite.
func ParseVolumeKeyRules(entries []string) ([]build.VolumeKeyRule, error) {
	if entries == nil {
		return nil, nil
	}
	out := make([]build.VolumeKeyRule, 0, len(entries))
	for i, e := range entries {
		pattern, replacement, ok := strings.Cut(e, "=")
		if !ok {
			return nil, fmt.Errorf(
				"netapp-volume-key-rewrite rule %d (%q) has no %q separator: write <regex>=<replacement>",
				i+1, e, "=")
		}
		if pattern == "" {
			return nil, fmt.Errorf(
				"netapp-volume-key-rewrite rule %d (%q) has an empty pattern", i+1, e)
		}
		out = append(out, build.VolumeKeyRule{Pattern: pattern, Replacement: replacement})
	}
	return out, nil
}

// VolumeKeyRewriter compiles the configured derivation. Callers construct it
// once at startup and hand the result to build.Options, so an invalid pattern is
// a startup failure rather than a per-build one.
func (c Config) VolumeKeyRewriter() (*build.VolumeKeyRewriter, error) {
	rules, err := ParseVolumeKeyRules(c.NetAppVolumeKeyRewrite)
	if err != nil {
		return nil, err
	}
	return build.NewVolumeKeyRewriter(rules)
}

func splitAndTrimOn(v, sep string) []string {
	out := make([]string, 0, strings.Count(v, sep)+1)
	for p := range strings.SplitSeq(v, sep) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func splitAndTrim(v string) []string {
	if v == "" {
		return nil
	}
	return splitAndTrimOn(v, ",")
}
