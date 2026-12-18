package config

import (
	"strings"
	"testing"
)

func TestLoadRejectsPlaceholderSecrets(t *testing.T) {
	cases := []struct {
		key   string
		value string
	}{
		{"CLOUD_API_KEY", "change-me-to-a-long-random-key"},
		{"CLOUD_ADMIN_KEY", "change-me-to-another-random-key"},
		{"MOENOTES_API_KEY", "change-me-to-the-gateway-bearer-key"},
		{"OPEN_PLATFORM_APP_KEY", "sm_live_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"},
		{"OWNER_VERIFIER_TOKEN", "change-me-owner-verifier-token"},
		{"RANKING_API_KEY", "change-me-to-a-long-random-key"},
		{"RANKING_ADMIN_KEY", "change-me-to-another-random-key"},
		{"HANEOKA_WORKER_TOKEN", "change-me-to-a-long-random-key"},
	}
	for _, test := range cases {
		t.Run(test.key, func(t *testing.T) {
			baseEnv(t)
			t.Setenv(test.key, test.value)
			_, err := Load()
			if err == nil {
				t.Fatalf("expected placeholder %s to be rejected", test.key)
			}
			if !strings.Contains(err.Error(), test.key) || !strings.Contains(err.Error(), "placeholder") {
				t.Fatalf("unexpected error for %s: %v", test.key, err)
			}
			if strings.Contains(err.Error(), test.value) {
				t.Fatalf("error leaked secret value for %s", test.key)
			}
		})
	}
}

func TestLoadRejectsPlaceholderCloudKeyWhenDevFallbackAllowed(t *testing.T) {
	baseEnv(t)
	t.Setenv("CLOUD_API_KEY", "change-me-to-a-long-random-key")
	t.Setenv("ALLOW_DEV_API_KEY", "1")
	if _, err := Load(); err == nil {
		t.Fatal("placeholder CLOUD_API_KEY must not be accepted via ALLOW_DEV_API_KEY")
	}
}

func TestLoadStillAcceptsNonPlaceholderSecrets(t *testing.T) {
	baseEnv(t)
	t.Setenv("CLOUD_API_KEY", "a-realistic-random-secret-value-9e4c1f")
	t.Setenv("OPEN_PLATFORM_APP_KEY", "sm_live_9f3a7c2d8e1b4f6a7c5d2e8b9f0a1c3d")
	if _, err := Load(); err != nil {
		t.Fatalf("realistic secrets should load: %v", err)
	}
}
