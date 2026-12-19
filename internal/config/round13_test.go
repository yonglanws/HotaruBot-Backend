package config

import "testing"

func TestNonEmptyBaseURLsRejectedEvenWhenModeDoesNotUseThem(t *testing.T) {
	badBases := []string{
		"https://gw.example/api?tenant=x",
		"https://gw.example/api#frag",
		"https://gw.example/api?",
		"https://gw.example/api#",
		"https://:8080",
		"http://user:secret@gw.example",
	}
	t.Run("moenotes ignored in openplatform", func(t *testing.T) {
		for _, raw := range badBases {
			baseEnv(t)
			t.Setenv("UPSTREAM_MODE", "openplatform")
			t.Setenv("MOENOTES_API_BASE", raw)
			t.Setenv("OPEN_PLATFORM_BASE", "https://passport.bdon.moe/api/open/v1")
			if _, err := Load(); err == nil {
				t.Fatalf("openplatform with malformed non-empty MOENOTES_API_BASE=%q must fail", raw)
			}
		}
	})
	t.Run("openplatform ignored in gateway", func(t *testing.T) {
		for _, raw := range badBases {
			baseEnv(t)
			t.Setenv("UPSTREAM_MODE", "gateway")
			t.Setenv("OPEN_PLATFORM_BASE", raw)
			if _, err := Load(); err == nil {
				t.Fatalf("gateway with malformed non-empty OPEN_PLATFORM_BASE=%q must fail", raw)
			}
		}
	})
	t.Run("gateway starmoe still requires valid open platform base", func(t *testing.T) {
		baseEnv(t)
		t.Setenv("UPSTREAM_MODE", "gateway")
		t.Setenv("OWNER_VERIFIER_MODE", "starmoe")
		t.Setenv("OPEN_PLATFORM_CLIENT_ID", "client-id")
		t.Setenv("OPEN_PLATFORM_BASE", "not-a-url")
		if _, err := Load(); err == nil {
			t.Fatal("gateway + starmoe with malformed OPEN_PLATFORM_BASE must fail")
		}
		baseEnv(t)
		t.Setenv("UPSTREAM_MODE", "gateway")
		t.Setenv("OWNER_VERIFIER_MODE", "starmoe")
		t.Setenv("OPEN_PLATFORM_CLIENT_ID", "client-id")
		t.Setenv("OPEN_PLATFORM_BASE", "")
		if _, err := Load(); err == nil {
			t.Fatal("gateway + starmoe with empty OPEN_PLATFORM_BASE must fail")
		}
	})
	t.Run("optional feature bases", func(t *testing.T) {
		for _, key := range []string{
			"ARENA_LOOKUP_BASE", "RANKING_BASE", "OWNER_VERIFIER_BASE", "HANEOKA_WORKER_URL",
		} {
			for _, raw := range []string{"https://h.example/api?x=1", "https://h.example/api#frag", "https://:8080"} {
				baseEnv(t)
				if key == "RANKING_BASE" {
					t.Setenv("RANKING_API_KEY", "ranking-key")
				}
				t.Setenv(key, raw)
				if _, err := Load(); err == nil {
					t.Fatalf("%s=%q must fail startup", key, raw)
				}
			}
		}
	})
}
