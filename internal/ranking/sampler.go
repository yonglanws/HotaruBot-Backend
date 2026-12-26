package ranking

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

// RankingProvider is the single upstream call the sampler needs. Gateway,
// OpenPlatform, and upstream.Router satisfy it.
type RankingProvider interface {
	EventRanking(ctx context.Context, region string, eventID int64, ranks []int) (json.RawMessage, error)
}

// SamplerConfig holds the scheduling knobs. Zero durations fall back to the
// documented defaults so a zero value still behaves.
type SamplerConfig struct {
	Tiers           []int
	DefaultInterval time.Duration
	FastInterval    time.Duration
	FinalInterval   time.Duration
	MinInterval     time.Duration
	MaxInterval     time.Duration
	Heartbeat       time.Duration
	MaxRetries      int
	RetryBase       time.Duration
	MaxRPS          float64
	Workers         int
	JitterRatio     float64
	EnableMetrics   bool
}

// Sampler polls the gateway for active events, writes change-only samples plus
// a periodic heartbeat, and records one poll log row per poll (not per retry).
type Sampler struct {
	store    *Store
	provider RankingProvider
	cfg      SamplerConfig
	now      func() time.Time
	limiter  *rate.Limiter
	logger   *slog.Logger
	sem      chan struct{}
	metrics  *samplerMetrics

	mu       sync.Mutex
	busy     map[string]struct{}
	noChange map[string]int
	sampleWG sync.WaitGroup
}

func NewSampler(store *Store, provider RankingProvider, cfg SamplerConfig, logger *slog.Logger) *Sampler {
	cfg = normalizeSamplerConfig(cfg)
	if logger == nil {
		logger = slog.Default()
	}
	var limiter *rate.Limiter
	if cfg.MaxRPS > 0 {
		limiter = rate.NewLimiter(rate.Limit(cfg.MaxRPS), 1)
	}
	var metrics *samplerMetrics
	if cfg.EnableMetrics {
		metrics = new(samplerMetrics)
	}
	return &Sampler{
		store:    store,
		provider: provider,
		cfg:      cfg,
		now:      time.Now,
		limiter:  limiter,
		logger:   logger,
		sem:      make(chan struct{}, cfg.Workers),
		metrics:  metrics,
		busy:     make(map[string]struct{}),
		noChange: make(map[string]int),
	}
}

func normalizeSamplerConfig(cfg SamplerConfig) SamplerConfig {
	if len(cfg.Tiers) == 0 {
		cfg.Tiers = CopyRanks(DefaultTiers)
	}
	if cfg.DefaultInterval <= 0 {
		cfg.DefaultInterval = 60 * time.Second
	}
	if cfg.FastInterval <= 0 {
		cfg.FastInterval = 30 * time.Second
	}
	if cfg.FinalInterval <= 0 {
		cfg.FinalInterval = 15 * time.Second
	}
	if cfg.MinInterval <= 0 {
		cfg.MinInterval = 10 * time.Second
	}
	if cfg.MaxInterval <= 0 {
		cfg.MaxInterval = 300 * time.Second
	}
	if cfg.Heartbeat < 0 {
		cfg.Heartbeat = 0
	}
	if cfg.RetryBase <= 0 {
		cfg.RetryBase = 5 * time.Second
	}
	if cfg.Workers < 1 {
		cfg.Workers = 1
	}
	return cfg
}

// Run schedules active events until ctx is cancelled. It never returns before
// in-flight samples finish.
func (s *Sampler) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			s.sampleWG.Wait()
			return
		case <-ticker.C:
			s.tick(ctx)
		}
	}
}

