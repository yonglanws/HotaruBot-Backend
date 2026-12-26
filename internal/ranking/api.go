package ranking

import (
	"bytes"
	"context"
	"crypto/subtle"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

// Version is reported by GET /v1/health.
const Version = "0.1.0"

const maxRequestBytes = 1 << 20

const (
	// A history window is bounded so coverage arithmetic and SQLite range
	// scans stay predictable; 400 days matches the planned hourly retention.
	maxHistoryWindowSeconds  = 400 * 24 * 60 * 60
	historyPointLimitPerRank = 5000
	maxHistoryPoints         = 20000
	coverageBucketSeconds    = int64(300)
	maxHistoryGaps           = 4096
)

// historyPointLimit bounds the total points returned in one history response,
// not only raw samples: 5m buckets over a long window and many ranks can
// otherwise exceed the cloud client's 8 MiB response cap.
func historyPointLimit(rankCount int) int {
	if rankCount <= 0 {
		return historyPointLimitPerRank
	}
	perRank := maxHistoryPoints / rankCount
	if perRank < 1 {
		perRank = 1
	}
	if perRank > historyPointLimitPerRank {
		perRank = historyPointLimitPerRank
	}
	return perRank
}

// Server serves the ranking read API and the admin endpoints.
type Server struct {
	store   *Store
	cfg     Config
	logger  *slog.Logger
	now     func() time.Time
	started time.Time
	mux     *http.ServeMux
}

func NewServer(store *Store, cfg Config, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		store:   store,
		cfg:     cfg,
		logger:  logger,
		now:     time.Now,
		started: time.Now(),
		mux:     http.NewServeMux(),
	}
	s.routes()
	return s
}

