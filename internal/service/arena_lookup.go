package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

// ErrArenaLookupDisabled means ARENA_LOOKUP_BASE is empty, so the public
// Arena player lookup has no upstream to call.
var ErrArenaLookupDisabled = errors.New("arena player lookup is not configured")

// ArenaLookup is the public game-records surface needed to resolve one
// profileId to a current Arena row and read its surrounding rank window.
type ArenaLookup interface {
	ArenaPlayer(ctx context.Context, region string, seasonID, bandID int64, profileID string) ([]byte, error)
	ArenaRankingWindow(ctx context.Context, region string, seasonID, bandID, start int64) ([]byte, error)
}

// ArenaPlayerResponse is the normalised response of
// GET /v1/arena/{region}/{seasonID}/player/{profileID}.
type ArenaPlayerResponse struct {
	Region      string             `json:"region"`
	SeasonID    int64              `json:"seasonId"`
	BandID      int64              `json:"bandId"`
	ProfileID   string             `json:"profileId"`
	Rank        int64              `json:"rank"`
	Point       int64              `json:"point"`
	MaxRank     int64              `json:"maxRank"`
	ObservedAt  int64              `json:"observedAt"`
	WindowStart int64              `json:"windowStart"`
	WindowEnd   int64              `json:"windowEnd"`
	Stale       bool               `json:"stale,omitempty"`
	StaleReason string             `json:"staleReason,omitempty"`
	Ranking     []ArenaPlayerEntry `json:"ranking"`
}

const (
	arenaStaleMaxEntries = 256
	arenaStaleMaxBytes   = 128 << 10
	arenaStaleTTL        = 30 * time.Minute
)

type arenaStaleEntry struct {
	payload  []byte
	storedAt time.Time
}

func (s *Service) storeArenaStale(key string, payload []byte, now time.Time) {
	if len(payload) == 0 || len(payload) > arenaStaleMaxBytes {
		return
	}
	copied := make([]byte, len(payload))
	copy(copied, payload)
	s.arenaStaleMu.Lock()
	defer s.arenaStaleMu.Unlock()
	if s.arenaStale == nil {
		s.arenaStale = make(map[string]arenaStaleEntry)
	}
	if _, exists := s.arenaStale[key]; !exists {
		if len(s.arenaStaleOrder) >= arenaStaleMaxEntries {
			evict := s.arenaStaleOrder[0]
			s.arenaStaleOrder = s.arenaStaleOrder[1:]
			delete(s.arenaStale, evict)
		}
		s.arenaStaleOrder = append(s.arenaStaleOrder, key)
	}
	s.arenaStale[key] = arenaStaleEntry{payload: copied, storedAt: now}
}

func (s *Service) loadArenaStale(key string, reason string, now time.Time) (json.RawMessage, bool) {
	s.arenaStaleMu.Lock()
	entry, ok := s.arenaStale[key]
	if ok && now.Sub(entry.storedAt) > arenaStaleTTL {
		// Do not delete the map key on the read path: deleting it without also
		// removing arenaStaleOrder creates ghost/duplicate order entries and can
		// evict fresh same-key data later. Keeping the expired slot preserves the
		// strict map<->order 1:1 invariant until FIFO eviction or overwrite.
		ok = false
	}
	var raw []byte
	if ok {
		raw = make([]byte, len(entry.payload))
		copy(raw, entry.payload)
	}
	s.arenaStaleMu.Unlock()
	if !ok {
		return nil, false
	}
	var resp ArenaPlayerResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, false
	}
	resp.Stale = true
	resp.StaleReason = reason
	out, err := json.Marshal(resp)
	if err != nil {
		return nil, false
	}
	return json.RawMessage(out), true
}

func arenaStaleEligible(err error) (string, bool) {
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) {
		return "", false
	}
	switch upstreamErr.Code {
	case "arena_lookup_timeout", "arena_lookup_unavailable", "arena_lookup_rate_limited":
		return upstreamErr.Code, true
	default:
		return "", false
	}
}

