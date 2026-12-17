package config

import (
	"strings"
	"testing"
)

func TestStarMoeBindingConfig(t *testing.T) {
	baseEnv(t)
	t.Setenv("OPEN_PLATFORM_INVITE", "")
	t.Setenv("OWNER_VERIFIER_MODE", "starmoe")
	t.Setenv("OPEN_PLATFORM_CLIENT_ID", "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "OPEN_PLATFORM_CLIENT_ID") {
		t.Fatal("missing client ID must prevent enabling pairing")
	}
	t.Setenv("OPEN_PLATFORM_CLIENT_ID", "app_fixture")
	cfg, err := Load()
	if err != nil || cfg.OpenPlatformInvite != "https://bdon.moe/account" {
		t.Fatalf("invalid default invitation configuration: %v", err)
	}
	t.Setenv("OPEN_PLATFORM_INVITE", "https://bdon.moe/open-platform")
	cfg, err = Load()
	if err != nil || cfg.OpenPlatformInvite != "https://bdon.moe/account" {
		t.Fatalf("legacy developer console invite must open the account page: %v", err)
	}
	for _, invite := range []string{"http://bdon.moe/account", "https://example.invalid/account#old", "https://example.invalid/account?invite=old"} {
		t.Setenv("OPEN_PLATFORM_INVITE", invite)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "OPEN_PLATFORM_INVITE") {
			t.Error("unsafe invitation base accepted")
		}
	}
	t.Setenv("OPEN_PLATFORM_INVITE", "https://bdon.moe/account")
	t.Setenv("UPSTREAM_MODE", "gateway")
	t.Setenv("OPEN_PLATFORM_APP_KEY", "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "OPEN_PLATFORM_APP_KEY") {
		t.Error("pairing needs application credentials even in gateway mode")
	}
}
