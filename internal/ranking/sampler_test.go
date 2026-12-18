package ranking

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

type fixedClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFixedClock(at time.Time) *fixedClock {
	return &fixedClock{now: at}
}

func (c *fixedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fixedClock) Unix() int64 { return c.Now().Unix() }

func (c *fixedClock) Advance(delta time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(delta)
	c.mu.Unlock()
}

type fakeRankingProvider struct {
	mu        sync.Mutex
	responses [][]byte
	errs      []error
	calls     int
	lastRanks []int
}

func (f *fakeRankingProvider) EventRanking(_ context.Context, _ string, _ int64, ranks []int) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	index := f.calls
	f.calls++
	f.lastRanks = append([]int(nil), ranks...)
	if index < len(f.errs) && f.errs[index] != nil {
		return nil, f.errs[index]
	}
	if index < len(f.responses) {
		return f.responses[index], nil
	}
	if len(f.responses) > 0 {
		return f.responses[len(f.responses)-1], nil
	}
	return json.RawMessage(`{"ranking":[]}`), nil
}

func rankingJSON(scores map[int]int64) []byte {
	type item struct {
		Rank  int   `json:"rank"`
		Point int64 `json:"point"`
	}
	items := make([]item, 0, len(scores))
	for _, rank := range sortedRanks(scores) {
		items = append(items, item{Rank: rank, Point: scores[rank]})
	}
	body, _ := json.Marshal(map[string]any{"ranking": items})
	return body
}

func testSampler(store *Store, provider RankingProvider, clock *fixedClock) *Sampler {
	sampler := NewSampler(store, provider, SamplerConfig{
		Tiers: []int{1, 10, 100}, Heartbeat: 0, MaxRPS: 1000, MaxRetries: 0, JitterRatio: 0,
	}, discardLogger())
	sampler.now = clock.Now
	return sampler
}

func TestSampleEventWritesChangeAndHeartbeat(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	provider := &fakeRankingProvider{responses: [][]byte{
		rankingJSON(map[int]int64{1: 100}),
		rankingJSON(map[int]int64{1: 100}),
		rankingJSON(map[int]int64{1: 120}),
	}}
	sampler := testSampler(store, provider, clock)
	event := Event{Region: "tw", EventID: 42, StartAt: clock.Unix() - 3600, EndAt: clock.Unix() + 10*3600}
	for i := 0; i < 3; i++ {
		if err := sampler.SampleEvent(context.Background(), event); err != nil {
			t.Fatalf("poll %d: %v", i+1, err)
		}
		clock.Advance(time.Minute)
	}
	if got := countSamples(t, store, "gateway"); got != 2 {
		t.Fatalf("change samples = %d, want 2", got)
	}
	if got := countSamples(t, store, "heartbeat"); got != 1 {
		t.Fatalf("heartbeat samples = %d, want 1", got)
	}
	if got := countPollLogs(t, store, "ok"); got != 3 {
		t.Fatalf("ok poll logs = %d, want 3", got)
	}
	state, ok, err := store.State(context.Background(), "tw", 42)
	if err != nil || !ok {
		t.Fatalf("state: %v %v", ok, err)
	}
	if state.LastSuccessAt != clock.Unix()-60 || state.ConsecutiveFailures != 0 {
		t.Fatalf("state: %+v", state)
	}
}

