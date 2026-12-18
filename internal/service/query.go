package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

// profileNegativeTTL keeps a definitive profile 404 for a short window so a
// repeat lookup of the same missing ID does not hit upstream again. Only 404
// is remembered; 401/403/429/5xx and transport failures keep their normal,
// uncached behavior.
const profileNegativeTTL = 20 * time.Second

// ValidationError is a caller mistake (HTTP 400), not an upstream failure.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	if e.Field == "" {
		return e.Message
	}
	return e.Field + ": " + e.Message
}

func normalizeProfile(region, profileID string) (string, string, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return "", "", &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	id := strings.TrimSpace(profileID)
	if strings.HasPrefix(id, "#") {
		id = strings.TrimSpace(strings.TrimPrefix(id, "#"))
	}
	if !model.ValidateProfileID(r, id) {
		return "", "", &ValidationError{Field: "profileId", Message: "is not a valid " + r + " profile id"}
	}
	return r, id, nil
}

func (s *Service) Profile(ctx context.Context, region, profileID string) (model.Profile, error) {
	r, id, err := normalizeProfile(region, profileID)
	if err != nil {
		return model.Profile{}, err
	}
	key := cache.Key("profile", r, id)
	payload, err := s.cache.FetchJSONWithNegative(ctx, key, s.cfg.CacheTTLProfile, profileNegativeTTL,
		func(ctx context.Context) ([]byte, error) {
			raw, err := s.upstream.Profile(ctx, r, id)
			if err != nil {
				return nil, err
			}
			// Validate before publishing to L1/L2 so a malformed or wrong-profile
			// 200 response is never cached for the full profile TTL.
			if _, err := parseProfile(raw, r, id); err != nil {
				return nil, err
			}
			return raw, nil
		},
		upstream.IsNotFound,
	)
	if err != nil {
		return model.Profile{}, err
	}
	return parseProfile(payload, r, id)
}

