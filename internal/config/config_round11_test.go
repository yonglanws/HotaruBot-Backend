package config

import "testing"

func TestNegativeConcurrencyAndQueueValuesFailStartup(t *testing.T) {
	for _, key := range []string{
		"UPSTREAM_MAX_CONCURRENCY",
		"DECK_MAX_CONCURRENT",
		"DECK_QUEUE_SIZE",
		"DECK_MAX_PENDING_PER_USER",
		"MAX_BINDINGS_PER_REGION",
	} {
		t.Run(key, func(t *testing.T) {
			baseEnv(t)
			t.Setenv(key, "-1")
			if _, err := Load(); err == nil {
				t.Fatalf("expected negative %s to fail startup", key)
			}
		})
	}
	baseEnv(t)
	t.Setenv("DECK_MAX_PENDING_PER_USER", "0")
	if _, err := Load(); err != nil {
		t.Fatalf("zero DECK_MAX_PENDING_PER_USER should keep the legacy default: %v", err)
	}
	baseEnv(t)
	t.Setenv("DECK_QUEUE_SIZE", "0")
	if cfg, err := Load(); err != nil || cfg.DeckQueueSize != 0 {
		t.Fatalf("explicit zero DECK_QUEUE_SIZE should remain accepted: cfg=%+v err=%v", cfg.DeckQueueSize, err)
	}
}

func TestHTTPOwnerVerifierRequiresAppIDAndTokenAtStartup(t *testing.T) {
	baseEnv(t)
	t.Setenv("OWNER_VERIFIER_MODE", "http")
	t.Setenv("OWNER_VERIFIER_BASE", "http://127.0.0.1:9000")
	t.Setenv("OWNER_VERIFIER_TOKEN", "verifier-token")
	t.Setenv("OPEN_PLATFORM_CLIENT_ID", "")
	if _, err := Load(); err == nil {
		t.Fatal("expected http owner verifier without OPEN_PLATFORM_CLIENT_ID to fail startup")
	}
	baseEnv(t)
	t.Setenv("OWNER_VERIFIER_MODE", "http")
	t.Setenv("OWNER_VERIFIER_BASE", "http://127.0.0.1:9000")
	t.Setenv("OPEN_PLATFORM_CLIENT_ID", "client-id")
	t.Setenv("OWNER_VERIFIER_TOKEN", "")
	t.Setenv("OPEN_PLATFORM_APP_KEY", "")
	if _, err := Load(); err == nil {
		t.Fatal("expected http owner verifier without token/app key to fail startup")
	}
	baseEnv(t)
	t.Setenv("OWNER_VERIFIER_MODE", "http")
	t.Setenv("OWNER_VERIFIER_BASE", "http://127.0.0.1:9000")
	t.Setenv("OWNER_VERIFIER_TOKEN", "verifier-token")
	t.Setenv("OPEN_PLATFORM_CLIENT_ID", "client-id")
	if cfg, err := Load(); err != nil || cfg.OwnerVerifierMode != "http" {
		t.Fatalf("complete http verifier config should load: cfg=%v err=%v", cfg.OwnerVerifierMode, err)
	}
}
