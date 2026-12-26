package ranking

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRound15NextIntervalOverflowClampsToMax(t *testing.T) {
	got := NextInterval(0, 100, 20, SamplerConfig{
		DefaultInterval: 1 << 62,
		MinInterval:     time.Second,
		MaxInterval:     time.Duration(math.MaxInt64),
	})
	if got != time.Duration(math.MaxInt64) {
		t.Fatalf("NextInterval overflowed: got %v (%d), want MaxInt64 %d", got, int64(got), int64(math.MaxInt64))
	}
	cfg := SamplerConfig{DefaultInterval: 60 * time.Second, MinInterval: 15 * time.Second, MaxInterval: 15 * time.Minute}
	prev := time.Duration(0)
	for noChange := 0; noChange <= 200; noChange++ {
		v := NextInterval(0, 100, noChange, cfg)
		if v < cfg.MinInterval || v > cfg.MaxInterval {
			t.Fatalf("noChange=%d interval %v outside bounds", noChange, v)
		}
		if v < prev {
			t.Fatalf("NextInterval not monotonic: noChange=%d got %v < prev %v", noChange, v, prev)
		}
		prev = v
	}
}

func TestRound15PerTierHeartbeatNotStarvedByChangingTier(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	sampler := NewSampler(store, &fakeRankingProvider{}, SamplerConfig{
		Tiers: []int{1, 10}, Heartbeat: 30 * time.Minute,
		DefaultInterval: time.Minute, MinInterval: 10 * time.Second, MaxInterval: 5 * time.Minute,
		Workers: 1, MaxRetries: 0, MaxRPS: 0, JitterRatio: 0, EnableMetrics: true,
	}, discardLogger())
	sampler.now = clock.Now

	base := clock.Unix()
	event := Event{Region: "tw", EventID: 77, StartAt: base - 3600, EndAt: base + 24*3600}
	// 18 polls every 10 minutes = 3 hours; rank 1 changes every poll, rank 10 static at 500.
	// Poll 0 is the initial baseline (both tiers new -> changed=2); polls 1..17 change only rank 1.
	wantGatewayChanges := 0
	for i := 0; i < 18; i++ {
		changed, err := sampler.recordSamples(context.Background(), event, map[int]int64{1: int64(100 + i), 10: 500}, nil, base+int64(i)*600)
		if err != nil {
			t.Fatal(err)
		}
		wantPoll := 1
		if i == 0 {
			wantPoll = 2
		}
		if changed != wantPoll {
			t.Fatalf("poll %d changed = %d, want %d", i, changed, wantPoll)
		}
		wantGatewayChanges += wantPoll
	}

	samples, err := store.SamplesRange(context.Background(), "tw", 77, []int{10}, 0, base+24*3600)
	if err != nil {
		t.Fatal(err)
	}
	hbRows := 0
	for _, s := range samples {
		if s.Source == "heartbeat" {
			hbRows++
		}
	}
	if hbRows < 4 {
		t.Fatalf("static tier rank=10 heartbeats = %d over 3h (Heartbeat=30m), want >=4; samples total=%d", hbRows, len(samples))
	}
	// Metrics must attribute change and heartbeat rows separately, not all to `changes`.
	counters := sampler.metrics.forRegion("tw")
	gotChanges := counters.changes.Load()
	gotHeartbeats := counters.heartbeats.Load()
	if gotChanges != uint64(wantGatewayChanges) {
		t.Fatalf("changes metric = %d, want %d committed gateway change rows", gotChanges, wantGatewayChanges)
	}
	if gotHeartbeats != uint64(hbRows) {
		t.Fatalf("heartbeats metric = %d, want %d heartbeat rows", gotHeartbeats, hbRows)
	}
}

type semRaceProvider struct {
	mu      sync.Mutex
	calls   map[int64]int
	firstID int64
	firstCh chan int64
	release chan struct{}
}

