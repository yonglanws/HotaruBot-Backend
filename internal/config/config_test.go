package config

import (
	"testing"
	"time"
)

func baseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CLOUD_API_KEY", "test-key")
	t.Setenv("CLOUD_ADMIN_KEY", "test-admin")
	t.Setenv("DATA_DIR", t.TempDir())
	t.Setenv("UPSTREAM_MODE", "hybrid")
	t.Setenv("MOENOTES_API_KEY", "gateway-key")
	t.Setenv("OPEN_PLATFORM_APP_KEY", "open-key")
	t.Setenv("ARENA_LOOKUP_BASE", "https://haneoka.org")
	t.Setenv("ARENA_LOOKUP_TIMEOUT", "")
	for _, key := range []string{
		"RANKING_BASE", "RANKING_API_KEY", "RANKING_ADMIN_KEY", "RANKING_CLIENT_TIMEOUT",
		"RANKING_CACHE_TTL_LINE", "RANKING_CACHE_TTL_HISTORY", "RANKING_CACHE_TTL_PREDICT",
		"RANKING_CACHE_TTL_EVENTS",
	} {
		t.Setenv(key, "")
	}
}

func TestRPSDefaultsToDisabled(t *testing.T) {
	baseEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UpstreamRPS != 0 || cfg.GatewayRPS != 0 || cfg.OpenPlatformRPS != 0 {
		t.Fatalf("expected all limiters disabled by default: %+v", cfg)
	}
}

func TestRPSInheritsSharedDefault(t *testing.T) {
	baseEnv(t)
	t.Setenv("UPSTREAM_RPS", "2.5")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UpstreamRPS != 2.5 {
		t.Fatalf("unexpected UpstreamRPS: %v", cfg.UpstreamRPS)
	}
	if cfg.GatewayRPS != 2.5 || cfg.OpenPlatformRPS != 2.5 {
		t.Fatalf("expected both upstreams to inherit 2.5: gateway=%v open=%v", cfg.GatewayRPS, cfg.OpenPlatformRPS)
	}
}

func TestRPSPerUpstreamOverride(t *testing.T) {
	baseEnv(t)
	t.Setenv("UPSTREAM_RPS", "2")
	t.Setenv("GATEWAY_RPS", "0.25")
	t.Setenv("OPEN_PLATFORM_RPS", "0")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GatewayRPS != 0.25 {
		t.Fatalf("unexpected GatewayRPS: %v", cfg.GatewayRPS)
	}
	// An explicit 0 disables that upstream's limiter instead of inheriting.
	if cfg.OpenPlatformRPS != 0 {
		t.Fatalf("unexpected OpenPlatformRPS: %v", cfg.OpenPlatformRPS)
	}
}

func TestRPSRejectsInvalidValues(t *testing.T) {
	baseEnv(t)
	t.Setenv("UPSTREAM_RPS", "fast")
	if _, err := Load(); err == nil {
		t.Fatal("expected an error for a non-numeric UPSTREAM_RPS")
	}

	baseEnv(t)
	t.Setenv("UPSTREAM_RPS", "1")
	t.Setenv("GATEWAY_RPS", "-1")
	if _, err := Load(); err == nil {
		t.Fatal("expected an error for a negative GATEWAY_RPS")
	}
	for _, value := range []string{"NaN", "Inf", "+Inf", "-Inf"} {
		baseEnv(t)
		t.Setenv("UPSTREAM_RPS", value)
		if _, err := Load(); err == nil {
			t.Fatalf("expected an error for UPSTREAM_RPS=%s", value)
		}
	}
}

func TestNegativeDeckJobKeepRejected(t *testing.T) {
	baseEnv(t)
	t.Setenv("DECK_JOB_KEEP", "-1")
	if _, err := Load(); err == nil {
		t.Fatal("expected an error for a negative DECK_JOB_KEEP")
	}
}

func TestRankingDefaultsDisabled(t *testing.T) {
	baseEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RankingBase != "" || cfg.RankingAPIKey != "" {
		t.Fatalf("ranking must be disabled by default: %+v", cfg)
	}
	if cfg.RankingClientTimeout != 5*time.Second {
		t.Fatalf("client timeout: %v", cfg.RankingClientTimeout)
	}
	if cfg.RankingCacheTTLLine != 10*time.Second || cfg.RankingCacheTTLHistory != time.Minute ||
		cfg.RankingCacheTTLPredict != time.Minute || cfg.RankingCacheTTLEvents != 5*time.Minute {
		t.Fatalf("ranking TTLs: %v/%v/%v/%v", cfg.RankingCacheTTLLine, cfg.RankingCacheTTLHistory,
			cfg.RankingCacheTTLPredict, cfg.RankingCacheTTLEvents)
	}
}

func TestRankingRequiresAPIKey(t *testing.T) {
	baseEnv(t)
	t.Setenv("RANKING_BASE", "http://127.0.0.1:8083")
	if _, err := Load(); err == nil {
		t.Fatal("RANKING_BASE without RANKING_API_KEY must fail startup")
	}
}