// Handler wraps the mux with panic recovery, auth, and request logging.
func (s *Server) Handler() http.Handler {
	return s.recoverer(s.withAuth(s.withLogging(s.mux)))
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				s.logger.Error("panic in ranking HTTP handler", "method", r.Method, "path", r.URL.Path, "panic_type", fmt.Sprintf("%T", recovered))
				writeJSONError(w, http.StatusInternalServerError, "internal", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)

	s.mux.HandleFunc("GET /v1/health", s.handleHealth)
	s.mux.HandleFunc("GET /v1/events/{region}", s.handleEvents)
	s.mux.HandleFunc("GET /v1/events/{region}/{eventID}/line", s.handleLine)
	s.mux.HandleFunc("GET /v1/events/{region}/{eventID}/history", s.handleHistory)

	s.mux.HandleFunc("POST /v1/admin/events/import", s.handleAdminImportEvents)
	s.mux.HandleFunc("PUT /v1/admin/tiers/{region}", s.handleAdminTiers)
	s.mux.HandleFunc("POST /v1/admin/sampling/{region}/{eventID}", s.handleAdminSampling)
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/admin/"):
			if s.cfg.AdminKey == "" {
				writeJSONError(w, http.StatusForbidden, "admin_disabled", "admin endpoints are disabled")
				return
			}
			if !bearerMatches(r, s.cfg.AdminKey) {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized", "invalid admin bearer token")
				return
			}
		case strings.HasPrefix(r.URL.Path, "/v1/"):
			if s.cfg.APIKey == "" {
				writeJSONError(w, http.StatusServiceUnavailable, "api_key_not_configured", "RANKING_API_KEY is not configured")
				return
			}
			if !bearerMatches(r, s.cfg.APIKey) {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized", "invalid bearer token")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r)
		s.logger.Info("ranking http", "method", r.Method, "path", r.URL.Path,
			"status", recorder.status, "duration_ms", time.Since(started).Milliseconds())
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *statusRecorder) WriteHeader(status int) {
	if !r.wrote {
		r.wrote = true
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if !r.wrote {
		r.wrote = true
	}
	return r.ResponseWriter.Write(p)
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		s.logger.Warn("ranking: readyz ping", "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "not_ready", "database is not ready")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	status := "ok"
	database := "ok"
	if err := s.store.Ping(ctx); err != nil {
		status = "degraded"
		database = "error"
	}
	counts, err := s.store.HealthCounts(ctx, s.now().Unix())
	if err != nil {
		writeServerError(w, r, err)
		return
	}
	type events struct {
		Known    int `json:"known"`
		Active   int `json:"active"`
		Sampling int `json:"sampling"`
		Stale    int `json:"stale"`
		Degraded int `json:"degraded"`
	}
	type sampler struct {
		LastSuccessAt       int64 `json:"lastSuccessAt"`
		ConsecutiveFailures int   `json:"consecutiveFailures"`
	}
	type prediction struct {
		Enabled bool   `json:"enabled"`
		Model   string `json:"model"`
	}
	writeJSON(w, http.StatusOK, struct {
		Status        string     `json:"status"`
		Version       string     `json:"version"`
		Database      string     `json:"database"`
		Events        events     `json:"events"`
		Sampler       sampler    `json:"sampler"`
		Prediction    prediction `json:"prediction"`
		UptimeSeconds int64      `json:"uptimeSeconds"`
	}{
		Status: status, Version: Version, Database: database,
		Events: events{Known: counts.Known, Active: counts.Active, Sampling: counts.Sampling,
			Stale: counts.Stale, Degraded: counts.Degraded},
		Sampler:       sampler{LastSuccessAt: counts.LastSuccessAt, ConsecutiveFailures: counts.MaxFailures},
		Prediction:    prediction{Enabled: false, Model: "baseline-v1"},
		UptimeSeconds: int64(s.now().Sub(s.started).Seconds()),
	})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	region, ok := regionFromPath(w, r)
	if !ok {
		return
	}
	status := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	switch status {
	case "":
		status = "all"
	case "upcoming", "ongoing", "ended", "all":
	default:
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "status must be upcoming, ongoing, ended or all")
		return
	}
	limit, ok := parseLimit(w, r, 20, 100)
	if !ok {
		return
	}
	events, err := s.store.ListEvents(r.Context(), region, status, s.now().Unix(), limit)
	if err != nil {
		writeServerError(w, r, err)
		return
	}
	if events == nil {
		events = []Event{}
	}
	w.Header().Set("Cache-Control", "private, max-age=300")
	writeJSON(w, http.StatusOK, struct {
		Region string  `json:"region"`
		Events []Event `json:"events"`
	}{Region: region, Events: events})
}

func (s *Server) handleLine(w http.ResponseWriter, r *http.Request) {
	region, ok := regionFromPath(w, r)
	if !ok {
		return
	}
	eventID, ok := eventIDFromPath(w, r)
	if !ok {
		return
	}
	ranks, ok := ranksFromQuery(w, r, "1,10,100")
	if !ok {
		return
	}
	event, known, err := s.store.Event(r.Context(), region, eventID)
	if err != nil {
		writeServerError(w, r, err)
		return
	}
	latest, err := s.store.LatestSamples(r.Context(), region, eventID, ranks)
	if err != nil {
		writeServerError(w, r, err)
		return
	}
	state, hasState, err := s.store.State(r.Context(), region, eventID)
	if err != nil {
		writeServerError(w, r, err)
		return
	}

	now := s.now().Unix()
	response := LineResponse{Region: region, EventID: eventID, WindowKnown: known}
	if known {
		response.EventName = event.Name
		response.StartAt = event.StartAt
		response.EndAt = event.EndAt
	}
	targets := make(map[int]int64, len(latest))
	for _, sample := range latest {
		targets[sample.Rank] = sample.SampledAt - 3600
	}
	prevSamples, err := s.store.SamplesAtOrBeforeBatch(r.Context(), region, eventID, targets)
	if err != nil {
		writeServerError(w, r, err)
		return
	}
	response.Tiers = make([]LineTier, 0, len(ranks))
	var sampledAt int64
	for _, rank := range ranks {
		tier := LineTier{Rank: rank}
		sample, found := latest[rank]
		if !found {
			tier.Missing = true
			response.Tiers = append(response.Tiers, tier)
			continue
		}
		score := sample.Score
		at := sample.SampledAt
		tier.Score = &score
		tier.SampledAt = &at
		if at > sampledAt {
			sampledAt = at
		}
		previous, ok := prevSamples[rank]
		if ok && previous.SampledAt < at {
			prevScore := previous.Score
			prevAt := previous.SampledAt
			delta, speed, hasSpeed, deltaOK := lineDeltaAndSpeed(score, prevScore, at-prevAt)
			if !deltaOK {
				response.Tiers = append(response.Tiers, tier)
				continue
			}
			tier.PrevScore = &prevScore
			tier.PrevScoreAt = &prevAt
			tier.Delta = &delta
			if hasSpeed {
				tier.SpeedPerHour = &speed
			}
		}
		response.Tiers = append(response.Tiers, tier)
	}
	response.SampledAt = sampledAt

	lastSuccess := int64(0)
	interval := 60
	if hasState {
		lastSuccess = state.LastSuccessAt
		if state.IntervalSecond > 0 {
			interval = state.IntervalSecond
		}
	}
	response.Stale = lastSuccess == 0 || now-lastSuccess > staleWindow(interval)
	if lastSuccess > 0 {
		response.StaleSeconds = max(int64(0), now-lastSuccess)
	}
	w.Header().Set("Cache-Control", "private, max-age=10")
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	region, ok := regionFromPath(w, r)
	if !ok {
		return
	}
	eventID, ok := eventIDFromPath(w, r)
	if !ok {
		return
	}
	ranks, ok := ranksFromQuery(w, r, "1,10,100")
	if !ok {
		return
	}
	step := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("step")))
	if step == "" {
		step = "1h"
	}
	width, ok := stepWidth(step)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "step must be raw, 5m, 1h or 1d")
		return
	}
	event, known, err := s.store.Event(ctx, region, eventID)
	if err != nil {
		writeHistoryStoreError(w, r, err)
		return
	}
	now := s.now().Unix()
	from, to, ok := parseWindow(w, r, event, known, now)
	if !ok {
		return
	}

	pointLimit := historyPointLimit(len(ranks))
	counts, err := s.store.HistoryCounts(ctx, region, eventID, ranks, from, to, width)
	if err != nil {
		writeHistoryStoreError(w, r, err)
		return
	}
	streams := make(map[int]*historyStream, len(ranks))
	for _, rank := range ranks {
		total := counts[rank]
		stride := 1
		if total > pointLimit {
			stride = (total + pointLimit - 1) / pointLimit
		}
		streams[rank] = &historyStream{stride: stride, limit: pointLimit}
	}
	if err := s.store.StreamSamplesRange(ctx, region, eventID, ranks, from, to,
		func(sample Sample) error {
			stream := streams[sample.Rank]
			if stream == nil {
				return nil
			}
			stream.add(sample, width)
			return nil
		}); err != nil {
		writeHistoryStoreError(w, r, err)
		return
	}
	response := HistoryResponse{Region: region, EventID: eventID, Step: step, From: from, To: to}
	response.Series = make([]HistorySeries, 0, len(ranks))
	for _, rank := range ranks {
		stream := streams[rank]
		points := stream.finish()
		if points == nil {
			points = []HistoryPoint{}
		}
		if stream.downsampled {
			response.Downsampled = true
		}
		response.Series = append(response.Series, HistorySeries{Rank: rank, Points: points})
	}

	totalLogs, successBuckets, err := s.store.PollLogStats(ctx, region, eventID, from, to)
	if err != nil {
		writeHistoryStoreError(w, r, err)
		return
	}
	if totalLogs == 0 {
		response.Gaps = []Gap{}
	} else if successBuckets == 0 {
		response.Gaps = []Gap{{From: from, To: to}}
		response.GapsAvailable = true
	} else {
		response.Coverage = historyCoverage(successBuckets, from, to)
		collector := gapCollector{}
		if err := s.store.StreamSuccessfulPolls(ctx, region, eventID, from, to, collector.add); err != nil {
			writeHistoryStoreError(w, r, err)
			return
		}
		if collector.seen == 0 {
			response.Gaps = []Gap{{From: from, To: to}}
		} else {
			response.Gaps = collector.gaps
		}
		response.GapsAvailable = true
		response.GapsTruncated = collector.truncated
	}
	if response.Gaps == nil {
		response.Gaps = []Gap{}
	}
	w.Header().Set("Cache-Control", "private, max-age=60")
	writeJSON(w, http.StatusOK, response)
}

