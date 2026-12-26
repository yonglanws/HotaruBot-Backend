package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joho/godotenv"
)

func TestRound15EnvExampleTemplateMatchesLoader(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", ".env.example"))
	if err != nil {
		t.Fatalf("read deploy/.env.example: %v", err)
	}
	vals, err := godotenv.Parse(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("parse deploy/.env.example with godotenv: %v", err)
	}

	// Isolate all process env keys the template (or commented overrides) touch.
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	unsetEnvForTest(t, keys...)
	unsetEnvForTest(t, "UPSTREAM_MODE", "OWNER_VERIFIER_MODE", "DATA_DIR", "DB_PATH")

	// 1. Shipping the raw template unchanged must fail closed (placeholders).
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted raw deploy/.env.example containing placeholder credentials")
	}

	// 2. Completing placeholders and documented required blanks as instructed
	// by the template comments must produce a valid Load() config.
	idx := 0
	for k, v := range vals {
		trimmed := strings.TrimSpace(v)
		if isPlaceholderSecret(trimmed) || (k == "CLOUD_API_KEY" || k == "CLOUD_ADMIN_KEY") {
			idx++
			t.Setenv(k, fmt.Sprintf("synthetic-%s-%d-%s", strings.ToLower(k), idx, strings.Repeat("k", 24)))
		} else {
			t.Setenv(k, v)
		}
	}
	tmp := t.TempDir()
	t.Setenv("DATA_DIR", tmp)
	t.Setenv("DB_PATH", filepath.Join(tmp, "cloud.db"))
	if os.Getenv("OPEN_PLATFORM_CLIENT_ID") == "" && os.Getenv("OWNER_VERIFIER_MODE") == "starmoe" {
		t.Setenv("OPEN_PLATFORM_CLIENT_ID", "test-client-id-0123456789abcdef")
	}
	if os.Getenv("UPSTREAM_MODE") != "openplatform" && os.Getenv("MOENOTES_API_KEY") == "" {
		t.Setenv("MOENOTES_API_KEY", "synthetic-gateway-key-1234567890")
	}
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load rejected template completed per its comments: %v", err)
	}
	if cfg.APIKey == cfg.AdminKey {
		t.Fatal("completed CLOUD_API_KEY and CLOUD_ADMIN_KEY must differ")
	}
}
