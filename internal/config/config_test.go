package config

import (
	"os"
	"testing"
	"time"
)

func unsetEnvForTest(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		key := key
		if orig, ok := os.LookupEnv(key); ok {
			t.Cleanup(func() { _ = os.Setenv(key, orig) })
		} else {
			t.Cleanup(func() { _ = os.Unsetenv(key) })
		}
		_ = os.Unsetenv(key)
	}
}

func baseEnv(t *testing.T) {
	t.Helper()
	// Load() uses os.LookupEnv, so ambient shell variables (for example an
	// operator's OWNER_VERIFIER_MODE=http or LISTEN_ADDR) would otherwise leak
	// into tests unless explicitly unset rather than set to "".
	ambient := []string{
		"LISTEN_ADDR", "DB_PATH", "ALLOW_DEV_API_KEY", "MOENOTES_API_BASE",
		"OPEN_PLATFORM_BASE", "OPEN_PLATFORM_CLIENT_ID", "OPEN_PLATFORM_INVITE",
		"UPSTREAM_TIMEOUT", "UPSTREAM_MAX_CONCURRENCY",
		"UPSTREAM_RPS", "GATEWAY_RPS", "OPEN_PLATFORM_RPS",
		"CACHE_TTL_PROFILE", "CACHE_TTL_EVENT", "CACHE_TTL_GACHA",
		"CACHE_TTL_ANNOUNCEMENT", "CACHE_TTL_CARD",
		"OWNER_VERIFIER_MODE", "OWNER_VERIFIER_BASE", "OWNER_VERIFIER_PATH",
		"OWNER_VERIFIER_AUTH_HEADER", "OWNER_VERIFIER_AUTH_PREFIX", "OWNER_VERIFIER_TOKEN",
		"OWNER_VERIFIER_TIMEOUT", "OWNER_VERIFIER_MOCK_VERIFIED",
		"OWNER_VERIFIER_MOCK_ACCOUNT_ID", "OWNER_VERIFIER_MOCK_PROOF_VERSION",
		"MAX_BINDINGS_PER_REGION", "BINDING_LINK_COOLDOWN",
		"HANEOKA_WORKER_URL", "HANEOKA_WORKER_TOKEN",
		"DECK_MAX_CONCURRENT", "DECK_QUEUE_SIZE", "DECK_MAX_PENDING_PER_USER",
		"DECK_JOB_TTL", "DECK_JOB_KEEP", "SAVE_ENCRYPTION_KEY", "LOG_LEVEL",
	}
	for _, key := range durationEnvKeys {
		ambient = append(ambient, key)
	}
	for _, key := range intEnvKeys {
		ambient = append(ambient, key)
	}
	unsetEnvForTest(t, ambient...)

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
