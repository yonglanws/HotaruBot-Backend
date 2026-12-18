package ranking

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

func TestMetricsCountPollsAttemptsCommittedRowsAndGaps(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	unchanged := rankingJSON(map[int]int64{1: 100, 10: 1000})
	changed := rankingJSON(map[int]int64{1: 120, 10: 1000})
	provider := &fakeRankingProvider{
		errs: []error{
			&upstream.Error{Status: 503}, nil, nil, nil,
			&upstream.Error{Status: 403}, nil, nil, nil,
		},
		responses: [][]byte{nil, unchanged, changed, unchanged, nil, []byte(`{"ranking":true}`), unchanged, changed},
	}
	sampler := NewSampler(store, provider, SamplerConfig{
		EnableMetrics: true, Tiers: []int{1, 10}, MaxRetries: 1, RetryBase: time.Nanosecond,
	}, discardLogger())
	sampler.now = clock.Now
	handler := newMetricsHandler(store, sampler, clock.Now)
	tw := Event{Region: "tw", EventID: 42, RankingEnabled: true, StartAt: clock.Unix() - 1000, EndAt: clock.Unix() + 36000}
	jp := tw
	jp.Region = "jp"
	mustUpsertEvent(t, store, tw)
	mustUpsertEvent(t, store, jp)
	sample := func(event Event, wantOK bool) {
		t.Helper()
		if err := sampler.SampleEvent(context.Background(), event); (err == nil) != wantOK {
			t.Fatalf("sampling %s: success=%v, want %v (err=%v)", event.Region, err == nil, wantOK, err)
		}
	}

	sample(tw, true) // A retry succeeds; two change rows commit.
	sample(tw, true) // The new proposed score in the same second conflicts; no row commits.
	clock.Advance(time.Minute)
	sample(tw, true) // Two heartbeat rows.
	clock.Advance(time.Minute)
	sample(tw, false) // A non-retryable provider error.
	sample(jp, false) // Provider success, but the payload fails to parse.
	clock.Advance(2 * time.Minute)
	sample(tw, true) // An exact three-period interval does not make a gap.
	clock.Advance(4 * time.Minute)

	before := scrapeRankingMetrics(t, handler)
	assertRankingMetric(t, before, `ranking_sampler_gap_events{region="tw"}`, 1)
	assertRankingMetric(t, before, `ranking_poll_gaps_total{region="tw"}`, 0)
	sample(tw, true)

	after := scrapeRankingMetrics(t, handler)
	for series, want := range map[string]float64{
		`ranking_polls_total{region="tw",result="ok"}`:                5,
		`ranking_polls_total{region="tw",result="error"}`:             1,
		`ranking_upstream_requests_total{region="tw",result="ok"}`:    5,
		`ranking_upstream_requests_total{region="tw",result="error"}`: 2,
		`ranking_samples_written_total{region="tw",kind="change"}`:    3,
		`ranking_samples_written_total{region="tw",kind="heartbeat"}`: 4,
		`ranking_polls_total{region="jp",result="error"}`:             1,
		`ranking_upstream_requests_total{region="jp",result="ok"}`:    1,
		`ranking_samples_written_total{region="jp",kind="change"}`:    0,
		`ranking_sampler_gap_events{region="tw"}`:                     0,
		`ranking_poll_gaps_total{region="tw"}`:                        1,
	} {
		assertRankingMetric(t, after, series, want)
	}
}

func TestMetricsDoNotCountAnUndispatchedRetry(t *testing.T) {
	store := openTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := metricsProviderFunc(func(context.Context, string, int64, []int) (json.RawMessage, error) {
		cancel()
		return nil, &upstream.Error{Status: 503}
	})
	sampler := NewSampler(store, provider, SamplerConfig{EnableMetrics: true, MaxRetries: 3, RetryBase: time.Second}, discardLogger())
	if err := sampler.SampleEvent(ctx, Event{Region: "tw", EventID: 42}); !errors.Is(err, context.Canceled) {
		t.Fatalf("SampleEvent error = %v, want context canceled", err)
	}
	scrape := scrapeRankingMetrics(t, NewMetricsHandler(store, sampler))
	assertRankingMetric(t, scrape, `ranking_upstream_requests_total{region="tw",result="error"}`, 1)
	assertRankingMetric(t, scrape, `ranking_polls_total{region="tw",result="error"}`, 1)
}

type metricsProviderFunc func(context.Context, string, int64, []int) (json.RawMessage, error)

func (f metricsProviderFunc) EventRanking(ctx context.Context, region string, eventID int64, ranks []int) (json.RawMessage, error) {
	return f(ctx, region, eventID, ranks)
}

