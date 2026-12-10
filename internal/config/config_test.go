package config

import (
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akira-core/kube-state-graph/pkg/build"
	"github.com/akira-core/kube-state-graph/pkg/promql"
)

func TestParse_DefaultsValid(t *testing.T) {
	cfg, err := Parse(nil, func(string) (string, bool) { return "", false })
	require.NoError(t, err, "defaults rejected")
	assert.NotZero(t, cfg.BuildTimeout, "expected non-zero BuildTimeout default")
	assert.NotZero(t, cfg.APITimeout, "expected non-zero APITimeout default")
}

func TestParse_FlagsOverrideEnv(t *testing.T) {
	env := map[string]string{
		"KSG_PROM_URL":      "http://env:9090",
		"KSG_LISTEN_ADDR":   ":1111",
		"KSG_BUILD_TIMEOUT": "5s",
		"KSG_API_TIMEOUT":   "2s",
	}
	cfg, err := Parse(
		[]string{"--listen-addr=:2222", "--api-timeout=3s"},
		func(k string) (string, bool) { v, ok := env[k]; return v, ok },
	)
	require.NoError(t, err)
	assert.Equal(t, "http://env:9090", cfg.PromURL, "env not honoured")
	assert.Equal(t, ":2222", cfg.ListenAddr, "flag did not override env")
	assert.Equal(t, 3*time.Second, cfg.APITimeout, "flag did not override env for api-timeout")
	assert.Equal(t, 5*time.Second, cfg.BuildTimeout, "build-timeout env not honoured")
}

func TestValidate_RejectsZeroAPITimeout(t *testing.T) {
	cfg := Defaults()
	cfg.APITimeout = 0
	assert.Error(t, cfg.Validate(), "expected error for zero api-timeout")
}

// F22: a negative reload interval silently disabled hot reload; it must now be
// rejected (0 stays the documented disable sentinel).
func TestValidate_RejectsNegativeReloadInterval(t *testing.T) {
	cfg := Defaults()
	cfg.APIKeysReloadInterval = -time.Second
	require.Error(t, cfg.Validate(), "expected error for negative api-keys-reload-interval")

	cfg.APIKeysReloadInterval = 0
	assert.NoError(t, cfg.Validate(), "zero must remain valid (disables hot reload)")
}

// F4: an invalid duration env var must fail loudly instead of silently keeping
// the default — parity with the flag path.
func TestParse_RejectsInvalidDurationEnv(t *testing.T) {
	for _, env := range []string{"KSG_BUILD_TIMEOUT", "KSG_API_TIMEOUT", "KSG_API_KEYS_RELOAD_INTERVAL"} {
		t.Run(env, func(t *testing.T) {
			_, err := Parse(nil, func(k string) (string, bool) {
				if k == env {
					return "15", true // missing unit → ParseDuration error
				}
				return "", false
			})
			require.Error(t, err, "invalid %s must fail parsing", env)
			assert.Contains(t, err.Error(), env, "error should name the offending env var")
		})
	}
}

func TestValidate_RejectsInvalidPromURL(t *testing.T) {
	cfg := Defaults()
	cfg.PromURL = "not-a-url"
	assert.Error(t, cfg.Validate(), "expected error for invalid prom-url")
}

func TestValidate_RejectsBadLogLevel(t *testing.T) {
	cfg := Defaults()
	cfg.LogLevel = "trace"
	assert.Error(t, cfg.Validate(), "expected error for invalid log-level")
}

func TestSplitAndTrim(t *testing.T) {
	assert.Equal(t, []string{"a", "b", "c"}, splitAndTrim(" a, b ,, c "))
}