type rankingEventInput struct {
	EventID        int64  `json:"eventId"`
	Name           string `json:"name"`
	EventType      int    `json:"eventType"`
	StartAt        int64  `json:"startAt"`
	EndAt          int64  `json:"endAt"`
	DisplayEndAt   int64  `json:"displayEndAt"`
	RankingEnabled *bool  `json:"rankingEnabled"`
}

var (
	errTooManyRankingEvents = errors.New("too many ranking events")
	errTooManyRankingRanks  = errors.New("too many ranking ranks")
)

// decodeBoundedRawJSONArray validates an array one element at a time and stops
// before materializing entries beyond the limit. The admin event import uses
// this so a 1 MiB body full of minimal objects cannot allocate hundreds of
// thousands of event structs before the 1000-entry cap rejects it.
func decodeBoundedRawJSONArray(raw []byte, limit int) ([]json.RawMessage, error) {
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
			return nil, errTooManyRankingEvents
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

// decodeBoundedRankArray streams a JSON array of integers, deduplicating while
// walking so a 1 MiB array of repeated or unique ranks cannot materialize an
// unbounded []int before the MaxRanks limit is enforced. Non-integer or
// malformed entries are reported as errors; NormalizeRanks keeps validating
// positivity, sorting and empty-input semantics.
func decodeBoundedRankArray(raw []byte, limit int) ([]int, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] != '[' {
		return nil, errors.New("expected JSON array")
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := token.(json.Delim); !ok || delim != '[' {
		return nil, errors.New("expected JSON array")
	}
	ranks := make([]int, 0, min(limit, 16))
	seen := make(map[int]struct{}, min(limit, 16))
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		number, ok := token.(json.Number)
		if !ok {
			return nil, errors.New("expected integer rank")
		}
		value, err := strconv.Atoi(number.String())
		if err != nil {
			return nil, errors.New("expected integer rank")
		}
		if _, exists := seen[value]; exists {
			continue
		}
		if len(ranks) >= limit {
			return nil, errTooManyRankingRanks
		}
		seen[value] = struct{}{}
		ranks = append(ranks, value)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing JSON data")
	}
	return ranks, nil
}

