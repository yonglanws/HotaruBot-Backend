package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

// ErrRankingDisabled means RANKING_BASE is empty; the HTTP layer maps it to
// 503 ranking_disabled.
var ErrRankingDisabled = errors.New("ranking history service is not configured")

// RankingEvents proxies the ranking service's event calendar.
func (s *Service) RankingEvents(ctx context.Context, region, status string, limit int) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	status = strings.ToLower(strings.TrimSpace(status))
	if status == "" {
		status = "all"
	}
	switch status {
	case "upcoming", "ongoing", "ended", "all":
	default:
		return nil, &ValidationError{Field: "status", Message: "must be upcoming, ongoing, ended or all"}
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	if s.ranking == nil {
		return nil, ErrRankingDisabled
	}
	key := cache.Key("ranking", "events", r, status, strconv.Itoa(limit))
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.RankingCacheTTLEvents, func(ctx context.Context) ([]byte, error) {
		query := url.Values{}
		query.Set("status", status)
		query.Set("limit", strconv.Itoa(limit))
		return s.ranking.Get(ctx, "/v1/events/"+r, query)
	})
	if err != nil {
		return nil, rankingProxyError(err)
	}
	return json.RawMessage(payload), nil
}

// RankingLine proxies the current line. Ranks are canonicalized before the
// cache key so [10,1,100] and [1,10,100] share one entry.
func (s *Service) RankingLine(ctx context.Context, region string, eventID int64, ranks []int) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	if eventID <= 0 {
		return nil, &ValidationError{Field: "eventId", Message: "must be positive"}
	}
	ranks, err := normalizeRankingRanks(ranks)
	if err != nil {
		return nil, err
	}
	if s.ranking == nil {
		return nil, ErrRankingDisabled
	}
	id := strconv.FormatInt(eventID, 10)
	key := cache.Key("ranking", "line", r, id, joinInts(ranks))
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.RankingCacheTTLLine, func(ctx context.Context) ([]byte, error) {
		query := url.Values{}
		query.Set("ranks", joinInts(ranks))
		return s.ranking.Get(ctx, "/v1/events/"+r+"/"+id+"/line", query)
	})
	if err != nil {
		return nil, rankingProxyError(err)
	}
	return json.RawMessage(payload), nil
}

// RankingHistory proxies a history curve. from/to are Unix seconds; zero means
// "let the ranking service pick the event window".
func (s *Service) RankingHistory(ctx context.Context, region string, eventID int64, ranks []int, from, to int64, step string) (json.RawMessage, error) {
	r, ok := model.NormalizeRegion(region)
	if !ok {
		return nil, &ValidationError{Field: "region", Message: "must be tw, jp, en or kr"}
	}
	if eventID <= 0 {
		return nil, &ValidationError{Field: "eventId", Message: "must be positive"}
	}
	ranks, err := normalizeRankingRanks(ranks)
	if err != nil {
		return nil, err
	}
	step = strings.ToLower(strings.TrimSpace(step))
	if step == "" {
		step = "1h"
	}
	switch step {
	case "raw", "5m", "1h", "1d":
	default:
		return nil, &ValidationError{Field: "step", Message: "must be raw, 5m, 1h or 1d"}
	}
	if from < 0 {
		return nil, &ValidationError{Field: "from", Message: "must not be negative"}
	}
	if to < 0 {
		return nil, &ValidationError{Field: "to", Message: "must not be negative"}
	}
	if from > 0 && to > 0 && from >= to {
		return nil, &ValidationError{Field: "from", Message: "must be earlier than to"}
	}
	if s.ranking == nil {
		return nil, ErrRankingDisabled
	}
	id := strconv.FormatInt(eventID, 10)
	key := cache.Key("ranking", "history", r, id, joinInts(ranks),
		strconv.FormatInt(from, 10), strconv.FormatInt(to, 10), step)
	payload, err := s.cache.FetchJSON(ctx, key, s.cfg.RankingCacheTTLHistory, func(ctx context.Context) ([]byte, error) {
		query := url.Values{}
		query.Set("ranks", joinInts(ranks))
		query.Set("step", step)
		if from > 0 {
			query.Set("from", strconv.FormatInt(from, 10))
		}
		if to > 0 {
			query.Set("to", strconv.FormatInt(to, 10))
		}
		return s.ranking.Get(ctx, "/v1/events/"+r+"/"+id+"/history", query)
	})
	if err != nil {
		return nil, rankingProxyError(err)
	}
	return json.RawMessage(payload), nil
}

// SyncRankingEvents forwards an event calendar import. The ranking service
// requires its admin key, so cloud must hold RANKING_ADMIN_KEY.
func (s *Service) SyncRankingEvents(ctx context.Context, body json.RawMessage) (json.RawMessage, error) {
	if s.ranking == nil {
		return nil, ErrRankingDisabled
	}
	if len(body) == 0 {
		return nil, &ValidationError{Field: "body", Message: "is required"}
	}
	payload, err := s.ranking.PostAdmin(ctx, "/v1/admin/events/import", body)
	if err != nil {
		return nil, rankingProxyError(err)
	}
	// A successful calendar import may have changed event windows or added new
	// events. Drop cached event-list responses so subsequent reads see fresh
	// data instead of waiting up to RankingCacheTTLEvents. Failed syncs keep the
	// cache warm (outage protection). Never fail a committed sync on cache GC.
	if s.cache != nil {
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		if _, perr := s.cache.PurgePrefix(pctx, cache.Key("ranking", "events")+":"); perr != nil {
			slog.Warn("ranking events cache purge after sync failed", "error", perr)
		}
		cancel()
	}
	return json.RawMessage(payload), nil
}

func rankingProxyError(err error) error {
	var failure *upstream.Error
	if errors.As(err, &failure) && failure.Status == http.StatusBadRequest {
		return &ValidationError{Field: "ranking", Message: "ranking service rejected the query parameters"}
	}
	return err
}

func normalizeRankingRanks(ranks []int) ([]int, error) {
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
	return canonicalRanks(ranks), nil
}