func (s *Service) Profiles(ctx context.Context, region string, accountIDs []string) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	cleaned := make([]string, 0, min(len(accountIDs), 100))
	seen := make(map[string]struct{}, min(len(accountIDs), 100))
	for _, raw := range accountIDs {
		id := strings.TrimSpace(raw)
		if strings.HasPrefix(id, "#") {
			id = strings.TrimSpace(strings.TrimPrefix(id, "#"))
		}
		if id == "" {
			continue
		}
		if !model.ValidateProfileID(r, id) {
			return nil, &ValidationError{Field: "accountIds", Message: "contains an invalid " + r + " profile id"}
		}
		if _, exists := seen[id]; exists {
			continue
		}
		if len(cleaned) >= 100 {
			return nil, &ValidationError{Field: "accountIds", Message: "at most 100 values"}
		}
		seen[id] = struct{}{}
		cleaned = append(cleaned, id)
	}
	if len(cleaned) == 0 {
		return nil, &ValidationError{Field: "accountIds", Message: "at least one accountId is required"}
	}
	// Canonicalize order so [a,b] and [b,a] share one cache entry and the
	// upstream response always matches the key it was cached under.
	sort.Strings(cleaned)
	key := cache.Key("profiles", r, strings.Join(cleaned, ","))
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.CacheTTLProfile, func(ctx context.Context) ([]byte, error) {
		return s.upstream.Profiles(ctx, r, cleaned)
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

func (s *Service) Favorites(ctx context.Context, region, playerID string) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	playerID = strings.TrimSpace(playerID)
	if playerID == "" {
		return nil, &ValidationError{Field: "playerId", Message: "is required"}
	}
	if !model.ValidPlayerID(playerID) {
		return nil, &ValidationError{Field: "playerId", Message: "is invalid"}
	}
	key := cache.Key("favorites", r, playerID)
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.CacheTTLProfile, func(ctx context.Context) ([]byte, error) {
		return s.upstream.Favorites(ctx, r, playerID)
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

func (s *Service) ProfileCard(ctx context.Context, region, profileID string, page int) ([]byte, error) {
	r, id, err := normalizeProfile(region, profileID)
	if err != nil {
		return nil, err
	}
	if page < 1 || page > 50 {
		return nil, &ValidationError{Field: "page", Message: "must be between 1 and 50"}
	}
	key := cache.Key("card", r, id, fmt.Sprintf("%d", page))
	payload, _, err := s.cache.FetchBytes(ctx, key, s.cfg.CacheTTLCard, "image/png", func(ctx context.Context) ([]byte, error) {
		raw, err := s.upstream.ProfileCard(ctx, r, id, page)
		if err != nil {
			return nil, err
		}
		// Reject a non-PNG 200 before FetchBytes can store it in L1/L2 for the
		// full card TTL (HTTPClient already validates transport responses;
		// this also guards providers wrapped by tests or other callers).
		if !upstream.ValidPNG(raw) {
			return nil, &upstream.Error{
				Status:   http.StatusBadGateway,
				Code:     "invalid_response",
				Message:  "upstream returned invalid PNG",
				Upstream: "profile-card",
			}
		}
		return raw, nil
	})
	return payload, err
}

func (s *Service) EventRanking(ctx context.Context, region string, eventID int64, ranks []int) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	if eventID <= 0 {
		return nil, &ValidationError{Field: "eventId", Message: "must be positive"}
	}
	if len(ranks) == 0 {
		ranks = []int{1, 10, 100}
	}
	if len(ranks) > 100 {
		return nil, &ValidationError{Field: "ranks", Message: "at most 100 values"}
	}
	for _, rank := range ranks {
		if rank <= 0 {
			return nil, &ValidationError{Field: "ranks", Message: "every value must be positive"}
		}
	}
	// Canonicalize order and drop duplicates so [10,1,100], [1,10,100] and
	// [1,1,10,100] share one cache entry and the upstream response always matches
	// the key it was cached under. Upstream returns one entry per rank with its
	// own "rank" field, so neither order nor duplicates matter to callers.
	ranks = canonicalRanks(ranks)
	key := cache.Key("event", r, fmt.Sprintf("%d", eventID), joinInts(ranks))
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.CacheTTLEvent, func(ctx context.Context) ([]byte, error) {
		return s.upstream.EventRanking(ctx, r, eventID, ranks)
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

func (s *Service) ChallengeRanking(ctx context.Context, region string, challengeMusicID int64) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	if challengeMusicID <= 0 {
		return nil, &ValidationError{Field: "challengeMusicId", Message: "must be positive"}
	}
	key := cache.Key("challenge-ranking", r, fmt.Sprintf("%d", challengeMusicID))
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.CacheTTLEvent, func(ctx context.Context) ([]byte, error) {
		return s.upstream.ChallengeRanking(ctx, r, challengeMusicID)
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

func (s *Service) ChallengeTotalRanking(ctx context.Context, region string, eventID int64) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	if eventID <= 0 {
		return nil, &ValidationError{Field: "eventId", Message: "must be positive"}
	}
	key := cache.Key("challenge-total-ranking", r, fmt.Sprintf("%d", eventID))
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.CacheTTLEvent, func(ctx context.Context) ([]byte, error) {
		return s.upstream.ChallengeTotalRanking(ctx, r, eventID)
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

func (s *Service) MusicRanking(ctx context.Context, region string, musicID int64) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	if musicID <= 0 {
		return nil, &ValidationError{Field: "musicId", Message: "must be positive"}
	}
	id := fmt.Sprintf("%d", musicID)
	key := cache.Key("music-ranking", r, id)
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.CacheTTLEvent, func(ctx context.Context) ([]byte, error) {
		return s.upstream.MusicRanking(ctx, r, musicID)
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

func (s *Service) ArenaRanking(ctx context.Context, region string, seasonID, rankingStart, rankingEnd int64, bandID *int64) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	if seasonID <= 0 {
		return nil, &ValidationError{Field: "seasonId", Message: "must be positive"}
	}
	if rankingStart <= 0 {
		return nil, &ValidationError{Field: "rankingStart", Message: "must be positive"}
	}
	if rankingEnd < rankingStart || rankingEnd-rankingStart >= 100 {
		return nil, &ValidationError{Field: "rankingEnd", Message: "must be at least rankingStart and less than 100 positions after it"}
	}
	bandKey := "omitted"
	if bandID != nil {
		if *bandID < 0 {
			return nil, &ValidationError{Field: "bandId", Message: "must not be negative"}
		}
		bandKey = fmt.Sprintf("%d", *bandID)
	}
	key := cache.Key("arena-ranking", r, fmt.Sprintf("%d", seasonID),
		fmt.Sprintf("%d", rankingStart), fmt.Sprintf("%d", rankingEnd), bandKey)
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.CacheTTLEvent, func(ctx context.Context) ([]byte, error) {
		return s.upstream.ArenaRanking(ctx, r, seasonID, rankingStart, rankingEnd, bandID)
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

func (s *Service) EventDeck(ctx context.Context, region string, eventID int64, playerID string) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	if eventID <= 0 {
		return nil, &ValidationError{Field: "eventId", Message: "must be positive"}
	}
	playerID = strings.TrimSpace(playerID)
	if playerID == "" {
		return nil, &ValidationError{Field: "playerId", Message: "is required"}
	}
	if !model.ValidPlayerID(playerID) {
		return nil, &ValidationError{Field: "playerId", Message: "is invalid"}
	}
	key := cache.Key("deck", r, fmt.Sprintf("%d", eventID), playerID)
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.CacheTTLProfile, func(ctx context.Context) ([]byte, error) {
		return s.upstream.EventDeck(ctx, r, eventID, playerID)
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

func (s *Service) ArenaDeckTrend(ctx context.Context, region string, seasonID, musicID int64) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	if seasonID <= 0 {
		return nil, &ValidationError{Field: "seasonId", Message: "must be positive"}
	}
	if musicID <= 0 {
		return nil, &ValidationError{Field: "musicId", Message: "must be positive"}
	}
	key := cache.Key("arena-deck-trend", r, fmt.Sprintf("%d", seasonID), fmt.Sprintf("%d", musicID))
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.CacheTTLEvent, func(ctx context.Context) ([]byte, error) {
		return s.upstream.ArenaDeckTrend(ctx, r, seasonID, musicID)
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

func (s *Service) Circle(ctx context.Context, region, circleID string) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	circleID = strings.TrimSpace(circleID)
	if circleID == "" {
		return nil, &ValidationError{Field: "circleId", Message: "is required"}
	}
	if !validCircleID(circleID) {
		return nil, &ValidationError{Field: "circleId", Message: "must be 1 to 24 ASCII digits"}
	}
	key := cache.Key("circle", r, circleID)
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.CacheTTLProfile, func(ctx context.Context) ([]byte, error) {
		return s.upstream.Circle(ctx, r, circleID)
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

func (s *Service) CircleSearch(ctx context.Context, region, name string) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, &ValidationError{Field: "name", Message: "is required"}
	}
	if utf8.RuneCountInString(name) > 100 {
		return nil, &ValidationError{Field: "name", Message: "must be at most 100 characters"}
	}
	if strings.ContainsAny(name, "/\r\n") {
		return nil, &ValidationError{Field: "name", Message: "must not contain / or line breaks"}
	}
	if name == "." || name == ".." {
		return nil, &ValidationError{Field: "name", Message: "must not be a dot path segment"}
	}
	key := cache.Key("circle-search", r, name)
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.CacheTTLEvent, func(ctx context.Context) ([]byte, error) {
		return s.upstream.CircleSearch(ctx, r, name)
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

// validCircleID accepts the numeric circle identifier used as one URL path
// segment: 1 to 24 ASCII digits.
func validCircleID(value string) bool {
	if value == "" || len(value) > 24 {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (s *Service) GachaRates(ctx context.Context, region string, gachaID int64) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	if gachaID <= 0 {
		return nil, &ValidationError{Field: "gachaId", Message: "must be positive"}
	}
	key := cache.Key("gacha", r, fmt.Sprintf("%d", gachaID))
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.CacheTTLGacha, func(ctx context.Context) ([]byte, error) {
		return s.upstream.GachaRates(ctx, r, gachaID)
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

func (s *Service) Announcements(ctx context.Context, region, tab string) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	tab = strings.ToUpper(strings.TrimSpace(tab))
	if tab == "" {
		tab = "ALL"
	}
	switch tab {
	case "ALL", "OPENING_EVENTS", "BUG":
	default:
		return nil, &ValidationError{Field: "tab", Message: "must be ALL, OPENING_EVENTS or BUG"}
	}
	key := cache.Key("announcements", r, tab)
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.CacheTTLAnnouncement, func(ctx context.Context) ([]byte, error) {
		return s.upstream.Announcements(ctx, r, tab)
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

func parseProfile(payload []byte, region, profileID string) (model.Profile, error) {
	var envelope struct {
		PlayerProfile json.RawMessage `json:"playerProfile"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return model.Profile{}, &upstream.Error{Status: 502, Code: "protocol", Message: "profile response is not JSON", Upstream: "upstream"}
	}
	raw := payload
	if len(envelope.PlayerProfile) > 0 {
		raw = envelope.PlayerProfile
	}
	var body struct {
		ID            string              `json:"id"`
		ProfileID     string              `json:"profileId"`
		Name          string              `json:"name"`
		RankExp       model.FlexibleInt64 `json:"rankExp"`
		LastUpdatedAt model.FlexibleInt64 `json:"lastUpdatedAt"`
		ProfileCard   struct {
			Slot         int      `json:"slot"`
			Name         string   `json:"name"`
			ThumbnailURL []string `json:"thumbnailUrl"`
		} `json:"profileCard"`
		FavoriteMemberCard struct {
			CardID                model.FlexibleInt64 `json:"cardId"`
			Exp                   model.FlexibleInt64 `json:"exp"`
			AwakeCount            int                 `json:"awakeCount"`
			CardRank              int                 `json:"cardRank"`
			LiveSkillLevel        int                 `json:"liveSkillLevel"`
			PerformanceSkillLevel int                 `json:"performanceSkillLevel"`
		} `json:"favoriteMemberCard"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return model.Profile{}, &upstream.Error{Status: 502, Code: "protocol", Message: "cannot decode playerProfile", Upstream: "upstream"}
	}
	if body.ProfileID == "" && body.ID == "" && body.Name == "" {
		return model.Profile{}, &upstream.Error{Status: 404, Code: "not_found", Message: "profile not found or not public", Upstream: "upstream"}
	}
	if body.ProfileID != "" && strings.TrimSpace(body.ProfileID) != profileID {
		// A cache entry keyed by one profile ID must never hold another
		// profile's metadata; treat a mismatched response as malformed.
		return model.Profile{}, &upstream.Error{Status: 502, Code: "protocol", Message: "profile response does not match the requested profile", Upstream: "upstream"}
	}
	playerID := body.ID
	if playerID == "" {
		playerID = profileID
	}
	publicID := body.ProfileID
	if publicID == "" {
		publicID = profileID
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = "玩家 " + publicID
	}
	pages := len(body.ProfileCard.ThumbnailURL)
	return model.Profile{
		Region:        region,
		ProfileID:     publicID,
		PlayerID:      playerID,
		Name:          name,
		RankExp:       int64(body.RankExp),
		LastUpdatedAt: int64(body.LastUpdatedAt),
		ProfileCard: model.ProfileCard{
			Slot:          body.ProfileCard.Slot,
			Name:          strings.TrimSpace(body.ProfileCard.Name),
			ThumbnailURLs: body.ProfileCard.ThumbnailURL,
			Pages:         pages,
		},
		FavoriteMemberCard: model.FavoriteMemberCard{
			CardID:                int64(body.FavoriteMemberCard.CardID),
			Exp:                   int64(body.FavoriteMemberCard.Exp),
			AwakeCount:            body.FavoriteMemberCard.AwakeCount,
			CardRank:              body.FavoriteMemberCard.CardRank,
			LiveSkillLevel:        body.FavoriteMemberCard.LiveSkillLevel,
			PerformanceSkillLevel: body.FavoriteMemberCard.PerformanceSkillLevel,
		},
	}, nil
}

func joinInts(values []int) string {
	parts := make([]string, 0, len(values))
	for _, v := range values {
		parts = append(parts, fmt.Sprintf("%d", v))
	}
	return strings.Join(parts, ",")
}

// canonicalRanks returns a sorted, de-duplicated copy. The input slice is left
// untouched because callers may still hold it.
func canonicalRanks(ranks []int) []int {
	sorted := make([]int, len(ranks))
	copy(sorted, ranks)
	sort.Ints(sorted)
	out := sorted[:0]
	for i, rank := range sorted {
		if i > 0 && rank == sorted[i-1] {
			continue
		}
		out = append(out, rank)
	}
	return out
}
