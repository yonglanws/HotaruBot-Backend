package ranking

import (
	"strings"
	"testing"
)

func TestLoadConfigRejectsPlaceholderSecrets(t *testing.T) {
	cases := []struct {
		key   string
		value string
	}{
		{"RANKING_API_KEY", "change-me-to-a-long-random-key"},
		{"RANKING_ADMIN_KEY", "change-me-to-another-random-key"},
		{"RANKING_GATEWAY_KEY", "change-me-to-the-gateway-bearer-key"},
		{"RANKING_OPEN_PLATFORM_KEY", "sm_live_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"},
	}
	for _, test := range cases {
		t.Run(test.key, func(t *testing.T) {
			clearRankingEnv(t)
			t.Setenv("RANKING_API_KEY", "test-key")
			t.Setenv(test.key, test.value)
			_, err := LoadConfig()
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