func TestMetricsLagUsesEachEligibleEventsInterval(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	now := clock.Unix()
	for _, test := range []struct {
		region     string
		id         int64
		start, end int64
		enabled    bool
		age, due   int64
		interval   int
	}{
		{"tw", 1, now - 1000, now + 9000, true, 120, now, 60},
		{"tw", 2, now - 1000, now + 9000, true, 90, now + 50, 20}, // backoff does not remove a calendar event
		{"tw", 3, now - 1000, now + 9000, false, 900, now, 10},    // disabled
		{"tw", 4, now - 1000, now - 1, true, 900, now, 10},        // recently ended; do not alert during final tail
		{"tw", 5, now - 1000, now - 500, true, 900, now, 10},      // historical
		{"tw", 6, now - 1000, now + 9000, true, 900, stopSamplingAt, 10},
		{"tw", 7, now + 600, now + 9000, true, 900, now, 10}, // future
		{"kr", 8, 0, 0, true, 50, now, 10},                   // manual and due
		{"kr", 9, 0, 0, true, 900, now + 1, 10},              // manual but not due
		{"kr", 10, 0, 0, true, 900, stopSamplingAt, 10},
	} {
		if test.start > 0 {
			mustUpsertEvent(t, store, Event{Region: test.region, EventID: test.id,
				StartAt: test.start, EndAt: test.end, RankingEnabled: test.enabled})
		}
		if err := store.SaveState(context.Background(), State{Region: test.region, EventID: test.id,
			LastSuccessAt: now - test.age, NextDueAt: test.due, IntervalSecond: test.interval}); err != nil {
			t.Fatal(err)
		}
	}
	provider := &fakeRankingProvider{responses: [][]byte{rankingJSON(map[int]int64{1: 100})}}
	sampler := NewSampler(store, provider, SamplerConfig{EnableMetrics: true}, discardLogger())
	scrape := scrapeRankingMetrics(t, newMetricsHandler(store, sampler, clock.Now))
	for series, want := range map[string]float64{
		`ranking_sampler_lag_seconds{region="tw"}`: 120,
		`ranking_sampler_lag_periods{region="tw"}`: 4.5,
		`ranking_sampler_gap_events{region="tw"}`:  1,
		`ranking_sampler_lag_seconds{region="kr"}`: 50,
		`ranking_sampler_lag_periods{region="kr"}`: 5,
		`ranking_sampler_lag_seconds{region="en"}`: 0,
	} {
		assertRankingMetric(t, scrape, series, want)
	}
	disabled := scrapeRankingMetrics(t, newMetricsHandler(store, nil, clock.Now))
	assertRankingMetric(t, disabled, `ranking_sampler_lag_periods{region="tw"}`, 0)
	assertRankingMetric(t, disabled, `ranking_sampler_gap_events{region="tw"}`, 0)
}

func TestMetricsLagBeforeFirstSuccessStartsAtEligibilityOrStartup(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	now := clock.Unix()
	mustUpsertEvent(t, store, Event{Region: "en", EventID: 1, RankingEnabled: true,
		StartAt: now - 10_000, EndAt: now + 600})
	mustUpsertEvent(t, store, Event{Region: "jp", EventID: 2, RankingEnabled: true,
		StartAt: now + 75, EndAt: now + 600})
	if err := store.SaveState(context.Background(), State{Region: "kr", EventID: 3,
		NextDueAt: now + 20, IntervalSecond: 15}); err != nil {
		t.Fatal(err)
	}
	provider := &fakeRankingProvider{responses: [][]byte{rankingJSON(map[int]int64{1: 100})}}
	sampler := NewSampler(store, provider, SamplerConfig{EnableMetrics: true}, discardLogger())
	handler := newMetricsHandler(store, sampler, clock.Now)
	for _, region := range []string{"en", "jp", "kr"} {
		assertRankingMetric(t, scrapeRankingMetrics(t, handler), fmt.Sprintf(`ranking_sampler_lag_seconds{region=%q}`, region), 0)
	}
	clock.Advance(30 * time.Second)
	scrape := scrapeRankingMetrics(t, handler)
	assertRankingMetric(t, scrape, `ranking_sampler_lag_seconds{region="en"}`, 30)
	assertRankingMetric(t, scrape, `ranking_sampler_lag_periods{region="en"}`, 2) // final-phase fallback when no state exists
	assertRankingMetric(t, scrape, `ranking_sampler_lag_seconds{region="jp"}`, 15)
	assertRankingMetric(t, scrape, `ranking_sampler_lag_seconds{region="kr"}`, 10)
}