func TestHeartbeatRespectsTheInterval(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	provider := &fakeRankingProvider{responses: [][]byte{
		rankingJSON(map[int]int64{1: 100}),
		rankingJSON(map[int]int64{1: 100}),
	}}
	sampler := NewSampler(store, provider, SamplerConfig{
		Tiers: []int{1}, Heartbeat: 30 * time.Minute, MaxRPS: 1000, MaxRetries: 0, JitterRatio: 0,
	}, discardLogger())
	sampler.now = clock.Now
	event := Event{Region: "tw", EventID: 42, StartAt: clock.Unix() - 3600, EndAt: clock.Unix() + 10*3600}
	if err := sampler.SampleEvent(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Minute)
	if err := sampler.SampleEvent(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if got := countSamples(t, store, "heartbeat"); got != 0 {
		t.Fatalf("heartbeat before the interval: %d", got)
	}
	clock.Advance(30 * time.Minute)
	if err := sampler.SampleEvent(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if got := countSamples(t, store, "heartbeat"); got != 1 {
		t.Fatalf("heartbeat after the interval: %d", got)
	}
}

func TestSampleEventUsesTheRegionTiers(t *testing.T) {
	store := openTestStore(t)
	if err := store.SetTiers(context.Background(), "tw", []int{100, 200}); err != nil {
		t.Fatal(err)
	}
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	provider := &fakeRankingProvider{responses: [][]byte{rankingJSON(map[int]int64{100: 1})}}
	sampler := testSampler(store, provider, clock)
	event := Event{Region: "tw", EventID: 42, StartAt: clock.Unix() - 100, EndAt: clock.Unix() + 3600}
	if err := sampler.SampleEvent(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if len(provider.lastRanks) != 2 || provider.lastRanks[0] != 100 || provider.lastRanks[1] != 200 {
		t.Fatalf("requested ranks: %v", provider.lastRanks)
	}
}

func TestSampleEventStoresOnlyRequestedTiers(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	provider := &fakeRankingProvider{responses: [][]byte{
		[]byte(`{"ranking":[{"rank":1,"point":100.5},{"rank":10,"point":50},{"rank":999,"point":7}]}`),
	}}
	sampler := testSampler(store, provider, clock)
	event := Event{Region: "tw", EventID: 42, StartAt: clock.Unix() - 100, EndAt: clock.Unix() + 3600}
	if err := sampler.SampleEvent(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	latest, err := store.LatestSamples(context.Background(), "tw", 42, []int{1, 10, 999})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := latest[999]; ok {
		t.Fatal("rank outside the requested ladder was stored")
	}
	if latest[1].Score != 101 || latest[1].Anomaly != "rounded_point" || latest[10].Score != 50 {
		t.Fatalf("requested tiers: %+v", latest)
	}
	var returned int
	if err := store.readDB.QueryRow(`SELECT tiers_returned FROM ranking_poll_log LIMIT 1`).Scan(&returned); err != nil {
		t.Fatal(err)
	}
	if returned != 2 {
		t.Fatalf("poll log tiers_returned = %d, want 2", returned)
	}
}

func TestSampleEventRecordsFailureAndBacksOff(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	provider := &fakeRankingProvider{errs: []error{
		&upstream.Error{Status: 500, Code: "upstream_error", Message: "boom", Upstream: "moenotes-api"},
	}}
	sampler := testSampler(store, provider, clock)
	event := Event{Region: "tw", EventID: 42, StartAt: clock.Unix() - 100, EndAt: clock.Unix() + 3600}
	if err := sampler.SampleEvent(context.Background(), event); err == nil {
		t.Fatal("expected the sample to fail")
	}
	if got := countPollLogs(t, store, "error"); got != 1 {
		t.Fatalf("error poll logs = %d, want 1", got)
	}
	var code string
	if err := store.readDB.QueryRow(
		`SELECT error_code FROM ranking_poll_log LIMIT 1`).Scan(&code); err != nil {
		t.Fatal(err)
	}
	if code != "upstream_error" {
		t.Fatalf("error code = %q", code)
	}
	state, ok, err := store.State(context.Background(), "tw", 42)
	if err != nil || !ok {
		t.Fatalf("state: %v %v", ok, err)
	}
	if state.ConsecutiveFailures != 1 {
		t.Fatalf("failures = %d", state.ConsecutiveFailures)
	}
	if state.NextDueAt != clock.Unix()+5 {
		t.Fatalf("next due = %d, want %d", state.NextDueAt, clock.Unix()+5)
	}
	if countSamples(t, store, "gateway") != 0 {
		t.Fatal("a failed poll must not write samples")
	}
}

func TestParseRankingRoundsAndSkipsMissing(t *testing.T) {
	raw := []byte(`{"ranking":[
		{"rank":1,"point":123.6},
		{"rank":2},
		{"rank":3,"point":"99"},
		{"rank":0,"point":5}
	]}`)
	scores, anomalies, err := parseRanking(raw)
	if err != nil {
		t.Fatal(err)
	}
	if scores[1] != 124 || anomalies[1] != "rounded_point" {
		t.Fatalf("rank 1: %d %q", scores[1], anomalies[1])
	}
	if scores[3] != 99 {
		t.Fatalf("string point: %d", scores[3])
	}
	if _, ok := scores[2]; ok {
		t.Fatal("a rank without a point must stay missing")
	}
	if _, ok := scores[0]; ok {
		t.Fatal("rank 0 must be ignored")
	}
}

func TestParseRankingRejectsNegativeAndOutOfRangePoints(t *testing.T) {
	raw := []byte(`{"ranking":[
		{"rank":1,"point":-5},
		{"rank":2,"point":1e300},
		{"rank":3,"point":9223372036854775808},
		{"rank":4,"point":123.5},
		{"rank":5,"point":1e19},
		{"rank":9223372036854775808,"point":10}
	]}`)
	scores, anomalies, err := parseRanking(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(scores) != 1 || scores[4] != 124 || anomalies[4] != "rounded_point" {
		t.Fatalf("unexpected scores=%v anomalies=%v", scores, anomalies)
	}
}

func TestNextInterval(t *testing.T) {
	cfg := SamplerConfig{
		DefaultInterval: 60 * time.Second,
		FastInterval:    30 * time.Second,
		FinalInterval:   15 * time.Second,
		MinInterval:     10 * time.Second,
		MaxInterval:     300 * time.Second,
	}
	const now = int64(1_800_000_000)
	tests := []struct {
		name     string
		endAt    int64
		noChange int
		want     time.Duration
	}{
		{"final sprint", now + 10*60, 0, 15 * time.Second},
		{"last two hours", now + 60*60, 0, 30 * time.Second},
		{"last six hours", now + 4*60*60, 0, 60 * time.Second},
		{"regular", now + 10*60*60, 0, 60 * time.Second},
		{"backoff 10", now + 10*60*60, 10, 120 * time.Second},
		{"backoff 20", now + 10*60*60, 20, 240 * time.Second},
		{"backoff cap", now + 10*60*60, 30, 300 * time.Second},
		{"no window", 0, 0, 60 * time.Second},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := NextInterval(test.endAt, now, test.noChange, cfg)
			if got != test.want {
				t.Fatalf("got %v, want %v", got, test.want)
			}
		})
	}
}

func TestSampleEventLogsWriteFailureAsError(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	provider := &fakeRankingProvider{responses: [][]byte{rankingJSON(map[int]int64{1: 100})}}
	sampler := testSampler(store, provider, clock)
	event := Event{Region: "tw", EventID: 42, StartAt: clock.Unix() - 100, EndAt: clock.Unix() + 3600}
	if _, err := store.writeDB.Exec(`DROP TABLE ranking_samples`); err != nil {
		t.Fatal(err)
	}
	if err := sampler.SampleEvent(context.Background(), event); err == nil {
		t.Fatal("expected sample persistence to fail")
	}
	var result, code string
	if err := store.readDB.QueryRow(`SELECT result, error_code FROM ranking_poll_log LIMIT 1`).Scan(&result, &code); err != nil {
		t.Fatal(err)
	}
	if result != "error" || code != "write_samples" {
		t.Fatalf("write failure poll log = %q/%q, want error/write_samples", result, code)
	}
	if got := countPollLogs(t, store, "ok"); got != 0 {
		t.Fatalf("failed write was logged as ok: %d", got)
	}
}

func TestFetchHonorsRetryAfter(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	provider := &fakeRankingProvider{errs: []error{
		&upstream.Error{Status: 429, Code: "rate_limited", Message: "slow down", RetryAfter: time.Hour},
	}}
	sampler := NewSampler(store, provider, SamplerConfig{
		Tiers: []int{1}, MaxRetries: 1, RetryBase: time.Nanosecond, MaxRPS: 1000, JitterRatio: 0,
	}, discardLogger())
	sampler.now = clock.Now
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	err := sampler.SampleEvent(ctx, Event{Region: "tw", EventID: 42, StartAt: clock.Unix() - 100, EndAt: clock.Unix() + 3600})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("SampleEvent = %v, want context deadline while honoring Retry-After", err)
	}
	provider.mu.Lock()
	calls := provider.calls
	provider.mu.Unlock()
	if calls != 1 {
		t.Fatalf("retried %d times instead of honoring Retry-After", calls)
	}
}