type ArenaPlayerEntry struct {
	Rank    int64              `json:"rank"`
	Point   int64              `json:"point"`
	Tied    bool               `json:"tied,omitempty"`
	IsSelf  bool               `json:"isSelf,omitempty"`
	Profile ArenaPlayerProfile `json:"profile"`
	Deck    ArenaPlayerDeck    `json:"deck"`
}

type ArenaPlayerProfile struct {
	ID                 string            `json:"id,omitempty"`
	ProfileID          string            `json:"profileId"`
	Name               string            `json:"name"`
	RankExp            int64             `json:"rankExp"`
	FavoriteMemberCard ArenaFavoriteCard `json:"favoriteMemberCard"`
}

type ArenaFavoriteCard struct {
	CardID     int64 `json:"cardId,omitempty"`
	Exp        int64 `json:"exp,omitempty"`
	AwakeCount int   `json:"awakeCount,omitempty"`
	CardRank   int   `json:"cardRank,omitempty"`
}

type ArenaPlayerDeck struct {
	ID         int64                 `json:"id,omitempty"`
	Name       string                `json:"name,omitempty"`
	TotalPower *int64                `json:"totalPower,omitempty"`
	Cards      []ArenaPlayerDeckCard `json:"cards"`
}

type ArenaPlayerDeckCard struct {
	Slot        int          `json:"slot"`
	MemberCard  ArenaCardRef `json:"memberCard"`
	SupportCard ArenaCardRef `json:"supportCard"`
}

type ArenaCardRef struct {
	CardID     int64 `json:"cardId"`
	Exp        int64 `json:"exp,omitempty"`
	AwakeCount int   `json:"awakeCount,omitempty"`
	CardRank   int   `json:"cardRank,omitempty"`
}

type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		*f = 0
		return nil
	}
	if raw[0] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return err
		}
		value, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
		if err != nil {
			return err
		}
		*f = flexInt64(value)
		return nil
	}
	var value int64
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	*f = flexInt64(value)
	return nil
}

type haneokaSearchEnvelope struct {
	Region       string          `json:"region"`
	SeasonID     flexInt64       `json:"seasonId"`
	BandID       flexInt64       `json:"bandId"`
	ProfileID    string          `json:"profileId"`
	ObservedAtMs flexInt64       `json:"observedAtMs"`
	Row          json.RawMessage `json:"row"`
}

// maxArenaWindowRows bounds how many upstream rows one public Arena window
// response may carry before normalization; a valid neighbouring window has at
// most 99 ranks, so a much larger array is malformed amplification.
const maxArenaWindowRows = 1024

// maxArenaCardsPerRow bounds cards decoded per player row; a playable deck has
// only a handful of member/support slots, so huge arrays are malformed input.
const maxArenaCardsPerRow = 16

var errArenaArrayLimit = errors.New("arena upstream array exceeds limit")

