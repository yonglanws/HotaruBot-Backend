package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
)

func TestRound15ListenAddrEmptyFallsBackToDefault8081(t *testing.T) {
	baseEnv(t)
	t.Setenv("UPSTREAM_MODE", "openplatform")
	t.Setenv("MOENOTES_API_BASE", "")
	t.Setenv("LISTEN_ADDR", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load with LISTEN_ADDR='' failed: %v", err)
	}
	if cfg.ListenAddr != ":8081" {
		t.Fatalf("LISTEN_ADDR='' produced %q, want :8081 (http.Server treats empty Addr as :http port 80)", cfg.ListenAddr)
	}
	t.Setenv("LISTEN_ADDR", "   ")
	cfg, err = Load()
	if err != nil || cfg.ListenAddr != ":8081" {
		t.Fatalf("LISTEN_ADDR whitespace produced %q err=%v, want :8081", cfg.ListenAddr, err)
	}
}

func TestRound15CloudConfigRejectsEqualReadAndAdminKeys(t *testing.T) {
	baseEnv(t)
	t.Setenv("UPSTREAM_MODE", "openplatform")
	k := strings.Repeat("s", 40)
	t.Setenv("CLOUD_API_KEY", k)
	t.Setenv("CLOUD_ADMIN_KEY", k)
	_, err := Load()
	if err == nil {
		t.Fatal("Load accepted CLOUD_API_KEY == CLOUD_ADMIN_KEY")
	}
	if strings.Contains(err.Error(), k) {
		t.Fatal("Load error echoed secret value")
	}
}

func TestRound15CloudConfigStringRedactsSecrets(t *testing.T) {
	sentinels := []string{
		"SENTINEL_CLOUD_API_123456", "SENTINEL_CLOUD_ADM_123456", "SENTINEL_MOENOTES_123456",
		"SENTINEL_OPENKEY_12345678", "SENTINEL_SAVEKEY_12345678", "SENTINEL_OWNERVR_123456",
		"SENTINEL_WORKERK_1234567", "SENTINEL_RANKKEY_1234567", "SENTINEL_RKADM_12345678",
	}
	cfg := Config{
		APIKey: sentinels[0], AdminKey: sentinels[1], MoenotesAPIKey: sentinels[2],
		OpenPlatformAppKey: sentinels[3], SaveEncryptionKey: sentinels[4], OwnerVerifierToken: sentinels[5],
		HaneokaWorkerToken: sentinels[6], RankingAPIKey: sentinels[7], RankingAdminKey: sentinels[8],
		ListenAddr: ":8081", UpstreamMode: "openplatform",
	}
	formatted := fmt.Sprintf("%v|%+v|%#v", cfg, cfg, cfg)
	var logBuf bytes.Buffer
	slog.New(slog.NewTextHandler(&logBuf, nil)).Info("cfg", "cfg", cfg)
	combined := formatted + "\n" + logBuf.String()
	for _, s := range sentinels {
		if strings.Contains(combined, s) {
			t.Fatalf("Config formatting/logging leaked secret sentinel %q", s[:13]+"...")
		}
	}
}

func TestRound15BaseEnvIsolatesAmbientVerifierMode(t *testing.T) {
	// Simulate operator shell with OWNER_VERIFIER_MODE exported before running tests.
	t.Setenv("OWNER_VERIFIER_MODE", "http")
	baseEnv(t)
	if _, present := os.LookupEnv("OWNER_VERIFIER_MODE"); present {
		t.Fatal("baseEnv left ambient OWNER_VERIFIER_MODE set; config tests depend on machine env")
	}
}