func (s *Sampler) tick(ctx context.Context) {
	now := s.now().Unix()
	events, err := s.store.ActiveEvents(ctx, now)
	if err != nil {
		s.logger.Error("ranking: list active events")
		return
	}
	active := make(map[string]struct{}, len(events))
	for _, event := range events {
		active[eventKey(event.Region, event.EventID)] = struct{}{}
	}
	s.pruneNoChange(active)
	for _, event := range events {
		key := eventKey(event.Region, event.EventID)
		state, ok, err := s.store.State(ctx, event.Region, event.EventID)
		if err != nil {
			s.logger.Error("ranking: load sampler state")
			continue
		}
		if ok && state.NextDueAt > now {
			continue
		}
		if !s.markBusy(key) {
			continue
		}
		s.sampleWG.Add(1)
		go func(event Event, key string) {
			defer s.sampleWG.Done()
			defer s.unmarkBusy(key)
			select {
			case s.sem <- struct{}{}:
				defer func() { <-s.sem }()
			case <-ctx.Done():
				return
			}
			// While queued on the worker semaphore an admin may have stopped
			// this event or advanced its NextDueAt. Re-check durable state so a
			// stale queued goroutine never polls a stopped/rescheduled event.
			state, ok, err := s.store.State(ctx, event.Region, event.EventID)
			if err != nil {
				if ctx.Err() == nil {
					s.logger.Error("ranking: recheck sampler state")
				}
				return
			}
			if ok && (state.NextDueAt == stopSamplingAt || state.NextDueAt > s.now().Unix()) {
				return
			}
			if err := s.SampleEvent(ctx, event); err != nil && ctx.Err() == nil {
				// Do not attach provider errors: their messages and codes can
				// contain upstream response data or request URLs.
				s.logger.Warn("ranking: sample failed", "code", upstreamCode(err))
			}
		}(event, key)
	}
}

// SampleEvent performs one poll (with retries), writes the poll log, samples
// and state. It is exported so tests and the admin endpoint can drive a single
// event deterministically.
func (s *Sampler) SampleEvent(ctx context.Context, event Event) error {
	started := time.Now()
	tiers, err := s.tiersFor(ctx, event.Region)
	if err != nil {
		// A failure to read the configured ladder must not silently poll the
		// default ladder instead of the region's custom tiers.
		now := s.now().Unix()
		s.recordPollLog(ctx, event, now, time.Since(started), 0, 0, "error", "load_tiers")
		s.recordFailure(ctx, event, "load_tiers", now)
		return err
	}
	raw, err := s.fetch(ctx, event, tiers)
	elapsed := time.Since(started)
	// Schedule the next poll from completion time, not the attempt start: a slow
	// timeout must not already have consumed its entire retry backoff window.
	now := s.now().Unix()
	if err != nil {
		code := upstreamCode(err)
		s.recordPollLog(ctx, event, now, elapsed, len(tiers), 0, "error", code)
		s.recordFailure(ctx, event, code, now)
		return err
	}
	scores, anomalies, parseErr := parseRanking(raw)
	if parseErr != nil {
		s.recordPollLog(ctx, event, now, elapsed, len(tiers), 0, "error", "parse")
		s.recordFailure(ctx, event, "parse", now)
		return parseErr
	}
	// Store only the rows for the ladder that was requested. An upstream that
	// ignores the rank filter must not grow the sample table or overwrite the
	// configured tiers.
	scores, anomalies = restrictToTiers(scores, anomalies, tiers)
	if len(tiers) > 0 && len(scores) == 0 {
		emptyErr := &upstream.Error{
			Status:   http.StatusBadGateway,
			Code:     "invalid_response",
			Message:  "ranking response contained no requested points",
			Upstream: "moenotes-api",
		}
		s.recordPollLog(ctx, event, now, elapsed, len(tiers), 0, "error", "invalid_response")
		s.recordFailure(ctx, event, "invalid_response", now)
		return emptyErr
	}
	changed, writeErr := s.recordSamples(ctx, event, scores, anomalies, now)
	if writeErr != nil {
		s.recordPollLog(ctx, event, now, elapsed, len(tiers), len(scores), "error", "write_samples")
		s.logger.Error("ranking: write samples")
		s.recordFailure(ctx, event, "write_samples", now)
		return writeErr
	}
	s.recordPollLog(ctx, event, now, elapsed, len(tiers), len(scores), "ok", "")
	s.recordSuccess(ctx, event, now, changed)
	return nil
}