func (p *semRaceProvider) EventRanking(ctx context.Context, _ string, eventID int64, _ []int) (json.RawMessage, error) {
	p.mu.Lock()
	p.calls[eventID]++
	callNum := p.calls[eventID]
	if p.firstCh != nil {
		p.firstID = eventID
		ch := p.firstCh
		p.firstCh = nil // only the first call blocks & signals
		p.mu.Unlock()
		ch <- eventID
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return rankingJSON(map[int]int64{1: 100}), nil
	}
	p.mu.Unlock()
	_ = callNum
	return rankingJSON(map[int]int64{1: 100}), nil
}

func (p *semRaceProvider) count(id int64) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[id]
}

func TestRound15TickRechecksStopAfterSemaphoreWait(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	mustUpsertEvent(t, store, Event{Region: "tw", EventID: 101, Name: "A", StartAt: clock.Unix() - 3600, EndAt: clock.Unix() + 3600, RankingEnabled: true})
	mustUpsertEvent(t, store, Event{Region: "tw", EventID: 102, Name: "B", StartAt: clock.Unix() - 3600, EndAt: clock.Unix() + 3600, RankingEnabled: true})

	provider := &semRaceProvider{
		calls:   map[int64]int{},
		firstCh: make(chan int64, 1),
		release: make(chan struct{}),
	}
	sampler := NewSampler(store, provider, SamplerConfig{
		Tiers: []int{1}, Heartbeat: 30 * time.Minute, DefaultInterval: time.Minute,
		MinInterval: 10 * time.Second, MaxInterval: time.Minute, Workers: 1, MaxRetries: 0, MaxRPS: 0,
	}, discardLogger())
	sampler.now = clock.Now

	// Both events are due (no state rows yet). tick spawns one goroutine per due event;
	// with Workers=1 only one enters provider and blocks holding sem.
	// Read firstCh into a local before spawning goroutines: EventRanking clears p.firstCh
	// under mu once claimed, so reading the struct field after tick races with that write.
	firstCh := provider.firstCh
	sampler.tick(context.Background())
	firstID := <-firstCh
	otherID := int64(101)
	if firstID == 101 {
		otherID = 102
	}

	// While `otherID` is queued waiting for sem, admin stops it. Its NextDueAt is
	// parked at stopSamplingAt atomically before the single sem token is released.
	_, err := store.UpdateState(context.Background(), "tw", otherID, State{}, func(st *State) {
		st.NextDueAt = stopSamplingAt
	})
	if err != nil {
		t.Fatal(err)
	}
	close(provider.release)
	sampler.sampleWG.Wait()

	if got := provider.count(otherID); got != 0 {
		t.Fatalf("stopped event %d was sampled %d times after admin stop while queued on sem", otherID, got)
	}
	if got := provider.count(firstID); got != 1 {
		t.Fatalf("in-flight event %d sampled %d times, want 1", firstID, got)
	}
}

func TestRound15StatusRecorderFirstHeaderAndUnwrap(t *testing.T) {
	raw := httptest.NewRecorder()
	rec := &statusRecorder{ResponseWriter: raw, status: http.StatusOK}
	rec.WriteHeader(http.StatusServiceUnavailable)
	rec.WriteHeader(http.StatusInternalServerError)
	if rec.status != http.StatusServiceUnavailable || raw.Code != http.StatusServiceUnavailable {
		t.Fatalf("status recorder overwrote first status: rec=%d raw=%d", rec.status, raw.Code)
	}
	u, ok := any(rec).(interface{ Unwrap() http.ResponseWriter })
	if !ok || u.Unwrap() != raw {
		t.Fatal("statusRecorder must implement Unwrap() returning underlying ResponseWriter")
	}
}