// Upstream basic-auth credentials are env-only and must be configured as a
// pair; validation errors must never echo the configured values.
func TestParse_PromBasicAuth_EnvPair(t *testing.T) {
	env := map[string]string{
		"KSG_PROM_USERNAME": "ksg",
		"KSG_PROM_PASSWORD": "s3cret",
	}
	cfg, err := Parse(nil, func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	require.NoError(t, err)
	assert.Equal(t, "ksg", cfg.PromUsername)
	assert.Equal(t, "s3cret", cfg.PromPassword)
}

func TestParse_PromBasicAuth_DefaultUnset(t *testing.T) {
	cfg, err := Parse(nil, func(string) (string, bool) { return "", false })
	require.NoError(t, err)
	assert.Empty(t, cfg.PromUsername)
	assert.Empty(t, cfg.PromPassword)
}

func TestValidate_PromBasicAuth_HalfConfiguredRejected(t *testing.T) {
	cases := map[string]Config{
		"username only": func() Config { c := Defaults(); c.PromUsername = "ksg"; return c }(),
		"password only": func() Config { c := Defaults(); c.PromPassword = "s3cret-value"; return c }(),
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			err := cfg.Validate()
			require.Error(t, err, "half-configured credentials must be rejected")
			assert.Contains(t, err.Error(), "KSG_PROM_USERNAME", "error should name both env vars")
			assert.Contains(t, err.Error(), "KSG_PROM_PASSWORD", "error should name both env vars")
			assert.NotContains(t, err.Error(), "ksg", "error must not echo the username")
			assert.NotContains(t, err.Error(), "s3cret-value", "error must not echo the password")
		})
	}
}

// RFC 7617 forbids ':' in basic-auth user-ids — SetBasicAuth would silently
// shift everything after the colon into the password, turning a typo into a
// permanent upstream 401. Validation fails fast without echoing the value.
func TestValidate_PromBasicAuth_ColonInUsernameRejected(t *testing.T) {
	cfg := Defaults()
	cfg.PromUsername = "team:reader"
	cfg.PromPassword = "s3cret-value"

	err := cfg.Validate()
	require.Error(t, err, "username containing ':' must be rejected")
	assert.Contains(t, err.Error(), "KSG_PROM_USERNAME")
	assert.NotContains(t, err.Error(), "team:reader", "error must not echo the username")
	assert.NotContains(t, err.Error(), "s3cret-value", "error must not echo the password")
}

// Credentials are deliberately env-only: no --prom-username / --prom-password
// flags exist, so flag parsing must reject them as unknown.
func TestParse_PromBasicAuth_NoFlagsRegistered(t *testing.T) {
	for _, arg := range []string{"--prom-username=x", "--prom-password=x"} {
		t.Run(arg, func(t *testing.T) {
			_, err := Parse([]string{arg}, func(string) (string, bool) { return "", false })
			require.Error(t, err, "credential flags must not exist")
		})
	}
}

// Route-store credentials are env-only and must be configured as a pair;
// validation errors must never echo the configured values.
func TestParse_RouteStoreAuth_EnvPair(t *testing.T) {
	env := map[string]string{
		"KSG_ROUTE_STORE_USERNAME": "ksg",
		"KSG_ROUTE_STORE_PASSWORD": "s3cret",
	}
	cfg, err := Parse(nil, func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	require.NoError(t, err)
	assert.Equal(t, "ksg", cfg.RouteStoreUsername)
	assert.Equal(t, "s3cret", cfg.RouteStorePassword)
}

func TestParse_RouteStoreAuth_DefaultUnset(t *testing.T) {
	cfg, err := Parse(nil, func(string) (string, bool) { return "", false })
	require.NoError(t, err)
	assert.Empty(t, cfg.RouteStoreUsername)
	assert.Empty(t, cfg.RouteStorePassword)
}

func TestValidate_RouteStoreAuth_HalfConfiguredRejected(t *testing.T) {
	cases := map[string]Config{
		"username only": func() Config { c := Defaults(); c.RouteStoreUsername = "ksg"; return c }(),
		"password only": func() Config { c := Defaults(); c.RouteStorePassword = "s3cret-value"; return c }(),
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			err := cfg.Validate()
			require.Error(t, err, "half-configured credentials must be rejected")
			assert.Contains(t, err.Error(), "KSG_ROUTE_STORE_USERNAME", "error should name both env vars")
			assert.Contains(t, err.Error(), "KSG_ROUTE_STORE_PASSWORD", "error should name both env vars")
			assert.NotContains(t, err.Error(), "ksg", "error must not echo the username")
			assert.NotContains(t, err.Error(), "s3cret-value", "error must not echo the password")
		})
	}
}

