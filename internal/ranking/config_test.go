package ranking

import "testing"

func clearRankingEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"RANKING_DATA_DIR", "RANKING_DB_PATH", "RANKING_ADMIN_KEY", "RANKING_GATEWAY_BASE",
		"RANKING_GATEWAY_KEY", "RANKING_MAX_RPS", "RANKING_SAMPLE_WORKERS", "RANKING_TIMEOUT",
		"RANKING_RETRY_MAX", "RANKING_SAMPLE_INTERVAL", "RANKING_SAMPLE_FAST_INTERVAL",
		"RANKING_SAMPLE_FINAL_INTERVAL", "RANKING_MIN_INTERVAL", "RANKING_MAX_INTERVAL",
		"RANKING_HEARTBEAT", "RANKING_TIERS", "RANKING_RETENTION_RAW",
		"RANKING_RETENTION_POLL_LOG", "RANKING_LOG_LEVEL",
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
		{"zero rps", "RANKING_MAX_RPS", "0"},
		{"bad workers", "RANKING_SAMPLE_WORKERS", "0"},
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
