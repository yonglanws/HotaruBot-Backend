package service

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

var (
	songListKeys    = []string{"_liveMusics", "_liveMusicResults", "_liveResults", "_musicClearInfos", "_musicResults"}
	songSubListKeys = []string{"_difficulties", "_results", "_scores"}
	songIDKeys      = []string{"_liveMusicId", "_mLiveMusicId", "_musicId", "_masterId", "_id"}
	difficultyNames = []string{"easy", "normal", "hard", "expert"}
	difficultyKeys  = []string{"_difficulty", "_liveDifficulty"}
	ratingKeys      = []string{"_highScoreRating", "_highScoreRate", "_musicRate", "_songRate"}
	highScoreKeys   = []string{"_highScore", "highScore", "_highScoreOnEasy", "_highScoreEasy", "_highScoreOnNormal", "_highScoreNormal", "_highScoreOnHard", "_highScoreHard", "_highScoreOnExpert", "_highScoreExpert"}
)

// A verified save can decompress to 32 MiB, so every collection copied into
// the JSON progression response is capped independently of the input size.
// Real game saves contain a few hundred songs/cards and at most five bands.
const (
	maxProgressionEntries    = 5000
	maxProgressionCharacters = 500
	maxProgressionInputRows  = 50000
	maxProgressionSubRows    = 32
	maxProgressionDecks      = 200
	maxProgressionArenaBands = 256
	maxProgressionCategories = 256
)

func buildSaveProgression(player map[string]any, summary model.InventorySummary) model.SaveProgression {
	arenaRanks, arenaLP := extractArenaProgress(player)
	return model.SaveProgression{
		Region:               summary.Region,
		ProfileID:            summary.ProfileID,
		AccountID:            summary.AccountID,
		SHA256:               summary.SHA256,
		ImportedAt:           summary.ImportedAt,
		CharacterExps:        extractCharacterExps(player),
		SongProgress:         extractSongProgress(player),
		HighScores:           extractHighScores(player),
		TopHighScoreRatings:  extractTopHighScoreRatings(player),
		SongHighScoreRatings: extractSongHighScoreRatings(player),
		MemberCards:          extractOwnedCardsProgress(player, "_memberCards", true),
		SupportCards:         extractOwnedCardsProgress(player, "_supportCards", false),
		ArenaRanks:           arenaRanks,
		ArenaLP:              arenaLP,
		ArenaPresent:         hasArenaBlock(player),
		MissionStageCounts:   extractMissionStageCounts(player),
		Deck:                 extractDeckProgress(player),
	}
}

func extractDeckProgress(player map[string]any) *model.DeckProgress {
	rowToDeck := func(row map[string]any, source string) *model.DeckProgress {
		if row == nil {
			return nil
		}
		memberIDs := int64List(row["_memberCardIDs"], 5)
		supportIDs := int64List(row["_supportCardIDs"], 5)
		if len(memberIDs) == 0 {
			return nil
		}
		hasMember := false
		for _, id := range memberIDs {
			if id > 0 {
				hasMember = true
				break
			}
		}
		if !hasMember {
			return nil
		}
		// Keep five slots so card order and the center leader line up with the
		// game deck layout; missing supports stay zero.
		for len(memberIDs) < 5 {
			memberIDs = append(memberIDs, 0)
		}
		for len(supportIDs) < 5 {
			supportIDs = append(supportIDs, 0)
		}
		if len(memberIDs) > 5 {
			memberIDs = memberIDs[:5]
		}
		if len(supportIDs) > 5 {
			supportIDs = supportIDs[:5]
		}
		leader := scalarInt64(row["_leaderMemberCardId"])
		if leader <= 0 && source == "last_live" {
			leader = scalarInt64(player["_lastLiveDeckLeaderMemberCardId"])
		}
		if leader <= 0 && len(memberIDs) > 2 {
			leader = memberIDs[2]
		}
		return &model.DeckProgress{
			Name:               strings.TrimSpace(scalarString(row["_name"])),
			MemberCardIDs:      memberIDs,
			SupportCardIDs:     supportIDs,
			LeaderMemberCardID: leader,
			Source:             source,
		}
	}
	if last, ok := player["_lastLiveDeck"].(map[string]any); ok {
		if deck := rowToDeck(last, "last_live"); deck != nil {
			return deck
		}
	}
	decks, _ := player["_decks"].([]any)
	var first *model.DeckProgress
	for index, item := range decks {
		if index >= maxProgressionDecks {
			break
		}
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		deck := rowToDeck(row, "main")
		if deck == nil {
			continue
		}
		if scalarInt64(row["_id"]) == 1 {
			return deck
		}
		if first == nil {
			first = deck
		}
	}
	return first
}