func (s *Sampler) fetch(ctx context.Context, event Event, tiers []int) (json.RawMessage, error) {
	maxRetries := s.cfg.MaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	}
	if maxRetries > maxRankingRetryMax {
		maxRetries = maxRankingRetryMax
	}
	attempts := maxRetries + 1
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		// Every attempt consumes the shared gateway budget, not just the first.
		if s.limiter != nil {
			if err := s.limiter.Wait(ctx); err != nil {
				return nil, err
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		raw, err := s.provider.EventRanking(ctx, event.Region, event.EventID, tiers)
		if counters := s.metrics.forRegion(event.Region); counters != nil {
			counters.upstream.record(err == nil)
		}
		if err == nil {
			return raw, nil
		}
		lastErr = err
		if attempt == attempts || !upstream.IsRetryable(err) {
			break
		}
		delay := s.cfg.RetryBase
		for i := 1; i < attempt && delay < 30*time.Second; i++ {
			delay *= 2
		}
		if delay > 30*time.Second {
			delay = 30 * time.Second
		}
		var upstreamErr *upstream.Error
		if errors.As(err, &upstreamErr) && upstreamErr.RetryAfter > delay {
			delay = upstreamErr.RetryAfter
			if delay > 5*time.Minute {
				delay = 5 * time.Minute
			}
		}
		if !sleepContext(ctx, delay) {
			return nil, ctx.Err()
		}
	}
	return nil, lastErr
}

func (s *Sampler) recordSamples(ctx context.Context, event Event, scores map[int]int64,
	anomalies map[int]string, now int64) (int, error) {
	ranks := sortedRanks(scores)
	if len(ranks) == 0 {
		return 0, nil
	}
	previous, err := s.store.LatestSamples(ctx, event.Region, event.EventID, ranks)
	if err != nil {
		return 0, err
	}

	heartbeatSeconds := int64(s.cfg.Heartbeat / time.Second)
	changeRows := make([]Sample, 0, len(ranks))
	hbRows := make([]Sample, 0, len(ranks))
	changed := 0
	for _, rank := range ranks {
		score := scores[rank]
		old, ok := previous[rank]
		anomaly := anomalies[rank]
		unchanged := ok && old.Score == score
		if !unchanged {
			if ok && score < old.Score {
				anomaly = joinAnomaly(anomaly, "score_drop")
			}
			changeRows = append(changeRows, Sample{
				Region: event.Region, EventID: event.EventID, Rank: rank,
				Score: score, SampledAt: now, Source: "gateway", Anomaly: anomaly,
			})
			changed++
			continue
		}
		// With a positive Heartbeat interval, each tier's heartbeat deadline is
		// tracked independently so a changing tier cannot starve static tiers.
		// Heartbeat<=0 keeps the legacy zero-value behavior of heartbeating all
		// tiers only on fully unchanged polls.
		if heartbeatSeconds > 0 && now-old.SampledAt >= heartbeatSeconds {
			hbRows = append(hbRows, Sample{
				Region: event.Region, EventID: event.EventID, Rank: rank,
				Score: score, SampledAt: now, Source: "heartbeat", Anomaly: anomaly,
			})
		}
	}
	if heartbeatSeconds <= 0 && changed == 0 {
		for _, rank := range ranks {
			hbRows = append(hbRows, Sample{
				Region: event.Region, EventID: event.EventID, Rank: rank,
				Score: scores[rank], SampledAt: now, Source: "heartbeat",
				Anomaly: anomalies[rank],
			})
		}
	}

	// Insert change and heartbeat rows separately so changes/heartbeats metrics
	// reflect exact committed rows of each kind (ON CONFLICT DO NOTHING can drop
	// same-second duplicate rows) and a rank never collides across the two sets.
	counters := s.metrics.forRegion(event.Region)
	if len(changeRows) > 0 {
		written, err := s.store.InsertSamples(ctx, changeRows)
		if err != nil {
			return changed, err
		}
		if counters != nil {
			counters.changes.Add(uint64(written))
		}
	}
	if len(hbRows) > 0 {
		written, err := s.store.InsertSamples(ctx, hbRows)
		if err != nil {
			return changed, err
		}
		if counters != nil {
			counters.heartbeats.Add(uint64(written))
		}
	}
	return changed, nil
}

