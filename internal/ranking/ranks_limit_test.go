package ranking

import (
	"strings"
	"testing"
)

func TestParseRanksRejectsHugeInputWithoutReflection(t *testing.T) {
	longToken := strings.Repeat("x", 100000)
	_, err := ParseRanks(longToken, MaxRanks)
	if err == nil || len(err.Error()) > 200 || strings.Contains(err.Error(), "xxxx") {
		t.Fatalf("oversized token error leaked input: %v", err)
	}

	_, err = ParseRanks(strings.Repeat("1,", 100000), MaxRanks)
	if err == nil || len(err.Error()) > 200 {
		t.Fatalf("oversized rank list error = %v", err)
	}
}

func TestSamplerPruneNoChangeRemovesInactiveEvents(t *testing.T) {
	sampler := NewSampler(openTestStore(t), &fakeRankingProvider{}, SamplerConfig{}, discardLogger())
	sampler.noChange["tw:1"] = 3
	sampler.noChange["tw:2"] = 4
	sampler.noChange["jp:3"] = 5
	sampler.pruneNoChange(map[string]struct{}{"tw:1": {}})
	if len(sampler.noChange) != 1 || sampler.noChange["tw:1"] != 3 {
		t.Fatalf("unexpected noChange map after prune: %v", sampler.noChange)
	}
}
