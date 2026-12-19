package ranking

import "testing"

func TestLoadConfigRejectsMalformedBaseURLs(t *testing.T) {
	bad := []string{
		"not-a-url",
		"https://rank.example/api?x=1",
		"https://rank.example/api#frag",
		"https://rank.example/api?",
		"https://:8080",
		"https://user:secret@rank.example",
		"ftp://rank.example",
	}
	for _, key := range []string{"RANKING_GATEWAY_BASE", "RANKING_OPEN_PLATFORM_BASE"} {
		for _, raw := range bad {
			t.Run(key+"/"+raw, func(t *testing.T) {
				clearRankingEnv(t)
				t.Setenv("RANKING_API_KEY", "test-key")
				t.Setenv(key, raw)
				if _, err := LoadConfig(); err == nil {
					t.Fatalf("%s=%q must fail startup", key, raw)
				}
			})
		}
	}
}