func int64List(value any, limit int) []int64 {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	out := make([]int64, 0, len(items))
	for _, item := range items {
		out = append(out, scalarInt64(item))
	}
	return out
}

func firstPresent(row map[string]any, keys ...string) any {
	for _, key := range keys {
		if v, ok := row[key]; ok && v != nil {
			return v
		}
	}
	return nil
}

func extractCharacterExps(player map[string]any) map[string]int64 {
	out := make(map[string]int64)
	entries, ok := player["_characters"].([]any)
	if !ok {
		return out
	}
	for index, item := range entries {
		if index >= maxProgressionInputRows {
			break
		}
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		cid := scalarInt64(row["_masterId"])
		if cid <= 0 {
			continue
		}
		exp := scalarInt64(row["_exp"])
		key := strconv.FormatInt(cid, 10)
		prev, exists := out[key]
		if !exists && len(out) >= maxProgressionCharacters {
			continue
		}
		if !exists || exp > prev {
			out[key] = exp
		}
	}
	return out
}

func numericDifficulty(raw any) (int, bool) {
	switch v := raw.(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil && n >= 0 && n <= 4 {
			return int(n), true
		}
	case float64:
		if n := int(v); v == float64(n) && n >= 0 && n <= 4 {
			return n, true
		}
	case int64:
		if v >= 0 && v <= 4 {
			return int(v), true
		}
	case int:
		if v >= 0 && v <= 4 {
			return v, true
		}
	}
	return 0, false
}

// subListOneBased mirrors the plugin's _difficulty_scheme so nested old-format
// save rows map to the same difficulties in cloud progression responses:
// explicit 0 means zero-based, explicit 4 means one-based, numeric
// _liveDifficulty rows default one-based and legacy _difficulty rows default
// zero-based when 0/4 is absent.
func subListOneBased(subList []any) bool {
	hasValue, hasZero, hasFour, hasLive := false, false, false, false
	for index, item := range subList {
		if index >= maxProgressionSubRows {
			break
		}
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		raw := firstPresent(row, difficultyKeys...)
		n, ok := numericDifficulty(raw)
		if !ok {
			continue
		}
		hasValue = true
		switch n {
		case 0:
			hasZero = true
		case 4:
			hasFour = true
		}
		if row["_difficulty"] == nil && row["_liveDifficulty"] != nil {
			hasLive = true
		}
	}
	if !hasValue || hasZero {
		return false
	}
	if hasFour {
		return true
	}
	return hasLive
}

func resolveDifficultyWithScheme(raw any, index int, oneBased bool) string {
	switch v := raw.(type) {
	case bool:
		return ""
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return resolveDifficultyIntScheme(int(n), oneBased)
		}
		return ""
	case float64:
		return resolveDifficultyIntScheme(int(v), oneBased)
	case int64:
		return resolveDifficultyIntScheme(int(v), oneBased)
	case int:
		return resolveDifficultyIntScheme(v, oneBased)
	default:
		return resolveDifficulty(raw, index)
	}
}

func resolveDifficultyIntScheme(n int, oneBased bool) string {
	if n == 0 {
		return "easy"
	}
	if n == 4 {
		return "expert"
	}
	if n >= 1 && n <= 3 {
		if oneBased {
			return difficultyNames[n-1]
		}
		return difficultyNames[n]
	}
	return ""
}

func resolveDifficulty(raw any, index int) string {
	switch v := raw.(type) {
	case bool:
		return ""
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return resolveDifficultyInt(int(n))
		}
		return ""
	case float64:
		return resolveDifficultyInt(int(v))
	case int64:
		return resolveDifficultyInt(int(v))
	case int:
		return resolveDifficultyInt(v)
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "easy", "1":
			return "easy"
		case "normal", "2":
			return "normal"
		case "hard", "3":
			return "hard"
		case "expert", "4":
			return "expert"
		default:
			return ""
		}
	default:
		if index >= 0 && index <= 3 {
			return resolveDifficultyInt(index)
		}
		return ""
	}
}