func TestRound15StaleSecondsNonNegativeAndSourceControlCharsRejected(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	srv := testServer(t, store, clock)
	if err := store.SaveState(context.Background(), State{
		Region: "tw", EventID: 42, LastSuccessAt: clock.Unix() + 120,
		IntervalSecond: 60, NextDueAt: clock.Unix() + 60,
	}); err != nil {
		t.Fatal(err)
	}
	rec := request(t, srv.Handler(), http.MethodGet, "/v1/events/tw/42/line", "", "api-key")
	if rec.Code != http.StatusOK {
		t.Fatalf("line status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Stale        bool  `json:"stale"`
		StaleSeconds int64 `json:"staleSeconds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.StaleSeconds < 0 {
		t.Fatalf("StaleSeconds negative on clock skew: %d", body.StaleSeconds)
	}

	for _, src := range []string{`"a\tb"`, `"a\x1bb"`, `"a\u007fb"`} {
		payload := `{"region":"tw","source":` + src + `,"events":[{"eventId":991,"name":"x","startAt":1790000000,"endAt":1790600000}]}`
		code := request(t, srv.Handler(), http.MethodPost, "/v1/admin/events/import", payload, "admin-key").Code
		if code != http.StatusBadRequest {
			t.Fatalf("control-character source %s accepted with status %d, want 400", src, code)
		}
	}
	// Normal source with non-ASCII letters remains accepted.
	okPayload := `{"region":"tw","source":"插件同步","events":[{"eventId":992,"name":"x","startAt":1790000000,"endAt":1790600000}]}`
	if code := request(t, srv.Handler(), http.MethodPost, "/v1/admin/events/import", okPayload, "admin-key").Code; code != http.StatusOK {
		t.Fatalf("normal UTF-8 source rejected: %d", code)
	}
}

func TestRound15ClearRankingEnvCoversAllLoadKeys(t *testing.T) {
	t.Setenv("RANKING_API_KEY", "ambient-key-that-should-be-cleared")
	t.Setenv("RANKING_METRICS_ADDR", "127.0.0.1:1")
	clearRankingEnv(t)
	if v := os.Getenv("RANKING_API_KEY"); v != "" {
		t.Fatalf("clearRankingEnv left RANKING_API_KEY=%q", v)
	}
	if v := os.Getenv("RANKING_METRICS_ADDR"); v != "" {
		t.Fatalf("clearRankingEnv left RANKING_METRICS_ADDR=%q", v)
	}
}

func TestRound15RankingConfigRejectsEqualReadAndAdminKeys(t *testing.T) {
	clearRankingEnv(t)
	t.Setenv("RANKING_API_KEY", strings.Repeat("k", 40))
	t.Setenv("RANKING_ADMIN_KEY", strings.Repeat("k", 40))
	cfg, err := LoadConfig()
	if err == nil {
		t.Fatalf("LoadConfig accepted RANKING_API_KEY == RANKING_ADMIN_KEY: %v", cfg)
	}
	if strings.Contains(err.Error(), strings.Repeat("k", 40)) {
		t.Fatal("LoadConfig error leaked key value")
	}
}

func TestRound15RankingConfigStringRedactsSecrets(t *testing.T) {
	sentinels := []string{"SENTINEL_RK_API_998877", "SENTINEL_RK_ADM_998877", "SENTINEL_GW_KEY_998877", "SENTINEL_OP_KEY_998877"}
	cfg := Config{
		APIKey: sentinels[0], AdminKey: sentinels[1],
		GatewayKey: sentinels[2], OpenPlatformKey: sentinels[3],
		ListenAddr: "127.0.0.1:8083", UpstreamMode: "gateway",
	}
	formatted := fmt.Sprintf("%v|%+v|%#v", cfg, cfg, cfg)
	var logBuf bytes.Buffer
	slog.New(slog.NewTextHandler(&logBuf, nil)).Info("cfg", "cfg", cfg)
	combined := formatted + "\n" + logBuf.String()
	for _, s := range sentinels {
		if strings.Contains(combined, s) {
			t.Fatalf("Config formatting/logging leaked secret sentinel %q", s[:12]+"...")
		}
	}
}
