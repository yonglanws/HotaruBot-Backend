package service

import (
	"strconv"
	"testing"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

func TestBuildSaveProgressionCapsLargeCollections(t *testing.T) {
	player := map[string]any{}
	characters := make([]any, 0, maxProgressionCharacters+100)
	for i := 1; i <= maxProgressionCharacters+100; i++ {
		characters = append(characters, map[string]any{"_masterId": i, "_exp": i * 10})
	}
	player["_characters"] = characters

	songs := make([]any, 0, maxProgressionEntries+1001)
	topRatings := make([]any, 0, maxProgressionEntries+1001)
	for i := 1; i <= maxProgressionEntries+1001; i++ {
		songs = append(songs, map[string]any{
			"_liveMusicId": i, "_highScore": 1000 + i, "_highScoreRating": 12,
			"_expertClearedStatus": 10, "_expertHighScore": 1000 + i,
		})
		topRatings = append(topRatings, map[string]any{"_liveMusicId": i, "_rating": 12})
	}
	player["_liveMusics"] = songs
	player["_topHighScoreRatings"] = topRatings

	cards := make([]any, 0, maxSummaryIDs+500)
	supports := make([]any, 0, maxSummaryIDs+500)
	for i := 1; i <= maxSummaryIDs+500; i++ {
		cards = append(cards, map[string]any{"_masterId": i, "_exp": 10, "_awakeCount": 1, "_rank": 2})
		supports = append(supports, map[string]any{"_masterId": i, "_exp": 10, "_rank": 2})
	}
	player["_memberCards"] = cards
	player["_supportCards"] = supports

	arena := make(map[string]any, maxProgressionArenaBands+44)
	for i := 1; i <= maxProgressionArenaBands+44; i++ {
		arena[strconv.Itoa(i)] = map[string]any{"_rank": 1, "_lp": i}
	}
	player["_arenaRanks"] = arena

	missions := make([]any, 0, maxProgressionCategories+44)
	for i := 1; i <= maxProgressionCategories+44; i++ {
		missions = append(missions, map[string]any{"_bandId": i})
	}
	player["_missionLiveStages"] = missions

	memberIDs := make([]any, 10000)
	for i := range memberIDs {
		memberIDs[i] = i + 1
	}
	player["_lastLiveDeck"] = map[string]any{
		"_name": "overflow", "_memberCardIDs": memberIDs, "_supportCardIDs": memberIDs,
	}

	progression := buildSaveProgression(player, model.InventorySummary{})

	if len(progression.CharacterExps) > maxProgressionCharacters {
		t.Fatalf("characterExps=%d, want <= %d", len(progression.CharacterExps), maxProgressionCharacters)
	}
	if len(progression.SongProgress) > maxProgressionEntries {
		t.Fatalf("songProgress=%d, want <= %d", len(progression.SongProgress), maxProgressionEntries)
	}
	if len(progression.HighScores) > maxProgressionEntries || len(progression.SongHighScoreRatings) > maxProgressionEntries ||
		len(progression.TopHighScoreRatings) > maxProgressionEntries {
		t.Fatalf("song maps too large: highscores=%d ratings=%d top=%d",
			len(progression.HighScores), len(progression.SongHighScoreRatings), len(progression.TopHighScoreRatings))
	}
	if len(progression.MemberCards) > maxSummaryIDs || len(progression.SupportCards) > maxSummaryIDs {
		t.Fatalf("card lists too large: member=%d support=%d", len(progression.MemberCards), len(progression.SupportCards))
	}
	if len(progression.ArenaRanks) > maxProgressionArenaBands || len(progression.ArenaLP) > maxProgressionArenaBands {
		t.Fatalf("arena maps too large: ranks=%d lp=%d", len(progression.ArenaRanks), len(progression.ArenaLP))
	}
	if len(progression.MissionStageCounts) > maxProgressionCategories {
		t.Fatalf("missionStageCounts=%d, want <= %d", len(progression.MissionStageCounts), maxProgressionCategories)
	}
	if progression.Deck == nil || len(progression.Deck.MemberCardIDs) != 5 || len(progression.Deck.SupportCardIDs) != 5 {
		t.Fatalf("deck overflow was not bounded to five slots: %+v", progression.Deck)
	}
}

func TestBuildSaveProgressionCapsPointOnlyArenaBands(t *testing.T) {
	player := map[string]any{}
	rankOnly := make(map[string]any, 200)
	for i := 1; i <= 200; i++ {
		rankOnly[strconv.Itoa(i)] = map[string]any{"_rank": 1}
	}
	pointOnly := make(map[string]any, 600)
	for i := 101; i <= 700; i++ {
		pointOnly[strconv.Itoa(i)] = map[string]any{"_lp": i}
	}
	player["_arenaRanks"] = rankOnly
	player["_arenaPoints"] = pointOnly

	progression := buildSaveProgression(player, model.InventorySummary{})
	if len(progression.ArenaRanks) > maxProgressionArenaBands ||
		len(progression.ArenaLP) > maxProgressionArenaBands {
		t.Fatalf("arena maps too large: ranks=%d lp=%d", len(progression.ArenaRanks), len(progression.ArenaLP))
	}
	union := make(map[string]struct{}, len(progression.ArenaRanks)+len(progression.ArenaLP))
	for id := range progression.ArenaRanks {
		union[id] = struct{}{}
	}
	for id := range progression.ArenaLP {
		union[id] = struct{}{}
	}
	if len(union) > maxProgressionArenaBands {
		t.Fatalf("distinct arena bands=%d, want <= %d", len(union), maxProgressionArenaBands)
	}
}