// clearedStatusRank maps the game's LiveClearedStatus enum onto the compact
// 0..3 scale used by the bot.  Failure (5) is not cleared; 15 is an assisted
// Full Combo and counts as cleared, matching the official site extractor.
func clearedStatusRank(raw any) int {
	n := scalarInt64(raw)
	switch {
	case n >= 30:
		return 3
	case n >= 20:
		return 2
	case n >= 10:
		return 1
	default:
		return 0
	}
}

func resolveDifficultyInt(n int) string {
	switch n {
	case 0:
		return "easy"
	case 1:
		return "normal"
	case 2:
		return "hard"
	case 3, 4:
		return "expert"
	default:
		return ""
	}
}

func isTrueBool(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

func songRowStatus(row map[string]any) int {
	if isTrueBool(row["_isAllPerfect"]) || isTrueBool(row["isAllPerfect"]) {
		return 3
	}
	if scalarInt64(firstPresent(row, "_allPerfectCount", "allPerfectCount")) > 0 {
		return 3
	}
	if scalarInt64(firstPresent(row, "_comboRank", "comboRank")) >= 2 {
		return 3
	}
	if isTrueBool(row["_isFullCombo"]) || isTrueBool(row["isFullCombo"]) {
		return 2
	}
	if scalarInt64(firstPresent(row, "_fullComboCount", "fullComboCount")) > 0 {
		return 2
	}
	if scalarInt64(firstPresent(row, "_comboRank", "comboRank")) == 1 {
		return 2
	}
	if isTrueBool(row["_isCleared"]) || isTrueBool(row["isCleared"]) {
		return 1
	}
	if scalarInt64(firstPresent(row, "_clearCount", "clearCount")) > 0 {
		return 1
	}
	if scalarInt64(firstPresent(row, "_highScore", "highScore")) > 0 {
		return 1
	}
	return 0
}

func extractSongProgress(player map[string]any) []model.SongProgressEntry {
	type key struct {
		musicID    int64
		difficulty string
	}
	best := make(map[key]int)
	put := func(musicID int64, diff string, status int) {
		if musicID <= 0 || diff == "" || status <= 0 {
			return
		}
		k := key{musicID: musicID, difficulty: diff}
		if _, exists := best[k]; !exists && len(best) >= maxProgressionEntries {
			return
		}
		if status > best[k] {
			best[k] = status
		}
	}
	rowsSeen := 0
	for _, listKey := range songListKeys {
		entries, ok := player[listKey].([]any)
		if !ok {
			continue
		}
		for _, item := range entries {
			if rowsSeen >= maxProgressionInputRows {
				break
			}
			rowsSeen++
			row, ok := item.(map[string]any)
			if !ok {
				continue
			}
			songID := scalarInt64(firstPresent(row, songIDKeys...))
			if songID <= 0 {
				continue
			}
			// The live save stores one row per song with a status field for
			// each difficulty (for example _expertClearedStatus: 10/15/20/30).
			for _, diff := range difficultyNames {
				raw := firstPresent(row,
					"_"+diff+"ClearedStatus", diff+"ClearedStatus",
					"_"+diff+"ClearStatus", diff+"ClearStatus")
				if raw == nil {
					continue
				}
				put(songID, diff, clearedStatusRank(raw))
			}
			var subList []any
			for _, subKey := range songSubListKeys {
				if candidate, ok := row[subKey].([]any); ok {
					subList = candidate
					break
				}
			}
			if subList != nil {
				oneBased := subListOneBased(subList)
				for idx, subItem := range subList {
					if idx >= maxProgressionSubRows {
						break
					}
					subRow, ok := subItem.(map[string]any)
					if !ok {
						continue
					}
					diff := resolveDifficultyWithScheme(firstPresent(subRow, difficultyKeys...), idx, oneBased)
					if diff != "" {
						put(songID, diff, songRowStatus(subRow))
					}
					for _, name := range difficultyNames {
						raw := firstPresent(subRow,
							"_"+name+"ClearedStatus", name+"ClearedStatus")
						if raw != nil {
							put(songID, name, clearedStatusRank(raw))
						}
					}
				}
			} else {
				diff := resolveDifficulty(firstPresent(row, difficultyKeys...), -1)
				if diff != "" {
					put(songID, diff, songRowStatus(row))
				}
			}
		}
	}
	out := make([]model.SongProgressEntry, 0, len(best))
	for k, status := range best {
		out = append(out, model.SongProgressEntry{
			MusicID:    k.musicID,
			Difficulty: k.difficulty,
			Status:     status,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].MusicID != out[j].MusicID {
			return out[i].MusicID < out[j].MusicID
		}
		return out[i].Difficulty < out[j].Difficulty
	})
	return out
}

func extractHighScores(player map[string]any) map[string]int64 {
	out := make(map[string]int64)
	consider := func(songID int64, row map[string]any) {
		var best int64
		for _, k := range highScoreKeys {
			if v := scalarInt64(row[k]); v > best {
				best = v
			}
		}
		if best > 0 {
			sk := strconv.FormatInt(songID, 10)
			if _, exists := out[sk]; !exists && len(out) >= maxProgressionEntries {
				return
			}
			if best > out[sk] {
				out[sk] = best
			}
		}
	}
	rowsSeen := 0
	for _, listKey := range songListKeys {
		entries, ok := player[listKey].([]any)
		if !ok {
			continue
		}
		for _, item := range entries {
			if rowsSeen >= maxProgressionInputRows {
				break
			}
			rowsSeen++
			row, ok := item.(map[string]any)
			if !ok {
				continue
			}
			songID := scalarInt64(firstPresent(row, songIDKeys...))
			if songID <= 0 {
				continue
			}
			consider(songID, row)
			for _, subKey := range songSubListKeys {
				subList, ok := row[subKey].([]any)
				if !ok {
					continue
				}
				for index, subItem := range subList {
					if index >= maxProgressionSubRows {
						break
					}
					if subRow, ok := subItem.(map[string]any); ok {
						consider(songID, subRow)
					}
				}
			}
		}
	}
	return out
}

func extractTopHighScoreRatings(player map[string]any) map[string]int64 {
	out := make(map[string]int64)
	entries, ok := player["_topHighScoreRatings"].([]any)
	if !ok {
		return out
	}
	keys := append(append([]string(nil), ratingKeys...), "_rating")
	for index, item := range entries {
		if index >= maxProgressionInputRows {
			break
		}
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		songID := scalarInt64(firstPresent(row, "_mstLiveMusicId", "_liveMusicId", "_musicId", "_masterId"))
		rating := scalarInt64(firstPresent(row, keys...))
		if songID > 0 && rating > 0 {
			sk := strconv.FormatInt(songID, 10)
			if _, exists := out[sk]; !exists && len(out) >= maxProgressionEntries {
				continue
			}
			if rating > out[sk] {
				out[sk] = rating
			}
		}
	}
	return out
}

func extractSongHighScoreRatings(player map[string]any) map[string]int64 {
	out := make(map[string]int64)
	rowsSeen := 0
	for _, listKey := range songListKeys {
		entries, ok := player[listKey].([]any)
		if !ok {
			continue
		}
		for _, item := range entries {
			if rowsSeen >= maxProgressionInputRows {
				break
			}
			rowsSeen++
			row, ok := item.(map[string]any)
			if !ok {
				continue
			}
			songID := scalarInt64(firstPresent(row, songIDKeys...))
			if songID <= 0 {
				continue
			}
			rating := scalarInt64(firstPresent(row, ratingKeys...))
			for _, subKey := range songSubListKeys {
				if subList, ok := row[subKey].([]any); ok {
					for index, subItem := range subList {
						if index >= maxProgressionSubRows {
							break
						}
						if subRow, ok := subItem.(map[string]any); ok {
							if subRating := scalarInt64(firstPresent(subRow, ratingKeys...)); subRating > rating {
								rating = subRating
							}
						}
					}
					break
				}
			}
			if rating > 0 {
				sk := strconv.FormatInt(songID, 10)
				if _, exists := out[sk]; !exists && len(out) >= maxProgressionEntries {
					continue
				}
				if rating > out[sk] {
					out[sk] = rating
				}
			}
		}
	}
	return out
}

func extractOwnedCardsProgress(player map[string]any, key string, withAwake bool) []model.OwnedCardProgress {
	entries, ok := player[key].([]any)
	if !ok {
		return []model.OwnedCardProgress{}
	}
	byID := make(map[int64]model.OwnedCardProgress)
	for index, item := range entries {
		if index >= maxProgressionInputRows {
			break
		}
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		masterID := scalarInt64(firstPresent(row, "_masterId", "_id"))
		if masterID <= 0 {
			continue
		}
		if _, exists := byID[masterID]; !exists && len(byID) >= maxSummaryIDs {
			continue
		}
		exp := scalarInt64(row["_exp"])
		awake := 0
		if withAwake {
			awake = int(scalarInt64(row["_awakeCount"]))
		}
		rank := int(scalarInt64(row["_rank"]))
		if prev, exists := byID[masterID]; exists {
			if exp > prev.Exp {
				prev.Exp = exp
			}
			if awake > prev.Awake {
				prev.Awake = awake
			}
			if rank > prev.Rank {
				prev.Rank = rank
			}
			byID[masterID] = prev
		} else {
			byID[masterID] = model.OwnedCardProgress{
				MasterID: masterID,
				Exp:      exp,
				Awake:    awake,
				Rank:     rank,
			}
		}
	}
	out := make([]model.OwnedCardProgress, 0, len(byID))
	for _, card := range byID {
		out = append(out, card)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MasterID < out[j].MasterID })
	return out
}

