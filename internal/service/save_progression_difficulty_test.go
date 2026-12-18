package service

import (
	"fmt"
	"testing"
)

func progressionStatuses(player map[string]any) map[string]int {
	out := make(map[string]int)
	for _, entry := range extractSongProgress(player) {
		out[fmt.Sprintf("%d:%s", entry.MusicID, entry.Difficulty)] = entry.Status
	}
	return out
}

func TestExtractSongProgressDifficultySchemeMatchesPlugin(t *testing.T) {
	oneBased := map[string]any{
		"_liveResults": []any{
			map[string]any{
				"_musicId": 100001,
				"_results": []any{
					map[string]any{"_liveDifficulty": 1, "_clearCount": 1},
					map[string]any{"_liveDifficulty": 2, "_comboRank": 1},
					map[string]any{"_liveDifficulty": 3, "_highScore": 100},
					map[string]any{"_liveDifficulty": 4, "_isAllPerfect": true},
				},
			},
		},
	}
	got := progressionStatuses(oneBased)
	for diff, want := range map[string]int{"easy": 1, "normal": 2, "hard": 1, "expert": 3} {
		key := fmt.Sprintf("100001:%s", diff)
		if got[key] != want {
			t.Fatalf("one-based %s = %d, want %d (all=%v)", diff, got[key], want, got)
		}
	}

	zeroBased := map[string]any{
		"_liveResults": []any{
			map[string]any{
				"_musicId": 100002,
				"_results": []any{
					map[string]any{"_liveDifficulty": 0, "_clearCount": 1},
					map[string]any{"_liveDifficulty": 1, "_comboRank": 1},
					map[string]any{"_liveDifficulty": 2, "_highScore": 100},
					map[string]any{"_liveDifficulty": 3, "_isAllPerfect": true},
				},
			},
		},
	}
	got = progressionStatuses(zeroBased)
	for diff, want := range map[string]int{"easy": 1, "normal": 2, "hard": 1, "expert": 3} {
		key := fmt.Sprintf("100002:%s", diff)
		if got[key] != want {
			t.Fatalf("zero-based %s = %d, want %d (all=%v)", diff, got[key], want, got)
		}
	}

	partialLive := map[string]any{
		"_liveResults": []any{
			map[string]any{
				"_musicId": 100003,
				"_results": []any{
					map[string]any{"_liveDifficulty": 1, "_clearCount": 1},
					map[string]any{"_liveDifficulty": 2, "_comboRank": 1},
					map[string]any{"_liveDifficulty": 3, "_highScore": 100},
				},
			},
		},
	}
	got = progressionStatuses(partialLive)
	for diff, want := range map[string]int{"easy": 1, "normal": 2, "hard": 1} {
		key := fmt.Sprintf("100003:%s", diff)
		if got[key] != want {
			t.Fatalf("partial live %s = %d, want %d (all=%v)", diff, got[key], want, got)
		}
	}
	if _, exists := got["100003:expert"]; exists {
		t.Fatalf("partial live list unexpectedly mapped expert: %v", got)
	}

	singleLive := map[string]any{
		"_liveResults": []any{
			map[string]any{
				"_musicId": 100004,
				"_results": []any{
					map[string]any{"_liveDifficulty": 1, "_clearCount": 1},
				},
			},
		},
	}
	got = progressionStatuses(singleLive)
	if got["100004:easy"] != 1 || len(got) != 1 {
		t.Fatalf("single live difficulty = %v, want easy only", got)
	}

	legacy := map[string]any{
		"_liveMusics": []any{
			map[string]any{
				"_liveMusicId": 100005,
				"_difficulties": []any{
					map[string]any{"_difficulty": 3, "_isCleared": true},
					map[string]any{"_difficulty": 2, "_highScore": 1000},
				},
			},
			map[string]any{
				"_liveMusicId": 100006,
				"_difficulties": []any{
					map[string]any{"_difficulty": 1, "_clearCount": 1},
				},
			},
			map[string]any{
				"_liveMusicId": 100007,
				"_difficulties": []any{
					map[string]any{"_difficulty": 1, "_clearCount": 1},
					map[string]any{"_difficulty": 2, "_highScore": 1000},
				},
			},
		},
	}
	got = progressionStatuses(legacy)
	if got["100005:expert"] != 1 || got["100005:hard"] != 1 {
		t.Fatalf("legacy [3,2] = %v", got)
	}
	if got["100006:normal"] != 1 || len(got) == 0 {
		t.Fatalf("legacy [1] = %v", got)
	}
	if _, exists := got["100006:easy"]; exists {
		t.Fatalf("legacy single difficulty 1 must be normal, got %v", got)
	}
	if got["100007:normal"] != 1 || got["100007:hard"] != 1 {
		t.Fatalf("legacy [1,2] = %v", got)
	}
	if _, exists := got["100007:easy"]; exists {
		t.Fatalf("legacy sparse difficulties must stay zero-based, got %v", got)
	}
}
