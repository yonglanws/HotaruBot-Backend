package service

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSummarizePlayerBoundsKeysAndName(t *testing.T) {
	player := make(map[string]any, 5000)
	for i := 0; i < 5000; i++ {
		key := "key-" + itoa(i)
		player[key] = []any{1, 2}
	}
	player["_name"] = strings.Repeat("名", 500)
	player["_profileId"] = "20000000001"
	summary := summarizePlayer(player, "tw", "21111111111", "intl", strings.Repeat("a", 64), time.Unix(1800000000, 0))
	if len(summary.TopLevelKeys) > maxSummaryKeys {
		t.Fatalf("topLevelKeys=%d, want <= %d", len(summary.TopLevelKeys), maxSummaryKeys)
	}
	if len(summary.Counts) > maxSummaryKeys {
		t.Fatalf("counts=%d, want <= %d", len(summary.Counts), maxSummaryKeys)
	}
	if len(summary.Name) > maxSummaryNameBytes {
		t.Fatalf("name bytes=%d, want <= %d", len(summary.Name), maxSummaryNameBytes)
	}
	if !utf8.ValidString(summary.Name) {
		t.Fatalf("name is not valid UTF-8: %q", summary.Name)
	}
	if summary.AccountID != "20000000001" {
		t.Fatalf("accountId=%q", summary.AccountID)
	}
}