func (s *Server) handleAdminImportEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		Region string          `json:"region"`
		Source string          `json:"source"`
		Events json.RawMessage `json:"events"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	region, ok := model.NormalizeRegion(body.Region)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "region must be tw, jp, en or kr")
		return
	}
	rawEvents, err := decodeBoundedRawJSONArray(body.Events, 1000)
	if errors.Is(err, errTooManyRankingEvents) {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "events must contain at most 1000 entries")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return
	}
	if len(rawEvents) == 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "events must not be empty")
		return
	}
	source := strings.TrimSpace(body.Source)
	if source == "" {
		source = "plugin-masterdata"
	}
	hasControl := false
	for _, r := range source {
		if unicode.IsControl(r) {
			hasControl = true
			break
		}
	}
	if len(source) > 64 || hasControl {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "source must be at most 64 bytes without control characters")
		return
	}
	now := s.now().Unix()
	events := make([]Event, 0, len(rawEvents))
	for _, rawItem := range rawEvents {
		var item rankingEventInput
		if err := json.Unmarshal(rawItem, &item); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
			return
		}
		if item.EventID <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid_request", "eventId must be positive")
			return
		}
		if len(item.Name) > 256 || strings.ContainsAny(item.Name, "\x00") {
			writeJSONError(w, http.StatusBadRequest, "invalid_request",
				fmt.Sprintf("event %d name must be at most 256 bytes without NUL", item.EventID))
			return
		}
		if item.StartAt <= 0 || item.EndAt <= item.StartAt {
			writeJSONError(w, http.StatusBadRequest, "invalid_request",
				fmt.Sprintf("event %d needs startAt > 0 and endAt > startAt", item.EventID))
			return
		}
		if item.DisplayEndAt < 0 || (item.DisplayEndAt > 0 && item.DisplayEndAt < item.EndAt) {
			writeJSONError(w, http.StatusBadRequest, "invalid_request",
				fmt.Sprintf("event %d displayEndAt must be 0 or not earlier than endAt", item.EventID))
			return
		}
		enabled := true
		if item.RankingEnabled != nil {
			enabled = *item.RankingEnabled
		}
		events = append(events, Event{
			Region: region, EventID: item.EventID, Name: item.Name, EventType: item.EventType,
			StartAt: item.StartAt, EndAt: item.EndAt, DisplayEndAt: item.DisplayEndAt,
			RankingEnabled: enabled, Source: source, UpdatedAt: now,
		})
	}
	upserted, err := s.store.UpsertEvents(r.Context(), events)
	if err != nil {
		writeServerError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"upserted": upserted})
}

func (s *Server) handleAdminTiers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	region, ok := regionFromPath(w, r)
	if !ok {
		return
	}
	var body struct {
		Ranks json.RawMessage `json:"ranks"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	rawRanks, err := decodeBoundedRankArray(body.Ranks, MaxRanks)
	if errors.Is(err, errTooManyRankingRanks) {
		writeJSONError(w, http.StatusBadRequest, "invalid_request",
			fmt.Sprintf("too many ranks: at most %d unique ranks", MaxRanks))
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return
	}
	ranks, err := NormalizeRanks(rawRanks, MaxRanks)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := s.store.SetTiers(r.Context(), region, ranks); err != nil {
		writeServerError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Region string `json:"region"`
		Ranks  int    `json:"ranks"`
	}{Region: region, Ranks: len(ranks)})
}