func TestMetricsManualLagPersistsBetweenPollsUntilStopped(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	provider := &fakeRankingProvider{
		errs: []error{
			&upstream.Error{Status: http.StatusServiceUnavailable},
			&upstream.Error{Status: http.StatusServiceUnavailable},
		},
		responses: [][]byte{rankingJSON(map[int]int64{1: 100})},
	}
	sampler := NewSampler(store, provider, SamplerConfig{
		EnableMetrics: true, DefaultInterval: 10 * time.Second, RetryBase: 30 * time.Second,
	}, discardLogger())
	sampler.now = clock.Now
	handler := newMetricsHandler(store, sampler, clock.Now)
	if err := store.SaveState(ctx, State{Region: "tw", EventID: 42,
		NextDueAt: clock.Unix() + 10, IntervalSecond: 10}); err != nil {
		t.Fatal(err)
	}

	assertLag := func(seconds, gaps float64) {
		t.Helper()
		scrape := scrapeRankingMetrics(t, handler)
		assertRankingMetric(t, scrape, `ranking_sampler_lag_seconds{region="tw"}`, seconds)
		assertRankingMetric(t, scrape, `ranking_sampler_lag_periods{region="tw"}`, seconds/10)
		assertRankingMetric(t, scrape, `ranking_sampler_gap_events{region="tw"}`, gaps)
	}
	poll := func() {
		sampler.tick(ctx)
		sampler.sampleWG.Wait()
	}
	assertLag(0, 0) // No first attempt yet and not due.
	clock.Advance(10 * time.Second)
	poll() // Fails; the next poll is due in 30s.
	clock.Advance(25 * time.Second)
	assertLag(25, 0) // Above the two-period alert threshold, even during backoff.
	clock.Advance(5 * time.Second)
	poll() // Fails again; retry is due in 60s.
	clock.Advance(15 * time.Second)
	assertLag(45, 1) // The second failure does not reset the lag or hide the gap.
	clock.Advance(45 * time.Second)
	poll() // Succeeds and schedules another poll in 10s.
	clock.Advance(5 * time.Second)
	assertLag(5, 0) // Still visible before the next normal poll.

	api := testServer(t, store, clock).Handler()
	if rec := request(t, api, http.MethodPost, "/v1/admin/sampling/tw/42", `{"action":"stop"}`, "admin-key"); rec.Code != http.StatusOK {
		t.Fatalf("stop manual sampling: status %d", rec.Code)
	}
	clock.Advance(30 * time.Second)
	assertLag(0, 0)
}

func TestMetricsExpositionIsBoundedAndIsolated(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	provider := &fakeRankingProvider{responses: [][]byte{rankingJSON(map[int]int64{1: 100})}}
	sampler := NewSampler(store, provider, SamplerConfig{EnableMetrics: true}, discardLogger())
	sampler.now = clock.Now
	untrusted := Event{Region: `outside"region`, EventID: 7654321, Name: `untrusted event name`, RankingEnabled: true,
		StartAt: clock.Unix() - 300, EndAt: clock.Unix() + 300}
	mustUpsertEvent(t, store, untrusted)
	if err := sampler.SampleEvent(context.Background(), untrusted); err != nil {
		t.Fatal(err)
	}
	handler := newMetricsHandler(store, sampler, clock.Now)
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := res.Body.String()
	if !strings.HasSuffix(body, "\n") || strings.Contains(body, "\r") {
		t.Fatal("exposition must use LF and end with a newline")
	}

	scrape := scrapeRankingMetrics(t, handler)
	series := map[string]string{
		"ranking_polls_total": "result", "ranking_upstream_requests_total": "result",
		"ranking_samples_written_total": "kind", "ranking_poll_gaps_total": "counter",
		"ranking_sampler_gap_events": "gauge", "ranking_sampler_lag_seconds": "gauge",
		"ranking_sampler_lag_periods": "gauge", "ranking_db_size_bytes": "gauge",
	}
	for name, dimension := range series {
		kind := "gauge"
		if dimension != "gauge" {
			kind = "counter"
		}
		if strings.Count(body, "# HELP "+name+" ") != 1 || strings.Count(body, "# TYPE "+name+" "+kind+"\n") != 1 {
			t.Errorf("expected exactly one HELP and TYPE for %s", name)
		}
		for _, region := range []string{"en", "jp", "kr", "tw"} {
			labels := fmt.Sprintf(`{region=%q}`, region)
			switch dimension {
			case "result":
				assertRankingMetric(t, scrape, name+fmt.Sprintf(`{region=%q,result="ok"}`, region), 0)
				assertRankingMetric(t, scrape, name+fmt.Sprintf(`{region=%q,result="error"}`, region), 0)
			case "kind":
				assertRankingMetric(t, scrape, name+fmt.Sprintf(`{region=%q,kind="change"}`, region), 0)
				assertRankingMetric(t, scrape, name+fmt.Sprintf(`{region=%q,kind="heartbeat"}`, region), 0)
			default:
				if name != "ranking_db_size_bytes" {
					assertRankingMetric(t, scrape, name+labels, 0)
				}
			}
		}
	}
	if len(scrape) != 41 || scrape["ranking_db_size_bytes"] <= 0 {
		t.Errorf("got %d metric samples and database size %v, want 41 and a positive size", len(scrape), scrape["ranking_db_size_bytes"])
	}
	for _, text := range []string{untrusted.Region, untrusted.Name, "7654321", "event_id", "player_id"} {
		if strings.Contains(body, text) {
			t.Errorf("exposition contains disallowed text %q", text)
		}
	}

	api := NewServer(store, Config{MetricsAddr: "127.0.0.1:0"}, discardLogger()).Handler()
	for _, test := range []struct {
		handler      http.Handler
		method, path string
		want         int
	}{
		{api, http.MethodGet, "/metrics", http.StatusNotFound},
		{handler, http.MethodGet, "/healthz", http.StatusNotFound},
		{handler, http.MethodGet, "/v1/health", http.StatusNotFound},
		{handler, http.MethodPost, "/metrics", http.StatusMethodNotAllowed},
	} {
		rec := httptest.NewRecorder()
		test.handler.ServeHTTP(rec, httptest.NewRequest(test.method, test.path, nil))
		if rec.Code != test.want {
			t.Errorf("%s %s = %d, want %d", test.method, test.path, rec.Code, test.want)
		}
	}

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "ranking metrics unavailable\n" {
		t.Errorf("unavailable scrape: %d %q", rec.Code, rec.Body.String())
	}
}

