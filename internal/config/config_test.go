package config

import (
	"testing"
)

func baseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CLOUD_API_KEY", "test-key")
	t.Setenv("CLOUD_ADMIN_KEY", "test-admin")
	t.Setenv("DATA_DIR", t.TempDir())
	t.Setenv("UPSTREAM_MODE", "hybrid")
	t.Setenv("MOENOTES_API_KEY", "gateway-key")
	t.Setenv("OPEN_PLATFORM_APP_KEY", "open-key")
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
}