func (s *Server) handleAdminSampling(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	region, ok := regionFromPath(w, r)
	if !ok {
		return
	}
	eventID, ok := eventIDFromPath(w, r)
	if !ok {
		return
	}
	var body struct {
		Action          string `json:"action"`
		IntervalSeconds int    `json:"intervalSeconds"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.IntervalSeconds < 0 || body.IntervalSeconds > 86400 {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "intervalSeconds must be between 0 and 86400")
		return
	}
	action := strings.ToLower(strings.TrimSpace(body.Action))
	if action != "start" && action != "stop" {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "action must be start or stop")
		return
	}
	now := s.now().Unix()
	defaults := State{Region: region, EventID: eventID,
		IntervalSecond: int(s.cfg.SampleInterval / time.Second)}
	state, err := s.store.UpdateState(r.Context(), region, eventID, defaults, func(state *State) {
		switch action {
		case "start":
			if body.IntervalSeconds > 0 {
				state.IntervalSecond = body.IntervalSeconds
				state.IntervalOverride = body.IntervalSeconds
			}
			if state.IntervalSecond <= 0 {
				state.IntervalSecond = 60
			}
			state.NextDueAt = now
		case "stop":
			state.NextDueAt = stopSamplingAt
		}
	})
	if err != nil {
		writeServerError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Region    string `json:"region"`
		EventID   int64  `json:"eventId"`
		Action    string `json:"action"`
		NextDueAt int64  `json:"nextDueAt"`
	}{Region: region, EventID: eventID, Action: action, NextDueAt: state.NextDueAt})
}

func regionFromPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	region, ok := model.NormalizeRegion(r.PathValue("region"))
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "region must be tw, jp, en or kr")
		return "", false
	}
	return region, true
}

func eventIDFromPath(w http.ResponseWriter, r *http.Request) (int64, bool) {
	eventID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("eventID")), 10, 64)
	if err != nil || eventID <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "eventID must be a positive integer")
		return 0, false
	}
	return eventID, true
}

func ranksFromQuery(w http.ResponseWriter, r *http.Request, fallback string) ([]int, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get("ranks"))
	if raw == "" {
		raw = fallback
	}
	ranks, err := ParseRanks(raw, MaxRanks)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return nil, false
	}
	return ranks, true
}

func parseLimit(w http.ResponseWriter, r *http.Request, fallback, max int) (int, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get("limit"))
	if raw == "" {
		return fallback, true
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "limit must be a positive integer")
		return 0, false
	}
	if value > max {
		value = max
	}
	return value, true
}

// parseWindow resolves from/to, defaulting to the event window or the last 24h.
func parseWindow(w http.ResponseWriter, r *http.Request, event Event, known bool, now int64) (int64, int64, bool) {
	fromRaw := strings.TrimSpace(r.URL.Query().Get("from"))
	toRaw := strings.TrimSpace(r.URL.Query().Get("to"))
	from := event.StartAt
	to := now
	if known {
		if event.EndAt < to {
			to = event.EndAt
		}
	} else {
		from = now - 24*60*60
	}
	if fromRaw != "" {
		value, err := parseUnix(fromRaw)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_request", "from must be Unix seconds or RFC3339")
			return 0, 0, false
		}
		from = value
	}
	if toRaw != "" {
		value, err := parseUnix(toRaw)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_request", "to must be Unix seconds or RFC3339")
			return 0, 0, false
		}
		to = value
	}
	// An upcoming event's default window has not started yet; show the last day
	// instead of rejecting the request.
	if fromRaw == "" && from >= to {
		from = to - 24*60*60
	}
	if from <= 0 || to <= 0 || from >= to {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "from must be positive and earlier than to")
		return 0, 0, false
	}
	if to-from > maxHistoryWindowSeconds {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "from/to window must not exceed 400 days")
		return 0, 0, false
	}
	return from, to, true
}

func parseUnix(raw string) (int64, error) {
	if value, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return value, nil
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return 0, err
	}
	return parsed.Unix(), nil
}

func stepWidth(step string) (int64, bool) {
	switch step {
	case "raw":
		return 0, true
	case "5m":
		return 300, true
	case "1h":
		return 3600, true
	case "1d":
		return 86400, true
	default:
		return 0, false
	}
}

func bucketize(samples []Sample, width int64) map[int][]HistoryPoint {
	out := make(map[int][]HistoryPoint)
	if width <= 0 {
		return out
	}
	for _, sample := range samples {
		bucket := sample.SampledAt - sample.SampledAt%width
		points := out[sample.Rank]
		if n := len(points); n > 0 && points[n-1].T == bucket {
			points[n-1].Score = sample.Score
			out[sample.Rank] = points
			continue
		}
		out[sample.Rank] = append(points, HistoryPoint{T: bucket, Score: sample.Score})
	}
	return out
}

// historyStream incrementally applies the same bucketization and equal-stride
// downsampling as bucketize/downsample while rows are streamed from SQLite.
// It retains at most one selected point per stride plus the final point.
type historyStream struct {
	stride      int
	limit       int
	count       int
	points      []HistoryPoint
	haveLast    bool
	last        HistoryPoint
	haveCurrent bool
	bucket      int64
	bucketScore int64
	downsampled bool
}

func (s *historyStream) add(sample Sample, width int64) {
	if width <= 0 {
		point := HistoryPoint{T: sample.SampledAt, Score: sample.Score}
		s.emit(point)
		s.last, s.haveLast = point, true
		return
	}
	bucket := sample.SampledAt - sample.SampledAt%width
	if !s.haveCurrent {
		s.haveCurrent = true
		s.bucket, s.bucketScore = bucket, sample.Score
		return
	}
	if bucket == s.bucket {
		s.bucketScore = sample.Score
		return
	}
	s.flushBucket()
	s.bucket, s.bucketScore = bucket, sample.Score
}

func (s *historyStream) flushBucket() {
	point := HistoryPoint{T: s.bucket, Score: s.bucketScore}
	s.emit(point)
	s.last, s.haveLast = point, true
}

func (s *historyStream) emit(point HistoryPoint) {
	if s.count%s.stride == 0 {
		s.points = append(s.points, point)
	}
	s.count++
}

func (s *historyStream) finish() []HistoryPoint {
	if s.haveCurrent {
		s.flushBucket()
		s.haveCurrent = false
	}
	if s.count > 0 && (s.count-1)%s.stride != 0 {
		if len(s.points) == 0 {
			s.points = append(s.points, s.last)
		} else {
			s.points[len(s.points)-1] = s.last
		}
	}
	// More points than the per-rank cap means downsampling was applied.
	if s.limit > 0 && s.count > s.limit {
		s.downsampled = true
	}
	return s.points
}

// downsample keeps at most limit points and always keeps the newest one.
func downsample(points []HistoryPoint, limit int) ([]HistoryPoint, bool) {
	if len(points) <= limit {
		return points, false
	}
	stride := (len(points) + limit - 1) / limit
	out := make([]HistoryPoint, 0, limit)
	for i := 0; i < len(points); i += stride {
		out = append(out, points[i])
	}
	last := points[len(points)-1]
	if out[len(out)-1].T != last.T {
		out[len(out)-1] = last
	}
	return out, true
}

// historyCoverage turns successful 5-minute poll buckets into the coverage
// fraction for the requested window.
func historyCoverage(successBuckets, from, to int64) float64 {
	span := to - from
	total := span / coverageBucketSeconds
	if span%coverageBucketSeconds != 0 {
		total++
	}
	if total <= 0 {
		total = 1
	}
	coverage := float64(successBuckets) / float64(total)
	if coverage > 1 {
		coverage = 1
	}
	return coverage
}

// gapCollector derives gaps incrementally from streamed successful polls. The
// cap keeps malformed or extremely dense poll logs from producing oversized
// history responses; truncated reports that older tail gaps were omitted.
type gapCollector struct {
	previous    PollLog
	hasPrevious bool
	seen        int
	gaps        []Gap
	truncated   bool
}

func (c *gapCollector) add(entry PollLog) {
	if c.hasPrevious && pollGap(c.previous, entry) {
		if len(c.gaps) < maxHistoryGaps {
			c.gaps = append(c.gaps, Gap{From: c.previous.PolledAt, To: entry.PolledAt})
		} else {
			c.truncated = true
		}
	}
	c.previous = entry
	c.hasPrevious = true
	c.seen++
}

// lineDeltaAndSpeed computes the score delta and hourly speed without
// overflowing int64. hasSpeed is false when seconds is not positive or the
// hourly speed itself cannot be represented.
func lineDeltaAndSpeed(score, prevScore, seconds int64) (delta, speed int64, hasSpeed, ok bool) {
	if (prevScore > 0 && score < math.MinInt64+prevScore) ||
		(prevScore < 0 && score > math.MaxInt64+prevScore) {
		return 0, 0, false, false
	}
	delta = score - prevScore
	if seconds <= 0 {
		return delta, 0, false, true
	}
	speed, hasSpeed = speedPerHour(delta, seconds)
	return delta, speed, hasSpeed, true
}

func speedPerHour(delta, seconds int64) (int64, bool) {
	if seconds <= 0 {
		return 0, false
	}
	if delta == 0 {
		return 0, true
	}
	if delta > math.MinInt64/3600 && delta < math.MaxInt64/3600 {
		return delta * 3600 / seconds, true
	}
	var numerator, denominator big.Int
	numerator.Mul(big.NewInt(delta), big.NewInt(3600))
	denominator.SetInt64(seconds)
	numerator.Quo(&numerator, &denominator)
	if !numerator.IsInt64() {
		return 0, false
	}
	return numerator.Int64(), true
}

// pollGap follows the history API's strict threshold, using the larger of the
// two recorded poll intervals. Division avoids overflowing large intervals.
func pollGap(previous, current PollLog) bool {
	interval := max(previous.IntervalSecond, current.IntervalSecond)
	if interval <= 0 {
		interval = 60
	}
	elapsed := current.PolledAt - previous.PolledAt
	return elapsed > 0 && (elapsed-1)/pollGapPeriods >= int64(interval)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(target); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return false
	}
	return true
}

func bearerMatches(r *http.Request, key string) bool {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	const prefix = "bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return false
	}
	token := strings.TrimSpace(header[len(prefix):])
	return subtle.ConstantTimeCompare([]byte(token), []byte(key)) == 1
}

func writeHistoryStoreError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		writeJSONError(w, http.StatusGatewayTimeout, "timeout", "history query timed out")
		return
	}
	writeServerError(w, r, err)
}

func writeServerError(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("ranking request failed", "path", r.URL.Path, "error", err)
	if errors.Is(err, context.DeadlineExceeded) {
		writeJSONError(w, http.StatusGatewayTimeout, "timeout", "request timed out")
		return
	}
	if isDatabaseUnavailable(err) {
		writeJSONError(w, http.StatusServiceUnavailable, "database_unavailable", "ranking database is unavailable")
		return
	}
	writeJSONError(w, http.StatusInternalServerError, "internal", "internal server error")
}

// isDatabaseUnavailable classifies closed/busy/corrupt SQLite failures so the
// cloud client can map them to ranking_unavailable (503) rather than treating
// an operational database outage as an unexpected 500.
func isDatabaseUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, sql.ErrConnDone) || errors.Is(err, driver.ErrBadConn) {
		return true
	}
	lower := strings.ToLower(err.Error())
	for _, marker := range []string{
		"database is closed", "database is locked", "table is locked",
		"sqlite_busy", "sqlite_locked", "sqlite_ioerr", "sqlite_corrupt",
		"sqlite_notadb", "sqlite_readonly", "unable to open database",
		"disk i/o error", "database disk image is malformed", "no such table",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	var body errorBody
	body.Error.Code = code
	body.Error.Message = message
	writeJSON(w, status, body)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if value == nil {
		return
	}
	_ = json.NewEncoder(w).Encode(value)
}