// Credentials are deliberately env-only: no --route-store-username /
// --route-store-password flags exist.
func TestParse_RouteStoreAuth_NoFlagsRegistered(t *testing.T) {
	for _, arg := range []string{"--route-store-username=x", "--route-store-password=x"} {
		t.Run(arg, func(t *testing.T) {
			_, err := Parse([]string{arg}, func(string) (string, bool) { return "", false })
			require.Error(t, err, "credential flags must not exist")
		})
	}
}

// The az / env label keys default to the built-in binding, are overridable by
// env and then by flag, and are validated as PromQL label names at startup —
// an invalid key would otherwise break every topology query at request time.
func TestParse_LabelKeys(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }

	cfg, err := Parse(nil, noEnv)
	require.NoError(t, err)
	assert.Equal(t, "az", cfg.AZLabel)
	assert.Equal(t, "env", cfg.EnvLabel)

	env := map[string]string{"KSG_AZ_LABEL": "topology_zone", "KSG_ENV_LABEL": "deployment_tier"}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	cfg, err = Parse(nil, lookup)
	require.NoError(t, err)
	assert.Equal(t, "topology_zone", cfg.AZLabel)
	assert.Equal(t, "deployment_tier", cfg.EnvLabel)

	cfg, err = Parse([]string{"--az-label=zone"}, lookup)
	require.NoError(t, err)
	assert.Equal(t, "zone", cfg.AZLabel, "flag overrides env")
	assert.Equal(t, "deployment_tier", cfg.EnvLabel)
}

func TestParse_LabelKeysRejected(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"dotted az key", []string{"--az-label=topology.kubernetes.io/zone"}, "KSG_AZ_LABEL"},
		{"empty env key", []string{"--env-label="}, "KSG_ENV_LABEL"},
		{"identical keys", []string{"--az-label=scope", "--env-label=scope"}, "must differ"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.args, noEnv)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestParse_AppMetadataUnset(t *testing.T) {
	cfg, err := Parse(nil, func(string) (string, bool) { return "", false })
	require.NoError(t, err)
	src, err := cfg.AppMetadata()
	require.NoError(t, err)
	assert.Nil(t, src)
}

func TestParse_AppMetadataPartialOverrideKeepsDefaults(t *testing.T) {
	cfg, err := Parse([]string{
		"--app-metadata-metric=argocd_app_pod_info",
		"--app-metadata-labels=app=application,user=deployer",
	}, func(string) (string, bool) { return "", false })
	require.NoError(t, err)
	src, err := cfg.AppMetadata()
	require.NoError(t, err)
	assert.Equal(t, &promql.AppMetadataSource{
		Metric:       "argocd_app_pod_info",
		App:          "application",
		User:         "deployer",
		NSOwner:      "owner",
		Namespace:    "namespace",
		DeployTime:   promql.DefaultAppMetadataDeployTimeLabel,
		NSGroup:      promql.DefaultAppMetadataNSGroupLabel,
		NSGroupOwner: promql.DefaultAppMetadataNSGroupOwnerLabel,
		NSAlias:      promql.DefaultAppMetadataNSAliasLabel,
	}, src)
}

// Spec "Configured metric is read", through the environment alone.
func TestParse_AppMetadataFromEnvOnly(t *testing.T) {
	lookup := func(k string) (string, bool) {
		switch k {
		case "KSG_APP_METADATA_METRIC":
			return "argocd_app_pod_info", true
		case "KSG_APP_METADATA_LABELS":
			return "ns_owner=team", true
		default:
			return "", false
		}
	}
	cfg, err := Parse(nil, lookup)
	require.NoError(t, err)
	src, err := cfg.AppMetadata()
	require.NoError(t, err)
	assert.Equal(t, &promql.AppMetadataSource{
		Metric:       "argocd_app_pod_info",
		App:          promql.DefaultAppMetadataAppLabel,
		User:         promql.DefaultAppMetadataUserLabel,
		NSOwner:      "team",
		Namespace:    promql.DefaultAppMetadataNamespaceLabel,
		DeployTime:   promql.DefaultAppMetadataDeployTimeLabel,
		NSGroup:      promql.DefaultAppMetadataNSGroupLabel,
		NSGroupOwner: promql.DefaultAppMetadataNSGroupOwnerLabel,
		NSAlias:      promql.DefaultAppMetadataNSAliasLabel,
	}, src)
}