func TestRankingConfig(t *testing.T) {
	baseEnv(t)
	t.Setenv("RANKING_BASE", "http://127.0.0.1:8083/")
	t.Setenv("RANKING_API_KEY", "ranking-key")
	t.Setenv("RANKING_ADMIN_KEY", "ranking-admin")
	t.Setenv("RANKING_CLIENT_TIMEOUT", "3s")
	t.Setenv("RANKING_CACHE_TTL_LINE", "7s")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RankingBase != "http://127.0.0.1:8083" {
		t.Fatalf("base: %q", cfg.RankingBase)
	}
	if cfg.RankingAPIKey != "ranking-key" || cfg.RankingAdminKey != "ranking-admin" {
		t.Fatalf("keys: %+v", cfg)
	}
	if cfg.RankingClientTimeout != 3*time.Second || cfg.RankingCacheTTLLine != 7*time.Second {
		t.Fatalf("durations: %v/%v", cfg.RankingClientTimeout, cfg.RankingCacheTTLLine)
	}
}

func TestDurationConfigRejectsInvalidValues(t *testing.T) {
	for _, test := range []struct {
		key, value string
	}{
		{"CACHE_TTL_PROFILE", "-1s"},
		{"UPSTREAM_TIMEOUT", "abc"},
		{"CACHE_TTL_EVENT", "999999999999999999999s"},
		{"BINDING_LINK_COOLDOWN", "-5"},
	} {
		t.Run(test.key+"_"+test.value, func(t *testing.T) {
			baseEnv(t)
			t.Setenv(test.key, test.value)
			if _, err := Load(); err == nil {
				t.Fatalf("expected invalid %s=%q to fail startup", test.key, test.value)
			}
		})
	}
	baseEnv(t)
	t.Setenv("CACHE_TTL_EVENT", "0")
	if cfg, err := Load(); err != nil || cfg.CacheTTLEvent != 0 {
		t.Fatalf("explicit zero TTL should remain accepted: cfg=%v err=%v", cfg.CacheTTLEvent, err)
	}
}

func TestIntConfigRejectsInvalidValues(t *testing.T) {
	for _, test := range []struct {
		key, value string
	}{
		{"UPSTREAM_MAX_CONCURRENCY", "abc"},
		{"DECK_MAX_CONCURRENT", "1.5"},
		{"DECK_QUEUE_SIZE", "999999999999999999999"},
		{"MAX_BINDINGS_PER_REGION", " 12x"},
	} {
		t.Run(test.key+"_"+test.value, func(t *testing.T) {
			baseEnv(t)
			t.Setenv(test.key, test.value)
			if _, err := Load(); err == nil {
				t.Fatalf("expected invalid %s=%q to fail startup", test.key, test.value)
			}
		})
	}
	baseEnv(t)
	t.Setenv("DECK_QUEUE_SIZE", "0")
	if cfg, err := Load(); err != nil || cfg.DeckQueueSize != 0 {
		t.Fatalf("explicit zero queue size should remain accepted: cfg=%v err=%v", cfg.DeckQueueSize, err)
	}
}

func TestIntConfigRejectsOutOfRangeValues(t *testing.T) {
	for _, test := range []struct {
		key, value string
	}{
		{"UPSTREAM_MAX_CONCURRENCY", "1025"},
		{"MAX_BINDINGS_PER_REGION", "1001"},
		{"DECK_MAX_CONCURRENT", "1025"},
		{"DECK_QUEUE_SIZE", "100001"},
		{"DECK_MAX_PENDING_PER_USER", "10001"},
		{"DECK_JOB_KEEP", "10001"},
		{"DECK_MAX_CONCURRENT", "9223372036854775807"},
	} {
		t.Run(test.key+"_"+test.value, func(t *testing.T) {
			baseEnv(t)
			t.Setenv(test.key, test.value)
			if _, err := Load(); err == nil {
				t.Fatalf("expected out-of-range %s=%q to fail startup", test.key, test.value)
			}
		})
	}
}

func TestArenaLookupConfig(t *testing.T) {
	baseEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ArenaLookupBase != "https://haneoka.org" || cfg.ArenaLookupTimeout != 10*time.Second {
		t.Fatalf("default arena lookup: base=%q timeout=%v", cfg.ArenaLookupBase, cfg.ArenaLookupTimeout)
	}

	t.Setenv("ARENA_LOOKUP_BASE", "")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ArenaLookupBase != "" {
		t.Fatalf("disabled arena lookup base=%q", cfg.ArenaLookupBase)
	}

	t.Setenv("ARENA_LOOKUP_BASE", "https://haneoka.example/")
	t.Setenv("ARENA_LOOKUP_TIMEOUT", "3s")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ArenaLookupBase != "https://haneoka.example" || cfg.ArenaLookupTimeout != 3*time.Second {
		t.Fatalf("configured arena lookup: base=%q timeout=%v", cfg.ArenaLookupBase, cfg.ArenaLookupTimeout)
	}

	t.Setenv("ARENA_LOOKUP_BASE", "not-a-url")
	if _, err := Load(); err == nil {
		t.Fatal("expected invalid ARENA_LOOKUP_BASE to fail startup")
	}
}

func TestCloudAPIKeyRequiredUnlessDevOverride(t *testing.T) {
	baseEnv(t)
	t.Setenv("CLOUD_API_KEY", "")
	t.Setenv("ALLOW_DEV_API_KEY", "")
	if _, err := Load(); err == nil {
		t.Fatal("expected empty CLOUD_API_KEY without ALLOW_DEV_API_KEY to fail startup")
	}

	t.Setenv("ALLOW_DEV_API_KEY", "1")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("expected ALLOW_DEV_API_KEY=1 to permit fallback: %v", err)
	}
	if cfg.APIKey != "dev-key-change-me" {
		t.Fatalf("unexpected fallback key: %q", cfg.APIKey)
	}
}
