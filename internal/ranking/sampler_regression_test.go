package ranking

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

type advancingRankingProvider struct {
	clock   *fixedClock
	advance time.Duration
	err     error
	calls   int
}

func (p *advancingRankingProvider) EventRanking(context.Context, string, int64, []int) (json.RawMessage, error) {
	p.calls++
	p.clock.Advance(p.advance)
	return nil, p.err
}

func TestSampleEventBackoffAnchorsToCompletion(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	provider := &advancingRankingProvider{
		clock:   clock,
		advance: 10 * time.Second,
		err:     &upstream.Error{Status: http.StatusInternalServerError, Code: "upstream_error", Message: "boom", Upstream: "moenotes-api"},
	}
	sampler := testSampler(store, provider, clock)
	event := Event{Region: "tw", EventID: 42, StartAt: clock.Unix() - 100, EndAt: clock.Unix() + 3600}
	if err := sampler.SampleEvent(context.Background(), event); err == nil {
		t.Fatal("expected slow failure")
	}
	completion := clock.Unix()
	state, ok, err := store.State(context.Background(), "tw", 42)
	if err != nil || !ok {
		t.Fatalf("state: ok=%v err=%v", ok, err)
	}
	if state.NextDueAt != completion+5 {
		t.Fatalf("next due=%d, want completion+5=%d (start-%d +10s clock advance)", state.NextDueAt, completion+5, 5)
	}
	if state.LastAttemptAt != completion {
		t.Fatalf("last attempt=%d, want completion=%d", state.LastAttemptAt, completion)
	}
	if state.NextDueAt <= clock.Unix() {
		t.Fatal("backoff deadline is already in the past at completion")
	}
}

func TestSampleEventRejectsEmptyOrOutOfLadderRankingResponses(t *testing.T) {
	for _, raw := range []string{`{}`, `{"ranking":[]}`, `{"ranking":[{"rank":999,"point":1}]}`} {
		t.Run(raw, func(t *testing.T) {
			store := openTestStore(t)
			clock := newFixedClock(time.Unix(1_800_000_000, 0))
			provider := &fakeRankingProvider{responses: [][]byte{[]byte(raw)}}
			sampler := testSampler(store, provider, clock)
			event := Event{Region: "tw", EventID: 42, StartAt: clock.Unix() - 100, EndAt: clock.Unix() + 3600}
			err := sampler.SampleEvent(context.Background(), event)
			var upstreamErr *upstream.Error
			if !errors.As(err, &upstreamErr) || upstreamErr.Code != "invalid_response" || upstreamErr.Status != http.StatusBadGateway {
				t.Fatalf("error=%v, want 502 invalid_response", err)
			}
			state, ok, stateErr := store.State(context.Background(), "tw", 42)
			if stateErr != nil || !ok {
				t.Fatalf("state: ok=%v err=%v", ok, stateErr)
			}
			if state.ConsecutiveFailures != 1 || state.LastSuccessAt != 0 {
				t.Fatalf("empty response masked as success: %+v", state)
			}
			var result, code string
			if err := store.readDB.QueryRow(
				`SELECT result, error_code FROM ranking_poll_log LIMIT 1`).Scan(&result, &code); err != nil {
				t.Fatal(err)
			}
			if result != "error" || code != "invalid_response" {
				t.Fatalf("poll log=%q/%q, want error/invalid_response", result, code)
			}
			if countSamples(t, store, "gateway") != 0 {
				t.Fatal("empty response wrote a sample")
			}
		})
	}
}

func TestSampleEventFailsWhenConfiguredTiersCannotBeRead(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	provider := &fakeRankingProvider{responses: [][]byte{rankingJSON(map[int]int64{1: 100})}}
	sampler := testSampler(store, provider, clock)
	event := Event{Region: "tw", EventID: 42, StartAt: clock.Unix() - 100, EndAt: clock.Unix() + 3600}
	if err := store.readDB.Close(); err != nil {
		t.Fatal(err)
	}
	if err := sampler.SampleEvent(context.Background(), event); err == nil {
		t.Fatal("expected tier read failure")
	}
	if provider.calls != 0 {
		t.Fatalf("provider was polled with the default ladder after tier read failure: calls=%d", provider.calls)
	}
	var result, code string
	if err := store.writeDB.QueryRow(
		`SELECT result, error_code FROM ranking_poll_log LIMIT 1`).Scan(&result, &code); err != nil {
		t.Fatal(err)
	}
	if result != "error" || code != "load_tiers" {
		t.Fatalf("poll log=%q/%q, want error/load_tiers", result, code)
	}
	var failures int
	if err := store.writeDB.QueryRow(
		`SELECT consecutive_failures FROM ranking_sampler_state WHERE region='tw' AND event_id=42`).Scan(&failures); err != nil {
		t.Fatal(err)
	}
	if failures != 1 {
		t.Fatalf("consecutive failures=%d, want 1", failures)
	}
}