func TestParse_AppMetadataFlagOverridesEnv(t *testing.T) {
	lookup := func(k string) (string, bool) {
		switch k {
		case "KSG_APP_METADATA_METRIC":
			return "from_env", true
		case "KSG_APP_METADATA_LABELS":
			return "app=from_env", true
		default:
			return "", false
		}
	}
	cfg, err := Parse([]string{
		"--app-metadata-metric=from_flag",
		"--app-metadata-labels=ns_owner=workload",
	}, lookup)
	require.NoError(t, err)
	src, err := cfg.AppMetadata()
	require.NoError(t, err)
	assert.Equal(t, "from_flag", src.Metric)
	assert.Equal(t, "workload", src.NSOwner)
	assert.Equal(t, "argocd_app", src.App)
}

func TestParse_AppMetadataLabelOverrides(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }

	t.Run("two fields only", func(t *testing.T) {
		cfg, err := Parse([]string{
			"--app-metadata-metric=argocd_app_pod_info",
			"--app-metadata-labels=deploy_time=last_deployed,ns_alias=ns_display",
		}, noEnv)
		require.NoError(t, err)
		src, err := cfg.AppMetadata()
		require.NoError(t, err)
		assert.Equal(t, "last_deployed", src.DeployTime)
		assert.Equal(t, "ns_display", src.NSAlias)
		assert.Equal(t, promql.DefaultAppMetadataUserLabel, src.User)
		assert.Equal(t, promql.DefaultAppMetadataNSGroupLabel, src.NSGroup)
	})

	t.Run("rebind the colliding default", func(t *testing.T) {
		cfg, err := Parse([]string{
			"--app-metadata-metric=argocd_app_pod_info",
			"--app-metadata-labels=user=namespace_alias,ns_alias=ns_display",
		}, noEnv)
		require.NoError(t, err)
		src, err := cfg.AppMetadata()
		require.NoError(t, err)
		assert.Equal(t, "namespace_alias", src.User)
		assert.Equal(t, "ns_display", src.NSAlias)
	})
}