func (s *Sampler) recordSuccess(ctx context.Context, event Event, now int64, changed int) {
	streak := s.bumpNoChange(event, changed)
	defaults := State{
		Region: event.Region, EventID: event.EventID,
		IntervalSecond: int(s.cfg.DefaultInterval / time.Second),
	}
	_, err := s.store.UpdateState(ctx, event.Region, event.EventID, defaults, func(state *State) {
		stopped := state.NextDueAt == stopSamplingAt
		override := state.IntervalOverride
		seconds := override
		if seconds <= 0 {
			interval := NextInterval(event.EndAt, now, streak, s.cfg)
			if s.cfg.JitterRatio > 0 {
				spread := s.cfg.JitterRatio
				interval = time.Duration(float64(interval) * (1 + spread*(2*rand.Float64()-1)))
			}
			seconds = int(interval / time.Second)
		}
		if seconds < 1 {
			seconds = 1
		}
		state.LastAttemptAt = now
		state.LastSuccessAt = now
		state.ConsecutiveFailures = 0
		state.LastError = ""
		state.IntervalSecond = seconds
		state.IntervalOverride = override
		if !stopped {
			state.NextDueAt = now + int64(seconds)
		}
	})
	if err != nil && ctx.Err() == nil {
		s.logger.Error("ranking: save sampler state")
	}
}

func (s *Sampler) recordFailure(ctx context.Context, event Event, code string, now int64) {
	defaults := State{
		Region: event.Region, EventID: event.EventID,
		IntervalSecond: int(s.cfg.DefaultInterval / time.Second),
	}
	_, err := s.store.UpdateState(ctx, event.Region, event.EventID, defaults, func(state *State) {
		stopped := state.NextDueAt == stopSamplingAt
		state.LastAttemptAt = now
		state.ConsecutiveFailures++
		state.LastError = code
		backoff := s.cfg.RetryBase
		for i := 1; i < state.ConsecutiveFailures && backoff < 300*time.Second; i++ {
			backoff *= 2
		}
		if backoff > 300*time.Second {
			backoff = 300 * time.Second
		}
		if !stopped {
			state.NextDueAt = now + int64(backoff/time.Second)
		}
	})
	if err != nil && ctx.Err() == nil {
		s.logger.Error("ranking: save sampler state")
	}
}

func (s *Sampler) recordPollLog(ctx context.Context, event Event, now int64, elapsed time.Duration,
	requested, returned int, result, code string) {
	counters := s.metrics.forRegion(event.Region)
	if counters != nil {
		counters.polls.record(result == "ok")
	}
	state, ok, _ := s.store.State(ctx, event.Region, event.EventID)
	interval := int(s.cfg.DefaultInterval / time.Second)
	if ok && state.IntervalSecond > 0 {
		interval = state.IntervalSecond
	}
	if interval <= 0 {
		interval = 60
	}
	log := PollLog{
		Region: event.Region, EventID: event.EventID, PolledAt: now,
		IntervalSecond: interval, DurationMS: elapsed.Milliseconds(),
		TiersRequested: requested, TiersReturned: returned,
		Result: result, ErrorCode: code,
	}
	if err := s.store.InsertPollLog(ctx, log); err != nil {
		if ctx.Err() == nil {
			s.logger.Error("ranking: write poll log")
		}
		return
	}
	if counters != nil && result == "ok" {
		previous, found, err := s.store.previousSuccessfulPoll(ctx, log)
		if err != nil && ctx.Err() == nil {
			s.logger.Error("ranking: read previous successful poll")
		}
		if found && pollGap(previous, log) {
			counters.gaps.Add(1)
		}
	}
}