func TestManualSamplingIntervalOverridePersistsAcrossPolls(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	provider := &fakeRankingProvider{responses: [][]byte{rankingJSON(map[int]int64{1: 100})}}
	sampler := testSampler(store, provider, clock)
	event := Event{Region: "tw", EventID: 42, StartAt: clock.Unix() - 100, EndAt: clock.Unix() + 600}
	handler := testServer(t, store, clock).Handler()
	rec := request(t, handler, http.MethodPost, "/v1/admin/sampling/tw/42",
		`{"action":"start","intervalSeconds":300}`, "admin-key")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin start status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := sampler.SampleEvent(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	state, ok, err := store.State(context.Background(), "tw", 42)
	if err != nil || !ok {
		t.Fatalf("state: ok=%v err=%v", ok, err)
	}
	if state.IntervalSecond != 300 || state.IntervalOverride != 300 || state.NextDueAt != clock.Unix()+300 {
		t.Fatalf("override lost after success: %+v", state)
	}

	provider.errs = []error{nil, &upstream.Error{Status: http.StatusInternalServerError, Code: "upstream_error", Message: "boom", Upstream: "moenotes-api"}}
	clock.Advance(300 * time.Second)
	if err := sampler.SampleEvent(context.Background(), event); err == nil {
		t.Fatal("expected failed poll")
	}
	state, ok, err = store.State(context.Background(), "tw", 42)
	if err != nil || !ok {
		t.Fatalf("state after failure: ok=%v err=%v", ok, err)
	}
	if state.IntervalSecond != 300 || state.IntervalOverride != 300 || state.ConsecutiveFailures != 1 {
		t.Fatalf("override lost after failure: %+v", state)
	}
}

type blockingRankingProvider struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
	err     error
	calls   atomic.Int64
}

func (p *blockingRankingProvider) EventRanking(context.Context, string, int64, []int) (json.RawMessage, error) {
	p.calls.Add(1)
	p.once.Do(func() { close(p.started) })
	<-p.release
	if p.err != nil {
		return nil, p.err
	}
	return rankingJSON(map[int]int64{1: 100}), nil
}

func TestSamplerCompletionPreservesConcurrentAdminStop(t *testing.T) {
	for _, tc := range []struct {
		name    string
		provErr error
	}{
		{name: "success"},
		{name: "failure", provErr: &upstream.Error{Status: http.StatusInternalServerError, Code: "upstream_error", Message: "boom", Upstream: "moenotes-api"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := openTestStore(t)
			clock := newFixedClock(time.Unix(1_800_000_000, 0))
			provider := &blockingRankingProvider{
				started: make(chan struct{}),
				release: make(chan struct{}),
				err:     tc.provErr,
			}
			sampler := testSampler(store, provider, clock)
			event := Event{Region: "tw", EventID: 42, StartAt: clock.Unix() - 100, EndAt: clock.Unix() + 3600}
			done := make(chan error, 1)
			go func() { done <- sampler.SampleEvent(context.Background(), event) }()
			<-provider.started
			handler := testServer(t, store, clock).Handler()
			rec := request(t, handler, http.MethodPost, "/v1/admin/sampling/tw/42",
				`{"action":"stop"}`, "admin-key")
			if rec.Code != http.StatusOK {
				t.Fatalf("admin stop status=%d body=%s", rec.Code, rec.Body.String())
			}
			close(provider.release)
			if err := <-done; (err != nil) != (tc.provErr != nil) {
				t.Fatalf("sample error=%v, want failure=%v", err, tc.provErr != nil)
			}
			state, ok, err := store.State(context.Background(), "tw", 42)
			if err != nil || !ok {
				t.Fatalf("state: ok=%v err=%v", ok, err)
			}
			if state.NextDueAt != stopSamplingAt {
				t.Fatalf("sample completion overwrote admin stop: %+v", state)
			}
			if tc.provErr == nil && (state.LastSuccessAt != clock.Unix() || state.ConsecutiveFailures != 0) {
				t.Fatalf("success state: %+v", state)
			}
			if tc.provErr != nil && state.ConsecutiveFailures != 1 {
				t.Fatalf("failure count: %+v", state)
			}
			sampler.tick(context.Background())
			if got := provider.calls.Load(); got != 1 {
				t.Fatalf("stopped event was polled again: calls=%d", got)
			}
			_ = provider // keep test shape symmetric
		})
	}
}

func TestSamplerCompletionRespectsConcurrentAdminIntervalOverride(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	provider := &blockingRankingProvider{started: make(chan struct{}), release: make(chan struct{})}
	sampler := testSampler(store, provider, clock)
	event := Event{Region: "tw", EventID: 42, StartAt: clock.Unix() - 100, EndAt: clock.Unix() + 3600}
	done := make(chan error, 1)
	go func() { done <- sampler.SampleEvent(context.Background(), event) }()
	<-provider.started
	handler := testServer(t, store, clock).Handler()
	rec := request(t, handler, http.MethodPost, "/v1/admin/sampling/tw/42",
		`{"action":"start","intervalSeconds":300}`, "admin-key")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin start status=%d body=%s", rec.Code, rec.Body.String())
	}
	close(provider.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	state, ok, err := store.State(context.Background(), "tw", 42)
	if err != nil || !ok {
		t.Fatalf("state: ok=%v err=%v", ok, err)
	}
	if state.IntervalOverride != 300 || state.IntervalSecond != 300 || state.NextDueAt != clock.Unix()+300 {
		t.Fatalf("concurrent interval override lost: %+v", state)
	}
}