// decodeBoundedJSONArray parses a JSON array element-by-element and stops as
// soon as the limit is exceeded, before allocating entries for the rest of a
// hostile payload. null and a missing field decode to an empty slice, matching
// the previous slice unmarshal behavior.
func decodeBoundedJSONArray(raw []byte, limit int) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] != '[' {
		return nil, errors.New("expected JSON array")
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := token.(json.Delim); !ok || delim != '[' {
		return nil, errors.New("expected JSON array")
	}
	items := make([]json.RawMessage, 0, min(limit, 16))
	for decoder.More() {
		if len(items) >= limit {
			return nil, errArenaArrayLimit
		}
		var item json.RawMessage
		if err := decoder.Decode(&item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing JSON data")
	}
	return items, nil
}

type haneokaWindowEnvelope struct {
	Region       string         `json:"region"`
	SeasonID     flexInt64      `json:"seasonId"`
	BandID       flexInt64      `json:"bandId"`
	Start        flexInt64      `json:"start"`
	End          flexInt64      `json:"end"`
	MaxRank      flexInt64      `json:"maxRank"`
	ObservedAtMs flexInt64      `json:"observedAtMs"`
	Rows         haneokaRowList `json:"rows"`
}

type haneokaRowList []haneokaRow

func (r *haneokaRowList) UnmarshalJSON(raw []byte) error {
	items, err := decodeBoundedJSONArray(raw, maxArenaWindowRows)
	if err != nil {
		return err
	}
	rows := make(haneokaRowList, 0, len(items))
	for _, item := range items {
		var row haneokaRow
		if err := json.Unmarshal(item, &row); err != nil {
			return err
		}
		rows = append(rows, row)
	}
	*r = rows
	return nil
}

type haneokaRow struct {
	Rank                     flexInt64       `json:"rank"`
	Tied                     bool            `json:"tied"`
	PlayerID                 string          `json:"playerId"`
	ProfileID                string          `json:"profileId"`
	Name                     string          `json:"name"`
	RankExp                  flexInt64       `json:"rankExp"`
	FavoriteMemberCardID     flexInt64       `json:"favoriteMemberCardId"`
	FavoriteMemberExp        flexInt64       `json:"favoriteMemberExp"`
	FavoriteMemberAwakeCount flexInt64       `json:"favoriteMemberAwakeCount"`
	FavoriteMemberRank       flexInt64       `json:"favoriteMemberRank"`
	Point                    flexInt64       `json:"point"`
	DeckID                   flexInt64       `json:"deckId"`
	DeckName                 string          `json:"deckName"`
	TotalPower               *flexInt64      `json:"totalPower"`
	ProfileCard              json.RawMessage `json:"profileCard"`
	Cards                    haneokaCardList `json:"cards"`
}

type haneokaCardList []haneokaCard

func (c *haneokaCardList) UnmarshalJSON(raw []byte) error {
	items, err := decodeBoundedJSONArray(raw, maxArenaCardsPerRow)
	if err != nil {
		return err
	}
	cards := make(haneokaCardList, 0, len(items))
	for _, item := range items {
		var card haneokaCard
		if err := json.Unmarshal(item, &card); err != nil {
			return err
		}
		cards = append(cards, card)
	}
	*c = cards
	return nil
}

type haneokaCard struct {
	Slot              flexInt64 `json:"slot"`
	MemberCardID      flexInt64 `json:"memberCardId"`
	MemberExp         flexInt64 `json:"memberExp"`
	MemberAwakeCount  flexInt64 `json:"memberAwakeCount"`
	MemberRank        flexInt64 `json:"memberRank"`
	SupportCardID     flexInt64 `json:"supportCardId"`
	SupportExp        flexInt64 `json:"supportExp"`
	SupportAwakeCount flexInt64 `json:"supportAwakeCount"`
	SupportRank       flexInt64 `json:"supportRank"`
}

func (s *Service) SetArenaLookup(lookup ArenaLookup) {
	s.arenaLookup = lookup
}

// ArenaPlayer resolves one public profile id to its current Arena row and a
// surrounding rank window. window is the number of rows before and after self.
func (s *Service) ArenaPlayer(ctx context.Context, region string, seasonID, bandID int64, profileID string, window int) (json.RawMessage, error) {
	r, id, err := normalizeProfile(region, profileID)
	if err != nil {
		return nil, err
	}
	if seasonID <= 0 {
		return nil, &ValidationError{Field: "seasonId", Message: "must be positive"}
	}
	if bandID <= 0 {
		return nil, &ValidationError{Field: "bandId", Message: "must be positive"}
	}
	if window == 0 {
		window = 5
	}
	if window < 1 || window > 49 {
		return nil, &ValidationError{Field: "window", Message: "must be between 1 and 49"}
	}
	key := cache.Key("arena-player", r,
		strconv.FormatInt(seasonID, 10), strconv.FormatInt(bandID, 10),
		id, strconv.Itoa(window))
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.CacheTTLEvent, func(ctx context.Context) ([]byte, error) {
		if s.arenaLookup == nil {
			return nil, ErrArenaLookupDisabled
		}
		searchRaw, err := s.arenaLookup.ArenaPlayer(ctx, r, seasonID, bandID, id)
		if err != nil {
			return nil, publicArenaLookupError(err)
		}
		var search haneokaSearchEnvelope
		if err := json.Unmarshal(searchRaw, &search); err != nil {
			return nil, arenaLookupBadResponse()
		}
		if search.Region != r || int64(search.SeasonID) != seasonID || int64(search.BandID) != bandID {
			return nil, arenaLookupBadResponse()
		}
		if strings.TrimSpace(search.ProfileID) != id {
			return nil, arenaLookupBadResponse()
		}
		if isJSONNull(search.Row) {
			return nil, arenaPlayerNotFound()
		}
		var selfRow haneokaRow
		if err := json.Unmarshal(search.Row, &selfRow); err != nil {
			return nil, arenaLookupBadResponse()
		}
		if len(selfRow.Cards) > maxArenaCardsPerRow {
			return nil, arenaLookupBadResponse()
		}
		if strings.TrimSpace(selfRow.ProfileID) != id {
			return nil, arenaLookupBadResponse()
		}
		rank := int64(selfRow.Rank)
		if rank <= 0 || rank > math.MaxInt64-int64(window) {
			return nil, arenaLookupBadResponse()
		}
		start := rank - int64(window)
		if start < 1 {
			start = 1
		}
		windowRaw, err := s.arenaLookup.ArenaRankingWindow(ctx, r, seasonID, bandID, start)
		if err != nil {
			return nil, publicArenaLookupError(err)
		}
		var board haneokaWindowEnvelope
		if err := json.Unmarshal(windowRaw, &board); err != nil {
			return nil, arenaLookupBadResponse()
		}
		if len(board.Rows) > maxArenaWindowRows {
			return nil, arenaLookupBadResponse()
		}
		for _, row := range board.Rows {
			if len(row.Cards) > maxArenaCardsPerRow {
				return nil, arenaLookupBadResponse()
			}
		}
		if board.Region != r || int64(board.SeasonID) != seasonID || int64(board.BandID) != bandID {
			return nil, arenaLookupBadResponse()
		}
		maxRank := int64(board.MaxRank)
		if maxRank <= 0 {
			maxRank = int64(board.End)
		}
		if maxRank <= 0 {
			maxRank = rank
		}
		if maxRank < rank {
			maxRank = rank
		}
		windowEnd := rank + int64(window)
		if windowEnd > maxRank {
			windowEnd = maxRank
		}
		// One row per rank in the requested window; a malformed upstream response
		// with duplicate or out-of-window rows cannot amplify past this bound.
		byRank := make(map[int64]ArenaPlayerEntry, int(windowEnd-start+1))
		selfFound := false
		for index, row := range board.Rows {
			position := int64(board.Start) + int64(index)
			if position == 0 {
				position = start + int64(index)
			}
			entry := normalizeArenaEntry(row, position, id)
			if entry.Rank < start || entry.Rank > windowEnd {
				continue
			}
			if entry.IsSelf {
				selfFound = true
			}
			existing, exists := byRank[entry.Rank]
			if exists && existing.IsSelf && !entry.IsSelf {
				continue
			}
			if !exists || entry.IsSelf {
				byRank[entry.Rank] = entry
			}
		}
		if !selfFound {
			entry := normalizeArenaEntry(selfRow, rank, id)
			entry.IsSelf = true
			if existing, exists := byRank[rank]; !exists || !existing.IsSelf {
				byRank[rank] = entry
			}
		}
		entries := make([]ArenaPlayerEntry, 0, len(byRank))
		for _, entry := range byRank {
			entries = append(entries, entry)
		}
		sort.SliceStable(entries, func(i, j int) bool { return entries[i].Rank < entries[j].Rank })
		observedAt := int64(search.ObservedAtMs)
		if observedAt <= 0 {
			observedAt = int64(board.ObservedAtMs)
		}
		if observedAt > 0 {
			observedAt /= 1000
		}
		response := ArenaPlayerResponse{
			Region:      r,
			SeasonID:    seasonID,
			BandID:      bandID,
			ProfileID:   id,
			Rank:        rank,
			Point:       int64(selfRow.Point),
			MaxRank:     maxRank,
			ObservedAt:  observedAt,
			WindowStart: start,
			WindowEnd:   windowEnd,
			Ranking:     entries,
		}
		return json.Marshal(response)
	})
	if err != nil {
		if reason, ok := arenaStaleEligible(err); ok {
			if stale, found := s.loadArenaStale(key, reason, time.Now()); found {
				return stale, nil
			}
		}
		return nil, err
	}
	s.storeArenaStale(key, payload, time.Now())
	return json.RawMessage(payload), nil
}