func (s *Sampler) tiersFor(ctx context.Context, region string) ([]int, error) {
	tiers, err := s.store.Tiers(ctx, region)
	if err != nil {
		return nil, err
	}
	if len(tiers) == 0 {
		tiers = s.cfg.Tiers
	}
	return CopyRanks(tiers), nil
}

func restrictToTiers(scores map[int]int64, anomalies map[int]string, tiers []int) (map[int]int64, map[int]string) {
	if len(tiers) == 0 || len(scores) == 0 {
		return scores, anomalies
	}
	allowed := make(map[int]struct{}, len(tiers))
	for _, rank := range tiers {
		allowed[rank] = struct{}{}
	}
	filteredScores := make(map[int]int64, len(scores))
	filteredAnomalies := make(map[int]string)
	for rank, score := range scores {
		if _, ok := allowed[rank]; !ok {
			continue
		}
		filteredScores[rank] = score
		if anomaly := anomalies[rank]; anomaly != "" {
			filteredAnomalies[rank] = anomaly
		}
	}
	return filteredScores, filteredAnomalies
}

func (s *Sampler) pruneNoChange(active map[string]struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.noChange {
		if _, ok := active[key]; !ok {
			delete(s.noChange, key)
		}
	}
}

func (s *Sampler) bumpNoChange(event Event, changed int) int {
	key := eventKey(event.Region, event.EventID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if changed > 0 {
		s.noChange[key] = 0
		return 0
	}
	s.noChange[key]++
	return s.noChange[key]
}

func (s *Sampler) markBusy(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.busy[key]; ok {
		return false
	}
	s.busy[key] = struct{}{}
	return true
}

func (s *Sampler) unmarkBusy(key string) {
	s.mu.Lock()
	delete(s.busy, key)
	s.mu.Unlock()
}

// NextInterval: the time phase wins inside the last 6 hours; outside it, ten
// unchanged polls double the interval up to the cap.
func NextInterval(endAt, now int64, noChange int, cfg SamplerConfig) time.Duration {
	cfg = normalizeSamplerConfig(cfg)
	remaining := endAt - now
	var interval time.Duration
	switch {
	case endAt > 0 && remaining <= 30*60:
		interval = cfg.FinalInterval
	case endAt > 0 && remaining <= 2*60*60:
		interval = cfg.FastInterval
	case endAt > 0 && remaining <= 6*60*60:
		interval = cfg.DefaultInterval
	case noChange >= 10:
		interval = cfg.DefaultInterval
		for i := 0; i < noChange/10 && interval < cfg.MaxInterval; i++ {
			// Guard before doubling so large noChange or huge intervals cannot
			// overflow int64 Duration into a negative value (clamped to 1s).
			if interval > cfg.MaxInterval/2 {
				interval = cfg.MaxInterval
				break
			}
			interval *= 2
		}
		if interval > cfg.MaxInterval {
			interval = cfg.MaxInterval
		}
	default:
		interval = cfg.DefaultInterval
	}
	if interval < cfg.MinInterval {
		interval = cfg.MinInterval
	}
	if interval > cfg.MaxInterval {
		interval = cfg.MaxInterval
	}
	return interval
}

func upstreamCode(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	var upstreamErr *upstream.Error
	if errors.As(err, &upstreamErr) {
		// HTTP error codes can come from the response body. Persist or log
		// only the fixed vocabulary; never the raw error text.
		switch upstreamErr.Code {
		case "canceled", "timeout", "network", "invalid_request", "not_configured",
			"unauthorized", "forbidden", "not_found", "too_large", "rate_limited", "maintenance", "unavailable":
			return upstreamErr.Code
		default:
			return "upstream_error"
		}
	}
	return "unknown"
}

func joinAnomaly(existing, extra string) string {
	if existing == "" {
		return extra
	}
	return existing + "," + extra
}

func eventKey(region string, eventID int64) string {
	return fmt.Sprintf("%s:%d", region, eventID)
}

func sleepContext(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
