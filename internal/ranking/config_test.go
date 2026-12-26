package ranking

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func clearRankingEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"RANKING_LISTEN_ADDR", "RANKING_DATA_DIR", "RANKING_DB_PATH", "RANKING_ADMIN_KEY", "RANKING_UPSTREAM_MODE",
		"RANKING_GATEWAY_BASE", "RANKING_GATEWAY_KEY", "RANKING_OPEN_PLATFORM_BASE",
		"RANKING_OPEN_PLATFORM_KEY", "RANKING_MAX_RPS", "RANKING_SAMPLE_WORKERS", "RANKING_TIMEOUT",
		"RANKING_RETRY_MAX", "RANKING_SAMPLE_INTERVAL", "RANKING_SAMPLE_FAST_INTERVAL",
		"RANKING_SAMPLE_FINAL_INTERVAL", "RANKING_MIN_INTERVAL", "RANKING_MAX_INTERVAL",
		"RANKING_HEARTBEAT", "RANKING_TIERS", "RANKING_RETENTION_RAW",
		"RANKING_RETENTION_POLL_LOG", "RANKING_LOG_LEVEL",
		"RANKING_API_KEY", "RANKING_METRICS_ADDR",
	} {
		t.Setenv(key, "")
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	clearRankingEnv(t)
	t.Setenv("RANKING_API_KEY", "test-key")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.ListenAddr != "127.0.0.1:8083" {
		t.Fatalf("standalone default listen must stay loopback-only, got %q", cfg.ListenAddr)
	}
	if cfg.MaxRPS != 0.25 || cfg.SampleWorkers != 2 {
		t.Fatalf("sampler defaults: %+v", cfg)
	}
	if len(cfg.Tiers) != len(DefaultTiers) {
		t.Fatalf("tiers: %d", len(cfg.Tiers))
	}
	if cfg.Heartbeat.String() != "30m0s" {
		t.Fatalf("heartbeat: %v", cfg.Heartbeat)
	}
	if cfg.DBPath != "data/ranking.db" && cfg.DBPath != `data\ranking.db` {
		t.Fatalf("db path: %q", cfg.DBPath)
	}
}

func TestLoadConfigRequiresAPIKey(t *testing.T) {
	clearRankingEnv(t)
	if _, err := LoadConfig(); err == nil {
		t.Fatal("RANKING_API_KEY must be required")
	}
}

func TestLoadConfigRejectsBadValues(t *testing.T) {
	tests := []struct {
		name string
		key  string
		val  string
	}{
		{"bad rps", "RANKING_MAX_RPS", "abc"},
		{"nan rps", "RANKING_MAX_RPS", "NaN"},
		{"inf rps", "RANKING_MAX_RPS", "+Inf"},
		{"zero rps", "RANKING_MAX_RPS", "0"},
		{"bad upstream mode", "RANKING_UPSTREAM_MODE", "direct"},
		{"bad workers", "RANKING_SAMPLE_WORKERS", "0"},
		{"too many workers", "RANKING_SAMPLE_WORKERS", "257"},
		{"negative retries", "RANKING_RETRY_MAX", "-1"},
		{"too many retries", "RANKING_RETRY_MAX", "101"},
		{"overflow retries", "RANKING_RETRY_MAX", "9223372036854775807"},
		{"bad tiers", "RANKING_TIERS", "0,1"},
		{"interval below min", "RANKING_SAMPLE_INTERVAL", "5s"},
		{"min above max", "RANKING_MIN_INTERVAL", "600s"},
		{"bad duration", "RANKING_TIMEOUT", "soon"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clearRankingEnv(t)
			t.Setenv("RANKING_API_KEY", "test-key")
			t.Setenv(test.key, test.val)
			if _, err := LoadConfig(); err == nil {
				t.Fatalf("%s=%s must be rejected", test.key, test.val)
			}
		})
	}
}

func TestLoadConfigOpenPlatformDefaults(t *testing.T) {
	clearRankingEnv(t)
	t.Setenv("RANKING_API_KEY", "test-key")
	t.Setenv("RANKING_UPSTREAM_MODE", "openplatform")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.UpstreamMode != "openplatform" {
		t.Fatalf("mode = %q", cfg.UpstreamMode)
	}
	if cfg.OpenPlatformBase != "https://passport.bdon.moe/api/open/v1" {
		t.Fatalf("open platform base = %q", cfg.OpenPlatformBase)
	}
	if cfg.SampleInterval != 180*time.Second || cfg.FastInterval != 90*time.Second ||
		cfg.FinalInterval != 60*time.Second || cfg.MaxInterval != 600*time.Second {
		t.Fatalf("unexpected openplatform intervals: %+v", cfg)
	}

	t.Setenv("RANKING_SAMPLE_INTERVAL", "240s")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("load override: %v", err)
	}
	if cfg.SampleInterval != 240*time.Second {
		t.Fatalf("expected override 240s, got %v", cfg.SampleInterval)
	}
}

func TestNewSamplerProviderModes(t *testing.T) {
	clearRankingEnv(t)
	t.Setenv("RANKING_API_KEY", "test-key")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, enabled := NewSamplerProvider(cfg); enabled {
		t.Fatal("gateway mode without key must disable sampler")
	}

	t.Setenv("RANKING_UPSTREAM_MODE", "openplatform")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, enabled := NewSamplerProvider(cfg); enabled {
		t.Fatal("openplatform mode without key must disable sampler")
	}

	var gotPath, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ranking":[{"rank":1,"point":100},{"rank":10,"point":50}]}`)
	}))
	defer server.Close()

	t.Setenv("RANKING_OPEN_PLATFORM_BASE", server.URL)
	t.Setenv("RANKING_OPEN_PLATFORM_KEY", "sm_live_test")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	provider, mode, enabled := NewSamplerProvider(cfg)
	if !enabled || mode != "openplatform" {
		t.Fatalf("provider = (%v, %q, %v)", provider, mode, enabled)
	}
	if _, err := provider.EventRanking(context.Background(), "tw", 42, []int{1, 10}); err != nil {
		t.Fatalf("EventRanking: %v", err)
	}
	if gotPath != "/moenotes/tw/event/42/ranking/1,10" {
		t.Fatalf("unexpected openplatform path: %s", gotPath)
	}
	if gotAuth != "Bearer sm_live_test" {
		t.Fatalf("unexpected auth header: %s", gotAuth)
	}

	t.Setenv("RANKING_UPSTREAM_MODE", "hybrid")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, mode, enabled := NewSamplerProvider(cfg); !enabled || mode != "hybrid" {
		t.Fatalf("hybrid with openplatform fallback must be enabled, got mode=%q enabled=%v", mode, enabled)
	}
}