func normalizeArenaEntry(row haneokaRow, position int64, selfID string) ArenaPlayerEntry {
	rank := int64(row.Rank)
	if rank <= 0 {
		rank = position
	}
	profileID := strings.TrimSpace(row.ProfileID)
	if profileID == "" {
		profileID = strings.TrimSpace(row.PlayerID)
	}
	entry := ArenaPlayerEntry{
		Rank:   rank,
		Point:  int64(row.Point),
		Tied:   row.Tied,
		IsSelf: profileID != "" && profileID == selfID,
		Profile: ArenaPlayerProfile{
			ID:        strings.TrimSpace(row.PlayerID),
			ProfileID: profileID,
			Name:      row.Name,
			RankExp:   int64(row.RankExp),
			FavoriteMemberCard: ArenaFavoriteCard{
				CardID:     int64(row.FavoriteMemberCardID),
				Exp:        int64(row.FavoriteMemberExp),
				AwakeCount: int(row.FavoriteMemberAwakeCount),
				CardRank:   int(int64(row.FavoriteMemberRank)),
			},
		},
		Deck: ArenaPlayerDeck{
			ID:         int64(row.DeckID),
			Name:       row.DeckName,
			TotalPower: nil,
			Cards:      make([]ArenaPlayerDeckCard, 0, len(row.Cards)),
		},
	}
	if row.TotalPower != nil {
		value := int64(*row.TotalPower)
		entry.Deck.TotalPower = &value
	}
	for _, card := range row.Cards {
		entry.Deck.Cards = append(entry.Deck.Cards, ArenaPlayerDeckCard{
			Slot: int(card.Slot),
			MemberCard: ArenaCardRef{
				CardID:     int64(card.MemberCardID),
				Exp:        int64(card.MemberExp),
				AwakeCount: int(card.MemberAwakeCount),
				CardRank:   int(card.MemberRank),
			},
			SupportCard: ArenaCardRef{
				CardID:     int64(card.SupportCardID),
				Exp:        int64(card.SupportExp),
				AwakeCount: int(card.SupportAwakeCount),
				CardRank:   int(card.SupportRank),
			},
		})
	}
	return entry
}