func hasArenaBlock(player map[string]any) bool {
	for k := range player {
		if strings.Contains(strings.ToLower(k), "arena") {
			return true
		}
	}
	return false
}

func extractArenaProgress(player map[string]any) (map[string]int64, map[string]int64) {
	ranks := make(map[string]int64)
	points := make(map[string]int64)
	seenBands := make(map[string]struct{})
	take := func(row map[string]any, bandHint string) {
		bandID := scalarInt64(firstPresent(row, "_bandId", "_bandID", "_band", "_leagueId", "_arenaLeagueId", "_masterId"))
		if bandID <= 0 && bandHint != "" {
			bandID = scalarInt64(bandHint)
		}
		if bandID <= 0 {
			return
		}
		bk := strconv.FormatInt(bandID, 10)
		if _, exists := seenBands[bk]; !exists {
			if len(seenBands) >= maxProgressionArenaBands {
				return
			}
			seenBands[bk] = struct{}{}
		}
		rank := scalarInt64(firstPresent(row, "_rank", "_rankId", "_arenaRank", "_arenaRankId", "_leagueRank", "_tier", "_grade"))
		val := scalarInt64(firstPresent(row, "_lp", "_point", "_arenaPoint", "_leaguePoint", "_ap", "_arenaAp", "_gekisouPoint"))
		if rank > 0 && rank > ranks[bk] {
			ranks[bk] = rank
		}
		if val > points[bk] {
			points[bk] = val
		}
	}
	// Iterate map keys in sorted order so the 256-band and input-row caps never
	// select a different subset of bands across identical requests.
	keys := make([]string, 0, len(player))
	for key := range player {
		if strings.Contains(strings.ToLower(key), "arena") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	arenaKeys := 0
	for _, key := range keys {
		value := player[key]
		if arenaKeys >= maxProgressionArenaBands {
			break
		}
		arenaKeys++
		switch v := value.(type) {
		case []any:
			for index, item := range v {
				if index >= maxProgressionInputRows {
					break
				}
				if row, ok := item.(map[string]any); ok {
					take(row, "")
				}
			}
		case map[string]any:
			take(v, "")
			inner := make([]string, 0, len(v))
			for bandKey := range v {
				inner = append(inner, bandKey)
			}
			sort.Strings(inner)
			for _, bandKey := range inner {
				if row, ok := v[bandKey].(map[string]any); ok {
					take(row, bandKey)
				}
			}
		}
	}
	return ranks, points
}

func extractMissionStageCounts(player map[string]any) map[string]int {
	counts := make(map[string]int)
	entries, ok := player["_missionLiveStages"].([]any)
	if !ok {
		return counts
	}
	for index, item := range entries {
		if index >= maxProgressionInputRows {
			break
		}
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		bandID := scalarInt64(firstPresent(row, "_bandId", "_bandID"))
		if bandID < 0 {
			bandID = 0
		}
		bk := strconv.FormatInt(bandID, 10)
		if _, exists := counts[bk]; !exists && len(counts) >= maxProgressionCategories {
			continue
		}
		counts[bk]++
	}
	return counts
}
