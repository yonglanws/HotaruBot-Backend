package service

import (
	"encoding/json"
	"testing"
)

func TestExtractSongProgressLiveSaveShape(t *testing.T) {
	player := map[string]any{
		"_liveMusicResults": []any{
			map[string]any{
				"_mLiveMusicId":        json.Number("100001"),
				"_easyClearedStatus":   json.Number("0"),
				"_normalClearedStatus": json.Number("10"),
				"_hardClearedStatus":   json.Number("15"),
				"_expertClearedStatus": json.Number("20"),
				"_highScoreOnExpert":   json.Number("900000"),
			},
			map[string]any{
				"_mLiveMusicId":        json.Number("100002"),
				"_easyClearedStatus":   json.Number("0"),
				"_normalClearedStatus": json.Number("0"),
				"_hardClearedStatus":   json.Number("0"),
				"_expertClearedStatus": json.Number("30"),
				"_highScoreOnExpert":   json.Number("1000000"),
			},
			map[string]any{
				"_mLiveMusicId":        json.Number("100003"),
				"_easyClearedStatus":   json.Number("0"),
				"_normalClearedStatus": json.Number("0"),
				"_hardClearedStatus":   json.Number("0"),
				"_expertClearedStatus": json.Number("5"),
			},
		},
	}
	got := extractSongProgress(player)
	want := map[string]int{
		"100001:normal": 1,
		"100001:hard":   1, // assisted FC counts as cleared
		"100001:expert": 2,
		"100002:expert": 3,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entries %+v, want %d", len(got), got, len(want))
	}
	for _, entry := range got {
		key := entry.Difficulty
		if entry.MusicID == 100001 {
			key = "100001:" + key
		} else if entry.MusicID == 100002 {
			key = "100002:" + key
		}
		if want[key] != entry.Status {
			t.Errorf("%s status = %d, want %d", key, entry.Status, want[key])
		}
	}
	scores := extractHighScores(player)
	if scores["100001"] != 900000 || scores["100002"] != 1000000 {
		t.Fatalf("high scores = %+v", scores)
	}
}

func TestExtractDeckProgressFallsBackToMainDeck(t *testing.T) {
	player := map[string]any{
		"_lastLiveDeck":                   []any{},
		"_lastLiveDeckLeaderMemberCardId": json.Number("0"),
		"_decks": []any{
			map[string]any{
				"_id":            json.Number("2"),
				"_name":          "Sub",
				"_memberCardIDs": []any{json.Number("9")},
			},
			map[string]any{
				"_id":                      json.Number("1"),
				"_name":                    "Main",
				"_memberCardIDs":           []any{json.Number("101"), json.Number("102"), json.Number("103")},
				"_supportCardIDs":          []any{json.Number("201"), json.Number("202")},
				"_performanceOrderIndexes": []any{},
			},
		},
	}
	deck := extractDeckProgress(player)
	if deck == nil {
		t.Fatal("expected deck")
	}
	if deck.Name != "Main" || deck.Source != "main" || len(deck.MemberCardIDs) != 5 || len(deck.SupportCardIDs) != 5 || deck.SupportCardIDs[2] != 0 {
		t.Fatalf("unexpected deck: %+v", deck)
	}
	if deck.MemberCardIDs[0] != 101 || deck.MemberCardIDs[1] != 102 || deck.MemberCardIDs[2] != 103 {
		t.Fatalf("unexpected member ids: %+v", deck.MemberCardIDs)
	}
	if deck.LeaderMemberCardID != 103 {
		t.Fatalf("leader = %d, want 103", deck.LeaderMemberCardID)
	}

	player["_lastLiveDeck"] = map[string]any{
		"_name":           "Live",
		"_memberCardIDs":  []any{json.Number("301"), json.Number("302")},
		"_supportCardIDs": []any{json.Number("401")},
	}
	player["_lastLiveDeckLeaderMemberCardId"] = json.Number("301")
	live := extractDeckProgress(player)
	if live == nil || live.Source != "last_live" || live.LeaderMemberCardID != 301 || len(live.MemberCardIDs) != 5 {
		t.Fatalf("unexpected live deck: %+v", live)
	}
	if extractDeckProgress(map[string]any{"_decks": []any{map[string]any{"_name": "empty"}}}) != nil {
		t.Fatal("empty decks should not produce deck progress")
	}
}