// publicArenaLookupError keeps the public machine code/status/retry hint but
// replaces any upstream-supplied message with a fixed public string. The Arena
// lookup contract never forwards upstream error text to callers.
func publicArenaLookupError(err error) error {
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) {
		return err
	}
	sanitized := *upstreamErr
	switch sanitized.Code {
	case "arena_player_not_found":
		sanitized.Message = "该玩家未在当前激奏榜单上榜"
	case "arena_lookup_disabled":
		sanitized.Message = "arena player lookup is not configured"
	case "arena_lookup_unavailable":
		sanitized.Message = "arena lookup is temporarily unavailable"
	case "arena_lookup_timeout":
		sanitized.Message = "arena lookup timed out"
	case "arena_lookup_rate_limited":
		sanitized.Message = "arena lookup is rate limited"
	case "arena_lookup_invalid_response":
		sanitized.Message = "arena lookup returned an unexpected response"
	default:
		sanitized.Message = "arena lookup failed"
	}
	return &sanitized
}

func arenaLookupBadResponse() error {
	return &upstream.Error{
		Status:   http.StatusBadGateway,
		Code:     "arena_lookup_invalid_response",
		Message:  "arena lookup returned an unexpected response",
		Upstream: "haneoka",
	}
}

func arenaPlayerNotFound() error {
	return &upstream.Error{
		Status:   http.StatusNotFound,
		Code:     "arena_player_not_found",
		Message:  "该玩家未在当前激奏榜单上榜",
		Upstream: "haneoka",
	}
}

func isJSONNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}
