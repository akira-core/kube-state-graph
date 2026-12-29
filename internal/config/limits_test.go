package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/kubegraph"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// The server's defaults ARE the library's exported defaults, so an embedder
// writing no option runs with exactly what the server runs with.
func TestDefaults_LimitCacheAlignMatchLibrary(t *testing.T) {
	cfg, err := Parse(nil, noEnv())
	require.NoError(t, err)
	assert.Equal(t, promql.DefaultMaxConcurrency, cfg.UpstreamMaxConcurrency)
	assert.Equal(t, promql.DefaultMaxRetries, cfg.UpstreamMaxRetries)
	assert.Equal(t, promql.DefaultQueryCacheMaxSeries, cfg.QueryCacheMaxSeries)
	assert.Equal(t, promql.DefaultQueryCacheTTL, cfg.QueryCacheTTL)
	assert.Equal(t, kubegraph.DefaultEndAlign, cfg.EndAlign)
	assert.Equal(t, promql.DefaultMaxResponseBytes, cfg.UpstreamMaxResponseBytes)
}

func TestParse_LimitCacheAlignFlagsOverrideEnv(t *testing.T) {
	env := map[string]string{
		"KSG_UPSTREAM_MAX_CONCURRENCY":    "8",
		"KSG_UPSTREAM_MAX_RETRIES":        "5",
		"KSG_QUERY_CACHE_MAX_SERIES":      "500",
		"KSG_QUERY_CACHE_TTL":             "10s",
		"KSG_END_ALIGN":                   "15s",
		"KSG_UPSTREAM_MAX_RESPONSE_BYTES": "1048576",
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }

	cfg, err := Parse(nil, lookup)
	require.NoError(t, err)
	assert.Equal(t, 8, cfg.UpstreamMaxConcurrency)
	assert.Equal(t, 5, cfg.UpstreamMaxRetries)
	assert.Equal(t, 500, cfg.QueryCacheMaxSeries)
	assert.Equal(t, 10*time.Second, cfg.QueryCacheTTL)
	assert.Equal(t, 15*time.Second, cfg.EndAlign)
	assert.EqualValues(t, 1<<20, cfg.UpstreamMaxResponseBytes)

	cfg, err = Parse([]string{
		"--upstream-max-concurrency=0", "--query-cache-max-series=0", "--end-align=0",
		"--upstream-max-response-bytes=0", "--upstream-max-retries=0",
	}, lookup)
	require.NoError(t, err)
	assert.Zero(t, cfg.UpstreamMaxConcurrency)
	assert.Zero(t, cfg.QueryCacheMaxSeries)
	assert.Zero(t, cfg.EndAlign)
	assert.Zero(t, cfg.UpstreamMaxResponseBytes, "0 disables the response bound")
	assert.Zero(t, cfg.UpstreamMaxRetries, "0 disables the retries")
}

func TestValidate_LimitCacheAlignRejections(t *testing.T) {
	cases := map[string]func(*Config){
		"negative concurrency":    func(c *Config) { c.UpstreamMaxConcurrency = -1 },
		"negative retries":        func(c *Config) { c.UpstreamMaxRetries = -1 },
		"negative cache budget":   func(c *Config) { c.QueryCacheMaxSeries = -1 },
		"zero ttl with cache on":  func(c *Config) { c.QueryCacheTTL = 0 },
		"negative ttl with cache": func(c *Config) { c.QueryCacheTTL = -time.Second },
		"negative end alignment":  func(c *Config) { c.EndAlign = -time.Second },
		"negative response bound": func(c *Config) { c.UpstreamMaxResponseBytes = -1 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := Defaults()
			mutate(&cfg)
			assert.Error(t, cfg.Validate())
		})
	}

	cfg := Defaults()
	cfg.QueryCacheMaxSeries = 0
	cfg.QueryCacheTTL = 0
	assert.NoError(t, cfg.Validate(), "TTL is irrelevant once the cache is off")
}

func TestParse_RejectsInvalidLimitEnv(t *testing.T) {
	for env, val := range map[string]string{
		"KSG_UPSTREAM_MAX_CONCURRENCY":    "lots",
		"KSG_UPSTREAM_MAX_RETRIES":        "two",
		"KSG_QUERY_CACHE_MAX_SERIES":      "1e5",
		"KSG_QUERY_CACHE_TTL":             "60",
		"KSG_END_ALIGN":                   "30",
		"KSG_UPSTREAM_MAX_RESPONSE_BYTES": "512MiB",
	} {
		t.Run(env, func(t *testing.T) {
			_, err := Parse(nil, func(k string) (string, bool) {
				if k == env {
					return val, true
				}
				return "", false
			})
			assert.Error(t, err)
		})
	}
}