func TestMetricsConfigurationIsOptIn(t *testing.T) {
	clearRankingEnv(t)
	t.Setenv("RANKING_API_KEY", "test-key")
	for _, test := range []struct{ raw, want string }{{"", ""}, {"  ", ""}, {" 127.0.0.1:9093 ", "127.0.0.1:9093"}} {
		t.Setenv("RANKING_METRICS_ADDR", test.raw)
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.MetricsAddr != test.want || cfg.SamplerConfig().EnableMetrics != (test.want != "") {
			t.Errorf("metrics config for %q: addr=%q, sampler enabled=%v", test.raw, cfg.MetricsAddr, cfg.SamplerConfig().EnableMetrics)
		}
	}
}

func TestMetricsSamplerFailureLogOmitsUpstreamDetails(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	mustUpsertEvent(t, store, Event{Region: "tw", EventID: 1, RankingEnabled: true,
		StartAt: clock.Unix() - 100, EndAt: clock.Unix() + 100})
	const marker = "https://example.invalid/not-for-logs"
	provider := &fakeRankingProvider{errs: []error{&upstream.Error{Status: 502, Code: marker, Message: marker}}}
	var log bytes.Buffer
	sampler := NewSampler(store, provider, SamplerConfig{EnableMetrics: true}, slog.New(slog.NewTextHandler(&log, nil)))
	sampler.now = clock.Now
	sampler.tick(context.Background())
	sampler.sampleWG.Wait()
	if !strings.Contains(log.String(), "sample failed") || strings.Contains(log.String(), marker) {
		t.Errorf("expected a redacted failure log, got %q", log.String())
	}
	scrape := scrapeRankingMetrics(t, newMetricsHandler(store, sampler, clock.Now))
	assertRankingMetric(t, scrape, `ranking_polls_total{region="tw",result="error"}`, 1)
}

func scrapeRankingMetrics(t *testing.T, handler http.Handler) map[string]float64 {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("scrape: status=%d, content type=%q, body=%s", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	result := make(map[string]float64)
	for line := range strings.SplitSeq(rec.Body.String(), "\n") {
		if line == "" || strings.HasPrefix(line, "# ") {
			continue
		}
		name, raw, ok := strings.Cut(line, " ")
		value, err := strconv.ParseFloat(raw, 64)
		if !ok || err != nil {
			t.Fatalf("invalid exposition line %q", line)
		}
		if _, exists := result[name]; exists {
			t.Fatalf("duplicate series %q", name)
		}
		result[name] = value
	}
	return result
}

func assertRankingMetric(t *testing.T, metrics map[string]float64, series string, want float64) {
	t.Helper()
	if got, ok := metrics[series]; !ok || got != want {
		t.Errorf("%s = %v (present: %v), want %v", series, got, ok, want)
	}
}
