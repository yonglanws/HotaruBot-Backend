package config

import (
	"strings"
	"testing"
)

func TestUpstreamBasesRejectEmptyOrInvalidURLsForEnabledModes(t *testing.T) {
	baseEnv(t)
	t.Setenv("UPSTREAM_MODE", "hybrid")
	t.Setenv("MOENOTES_API_BASE", "")
	if _, err := Load(); err == nil {
		t.Fatal("hybrid with empty MOENOTES_API_BASE must fail startup")
	}

	baseEnv(t)
	t.Setenv("UPSTREAM_MODE", "hybrid")
	t.Setenv("OPEN_PLATFORM_BASE", "")
	if _, err := Load(); err == nil {
		t.Fatal("hybrid with empty OPEN_PLATFORM_BASE must fail startup")
	}

	for _, raw := range []string{
		"not-a-url",
		"ftp://example.invalid",
		"https://",
		"https://user:secret@example.invalid",
		"http:///missing-host",
	} {
		baseEnv(t)
		t.Setenv("UPSTREAM_MODE", "hybrid")
		t.Setenv("MOENOTES_API_BASE", raw)
		if _, err := Load(); err == nil {
			t.Fatalf("MOENOTES_API_BASE=%q must fail startup", raw)
		}
		baseEnv(t)
		t.Setenv("UPSTREAM_MODE", "hybrid")
		t.Setenv("OPEN_PLATFORM_BASE", raw)
		if _, err := Load(); err == nil {
			t.Fatalf("OPEN_PLATFORM_BASE=%q must fail startup", raw)
		}
	}
}

func TestDisabledUpstreamBaseIsNotRequired(t *testing.T) {
	baseEnv(t)
	t.Setenv("UPSTREAM_MODE", "gateway")
	t.Setenv("OPEN_PLATFORM_BASE", "")
	if cfg, err := Load(); err != nil || cfg.UpstreamMode != "gateway" {
		t.Fatalf("gateway should ignore OPEN_PLATFORM_BASE: mode=%q err=%v", cfg.UpstreamMode, err)
	}

	baseEnv(t)
	t.Setenv("UPSTREAM_MODE", "openplatform")
	t.Setenv("MOENOTES_API_BASE", "")
	t.Setenv("OPEN_PLATFORM_BASE", "https://passport.bdon.moe/api/open/v1")
	if cfg, err := Load(); err != nil || cfg.UpstreamMode != "openplatform" {
		t.Fatalf("openplatform should ignore MOENOTES_API_BASE: mode=%q err=%v", cfg.UpstreamMode, err)
	}
}

func TestUpstreamBaseURLRejectsWhitespaceOnlyValidationInput(t *testing.T) {
	err := validateHTTPBaseURL("MOENOTES_API_BASE", strings.Repeat(" ", 4))
	if err == nil || !strings.Contains(err.Error(), "MOENOTES_API_BASE") {
		t.Fatalf("blank base error = %v", err)
	}
}