// Scenarios "The removed-field error is not the unknown-field error" and "A
// field may bind the label `pod`".
func TestParse_AppMetadataRemovedField(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }

	_, err := Parse([]string{"--app-metadata-metric=m", "--app-metadata-labels=pod=pod"}, noEnv)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `field "pod" was removed`)
	assert.NotContains(t, err.Error(), "unknown")

	_, err = Parse([]string{"--app-metadata-metric=m", "--app-metadata-labels=application=argocd_app"}, noEnv)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unknown field "application"`)
	assert.NotContains(t, err.Error(), "removed")

	cfg, err := Parse([]string{"--app-metadata-metric=m", "--app-metadata-labels=ns_alias=pod"}, noEnv)
	require.NoError(t, err)
	src, err := cfg.AppMetadata()
	require.NoError(t, err)
	assert.Equal(t, "pod", src.NSAlias, "the label name pod is not reserved")
}

func TestParse_AppMetadataRejected(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }
	cases := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "illegal metric name",
			args: []string{"--app-metadata-metric=9bad"},
			want: []string{"KSG_APP_METADATA_METRIC", "9bad"},
		},
		{
			name: "illegal label name",
			args: []string{"--app-metadata-metric=argocd_app_pod_info", "--app-metadata-labels=app=foo.bar"},
			want: []string{"app", "foo.bar"},
		},
		{
			name: "unknown field",
			args: []string{"--app-metadata-metric=argocd_app_pod_info", "--app-metadata-labels=application=argocd_app"},
			want: []string{"application"},
		},
		{
			name: "repeated field",
			args: []string{"--app-metadata-metric=argocd_app_pod_info", "--app-metadata-labels=app=a,app=b"},
			want: []string{"app", "repeated"},
		},
		{
			name: "duplicate labels",
			args: []string{"--app-metadata-metric=argocd_app_pod_info", "--app-metadata-labels=app=shared,user=shared"},
			want: []string{"shared", "app", "user"},
		},
		{
			name: "label collides with cluster",
			args: []string{"--app-metadata-metric=argocd_app_pod_info", "--app-metadata-labels=ns_alias=cluster"},
			want: []string{"ns_alias", "cluster"},
		},
		{
			name: "removed field",
			args: []string{"--app-metadata-metric=argocd_app_pod_info", "--app-metadata-labels=pod=workload"},
			want: []string{"pod", "removed"},
		},
		{
			name: "removed field naming a colliding label is still the removed-field error",
			args: []string{"--app-metadata-metric=argocd_app_pod_info", "--app-metadata-labels=pod=cluster"},
			want: []string{"pod", "removed"},
		},
		{
			name: "removed field repeated",
			args: []string{"--app-metadata-metric=argocd_app_pod_info", "--app-metadata-labels=pod=a,pod=b"},
			want: []string{"pod", "removed"},
		},
		{
			name: "unknown field before a removed one: unknown wins",
			args: []string{"--app-metadata-metric=argocd_app_pod_info", "--app-metadata-labels=bogus=x,pod=y"},
			want: []string{"unknown field", "bogus"},
		},
		{
			name: "removed field before an unknown one: removed wins",
			args: []string{"--app-metadata-metric=argocd_app_pod_info", "--app-metadata-labels=pod=y,bogus=x"},
			want: []string{"pod", "removed"},
		},
		{
			name: "removed field with no metric: requires-metric wins",
			args: []string{"--app-metadata-labels=pod="},
			want: []string{"KSG_APP_METADATA_LABELS", "KSG_APP_METADATA_METRIC"},
		},
		{
			name: "label collides with the zone key",
			args: []string{"--az-label=zone", "--app-metadata-metric=argocd_app_pod_info", "--app-metadata-labels=ns_owner=zone"},
			want: []string{"ns_owner", "zone"},
		},
		{
			name: "default namespace-owner label collides with the zone key",
			args: []string{"--az-label=owner", "--app-metadata-metric=argocd_app_pod_info"},
			want: []string{"ns_owner", "owner"},
		},
		{
			name: "label collides with the env key",
			args: []string{"--env-label=tier", "--app-metadata-metric=argocd_app_pod_info", "--app-metadata-labels=user=tier"},
			want: []string{"user", "tier"},
		},
		{
			name: "labels without a metric",
			args: []string{"--app-metadata-labels=app=application"},
			want: []string{"KSG_APP_METADATA_LABELS", "KSG_APP_METADATA_METRIC"},
		},
		{
			name: "user collides with the namespace-alias default",
			args: []string{"--app-metadata-metric=argocd_app_pod_info", "--app-metadata-labels=user=namespace_alias"},
			want: []string{"namespace_alias", "user", "ns_alias"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.args, noEnv)
			require.Error(t, err)
			for _, want := range tc.want {
				assert.Contains(t, err.Error(), want)
			}
		})
	}
}

// The field names are listed in five places: appMetadataDefaults, the
// literal in Config.AppMetadata, and promql's struct, OrDefault and Validate.
// Each subtest fails when one of them misses a field the others carry.
func TestAppMetadataFieldListsAgree(t *testing.T) {
	const metric = "argocd_app_pod_info"
	noEnv := func(string) (string, bool) { return "", false }

	t.Run("every struct label field is defaulted and configurable", func(t *testing.T) {
		src := reflect.ValueOf(promql.AppMetadataSource{Metric: metric}.OrDefault())
		labelFields := 0
		for i := range src.NumField() {
			name := src.Type().Field(i).Name
			if name == "Metric" {
				continue
			}
			labelFields++
			assert.NotEmpty(t, src.Field(i).String(), "OrDefault leaves %s empty", name)
		}
		assert.Len(t, appMetadataDefaults, labelFields)
	})

	t.Run("defaults agree with OrDefault", func(t *testing.T) {
		cfg, err := Parse([]string{"--app-metadata-metric=" + metric}, noEnv)
		require.NoError(t, err)
		src, err := cfg.AppMetadata()
		require.NoError(t, err)
		assert.Equal(t, promql.AppMetadataSource{Metric: metric}.OrDefault(), *src)
	})

	for _, d := range appMetadataDefaults {
		t.Run(d.field, func(t *testing.T) {
			override := "override_" + d.field
			cfg, err := Parse([]string{"--app-metadata-metric=" + metric, "--app-metadata-labels=" + d.field + "=" + override}, noEnv)
			require.NoError(t, err)
			src, err := cfg.AppMetadata()
			require.NoError(t, err)
			v := reflect.ValueOf(*src)
			hits := 0
			for i := range v.NumField() {
				if v.Field(i).String() == override {
					hits++
				}
			}
			assert.Equal(t, 1, hits, "override of %s reaches exactly one struct field", d.field)

			_, err = Parse([]string{"--app-metadata-metric=" + metric, "--app-metadata-labels=" + d.field + "=cluster"}, noEnv)
			require.Error(t, err, "Validate does not check %s", d.field)
			assert.Contains(t, err.Error(), d.field)
		})
	}
}

// --- backend routing configuration ---------------------------------------

func TestParse_BackendsDefaults(t *testing.T) {
	cfg := Defaults()
	assert.Empty(t, cfg.BackendsFile, "no routing file by default — the implicit single backend serves")
	assert.Equal(t, 30*time.Second, cfg.BackendsReloadInterval,
		"the routing table reloads on the same cadence as the API-key file")
	require.NoError(t, cfg.Validate())
}

func TestParse_BackendsFlagOverridesEnv(t *testing.T) {
	env := map[string]string{
		"KSG_BACKENDS_FILE":            "/from/env.yaml",
		"KSG_BACKENDS_RELOAD_INTERVAL": "45s",
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }

	// Env alone.
	cfg, err := Parse(nil, lookup)
	require.NoError(t, err)
	assert.Equal(t, "/from/env.yaml", cfg.BackendsFile)
	assert.Equal(t, 45*time.Second, cfg.BackendsReloadInterval)

	// Flags win.
	cfg, err = Parse([]string{"--backends-file=/from/flag.yaml", "--backends-reload-interval=10s"}, lookup)
	require.NoError(t, err)
	assert.Equal(t, "/from/flag.yaml", cfg.BackendsFile)
	assert.Equal(t, 10*time.Second, cfg.BackendsReloadInterval)
}

func TestParse_RejectsInvalidBackendsReloadIntervalEnv(t *testing.T) {
	_, err := Parse(nil, func(k string) (string, bool) {
		if k == "KSG_BACKENDS_RELOAD_INTERVAL" {
			return "45", true // missing unit
		}
		return "", false
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "KSG_BACKENDS_RELOAD_INTERVAL")
}

// Zero stays the documented disable sentinel; a negative value is rejected
// rather than silently disabling reloads.
func TestValidate_RejectsNegativeBackendsReloadInterval(t *testing.T) {
	cfg := Defaults()
	cfg.BackendsReloadInterval = -time.Second
	require.Error(t, cfg.Validate())

	cfg.BackendsReloadInterval = 0
	assert.NoError(t, cfg.Validate())
}

// The NetApp volume-key derivation defaults to the provisioner-agnostic
// `-` → `_` rewrite matched as a suffix, is overridable by env and then by
// flag, and is compiled at startup so an invalid pattern never reaches a build.
func TestParse_NetAppVolumeKey(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }

	cfg, err := Parse(nil, noEnv)
	require.NoError(t, err)
	assert.Nil(t, cfg.NetAppVolumeKeyRewrite,
		"nil means the operator configured none, which adopts the build defaults")
	assert.Equal(t, build.DefaultQoSScopeBatchBytes, cfg.NetAppQoSScopeBatchBytes)
	_, err = cfg.VolumeKeyRewriter()
	require.NoError(t, err)

	withoutMode := map[string]string{
		"KSG_NETAPP_VOLUME_KEY_REWRITE":    `-=_ ; ^=vol_`,
		"KSG_NETAPP_QOS_SCOPE_BATCH_BYTES": "4096",
	}
	env := map[string]string{
		"KSG_NETAPP_VOLUME_KEY_REWRITE":    `-=_ ; ^=vol_`,
		"KSG_NETAPP_VOLUME_MATCH_MODE":     "contains",
		"KSG_NETAPP_QOS_SCOPE_BATCH_BYTES": "4096",
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	cfg, err = Parse(nil, lookup)
	require.NoError(t, err)
	assert.Equal(t, []string{"-=_", "^=vol_"}, cfg.NetAppVolumeKeyRewrite,
		"the env form splits on semicolons and trims")
	assert.Equal(t, 4096, cfg.NetAppQoSScopeBatchBytes)
	untouched, err := Parse(nil, func(k string) (string, bool) {
		v, ok := withoutMode[k]
		return v, ok
	})
	require.NoError(t, err)
	assert.Equal(t, untouched, cfg, "KSG_NETAPP_VOLUME_MATCH_MODE is not read and changes nothing")

	cfg, err = Parse([]string{
		"--netapp-volume-key-rewrite=-=_",
	}, lookup)
	require.NoError(t, err)
	assert.Equal(t, []string{"-=_"}, cfg.NetAppVolumeKeyRewrite,
		"the flag replaces the env list wholesale rather than appending to it")
	assert.Equal(t, 4096, cfg.NetAppQoSScopeBatchBytes, "untouched dimensions keep the env value")

	cfg, err = Parse([]string{
		"--netapp-volume-key-rewrite=-=_",
		"--netapp-volume-key-rewrite=^=trident_",
	}, noEnv)
	require.NoError(t, err)
	assert.Equal(t, []string{"-=_", "^=trident_"}, cfg.NetAppVolumeKeyRewrite,
		"repeated flags accumulate in declaration order")
}

func TestParse_NetAppVolumeKeyRejected(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"uncompilable pattern", []string{"--netapp-volume-key-rewrite=([=x"}, `"(["`},
		{"missing separator", []string{"--netapp-volume-key-rewrite=nosep"}, "no \"=\" separator"},
		{"empty pattern", []string{"--netapp-volume-key-rewrite==x"}, "empty pattern"},
		{"removed match-mode flag", []string{"--netapp-volume-match-mode=contains"}, "flag provided but not defined: -netapp-volume-match-mode"},
		{"non-positive batch budget", []string{"--netapp-qos-scope-batch-bytes=0"}, "must be > 0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse(c.args, noEnv)
			require.Error(t, err, "an invalid derivation must not start with a default substituted")
			assert.Contains(t, err.Error(), c.want)
		})
	}
}

// The parse layer owns the `<pattern>=<replacement>` grammar; a replacement is
// free to contain `=` because only the FIRST one separates.
func TestParseVolumeKeyRules(t *testing.T) {
	rules, err := ParseVolumeKeyRules([]string{"-=_", `\x3d=EQ`, "a=b=c"})
	require.NoError(t, err)
	assert.Equal(t, []build.VolumeKeyRule{
		{Pattern: "-", Replacement: "_"},
		{Pattern: `\x3d`, Replacement: "EQ"},
		{Pattern: "a", Replacement: "b=c"},
	}, rules)

	nilRules, err := ParseVolumeKeyRules(nil)
	require.NoError(t, err)
	assert.Nil(t, nilRules, "nil stays nil so the build layer applies its defaults")

	empty, err := ParseVolumeKeyRules([]string{})
	require.NoError(t, err)
	assert.NotNil(t, empty, "an explicitly empty list is an identity rewrite, not the default")
	assert.Empty(t, empty)
}
