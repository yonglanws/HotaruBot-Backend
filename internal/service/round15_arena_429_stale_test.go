package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

type stubRound15Arena429LookupImpl struct {
	searchRaw  []byte
	windowRaw  []byte
	searchErr  error
	searchHits int
}

func (s *stubRound15Arena429LookupImpl) ArenaPlayer(_ context.Context, _ string, _, _ int64, _ string) ([]byte, error) {
	s.searchHits++
	if s.searchErr != nil {
		return nil, s.searchErr
	}
	return s.searchRaw, nil
}

func (s *stubRound15Arena429LookupImpl) ArenaRankingWindow(_ context.Context, _ string, _, _, _ int64) ([]byte, error) {
	return s.windowRaw, nil
}

func TestRound15ArenaRateLimited429StaleFallbackAndCacheIsolation(t *testing.T) {
	svc, _ := newTestService(t, &fakeProvider{})
	svc.cfg.CacheTTLEvent = time.Minute
	const pid = "21111111111"
	stub := &stubRound15Arena429LookupImpl{
		searchRaw: []byte(`{"region":"tw","seasonId":2,"bandId":1,"profileId":"` + pid + `","observedAtMs":1797650000000,"row":{"rank":42,"profileId":"` + pid + `","name":"Synthetic","point":1234}}`),
		windowRaw: []byte(`{"region":"tw","seasonId":2,"bandId":1,"start":41,"end":43,"maxRank":100,"observedAtMs":1797650000000,"rows":[{"rank":42,"profileId":"` + pid + `","name":"Synthetic","point":1234}]}`),
	}
	svc.SetArenaLookup(stub)

	raw, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, pid, 5)
	if err != nil {
		t.Fatalf("initial fetch failed: %v", err)
	}
	var first ArenaPlayerResponse
	if err := json.Unmarshal(raw, &first); err != nil || first.Stale {
		t.Fatalf("unexpected initial response: %s (%v)", raw, err)
	}

	// Drop fresh L1/L2 cache while keeping the stale fallback table.
	if _, err := svc.cache.PurgePrefix(context.Background(), "arena-player:"); err != nil {
		t.Fatalf("purge cache: %v", err)
	}
	stub.searchErr = &upstream.Error{
		Status: http.StatusTooManyRequests, Code: "arena_lookup_rate_limited",
		Message: "rate limited", Upstream: "haneoka", RetryAfter: 5 * time.Second,
	}
	hitsBefore := stub.searchHits
	staleRaw, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, pid, 5)
	if err != nil {
		t.Fatalf("expected stale fallback on 429 arena_lookup_rate_limited, got %v", err)
	}
	var staleResp ArenaPlayerResponse
	if err := json.Unmarshal(staleRaw, &staleResp); err != nil || !staleResp.Stale || staleResp.StaleReason != "arena_lookup_rate_limited" {
		t.Fatalf("unexpected stale response on 429: %s (%v)", staleRaw, err)
	}

	// Direct L1/L2 lookup via cache.FetchJSON must NOT find the stale payload cached.
	key := cache.Key("arena-player", "tw", "2", "1", pid, "5")
	probeCalls := 0
	probeBytes, err := svc.cache.FetchJSON(context.Background(), key, time.Minute, func(context.Context) ([]byte, error) {
		probeCalls++
		return []byte(`{"probeFresh":true}`), nil
	})
	if err != nil || probeCalls != 1 || string(probeBytes) != `{"probeFresh":true}` {
		t.Fatalf("stale response polluted L1/L2 cache: probeCalls=%d bytes=%s err=%v", probeCalls, probeBytes, err)
	}
	// A second FetchJSON should now hit the probe entry (still not the stale payload).
	if _, err := svc.cache.FetchJSON(context.Background(), key, time.Minute, func(context.Context) ([]byte, error) {
		probeCalls++
		return nil, nil
	}); err != nil || probeCalls != 1 {
		t.Fatalf("probe cache entry unexpectedly missed: calls=%d err=%v", probeCalls, err)
	}
	if _, err := svc.cache.PurgePrefix(context.Background(), "arena-player:"); err != nil {
		t.Fatalf("purge probe cache: %v", err)
	}

	// When upstream recovers, a fresh non-stale response is fetched from upstream.
	stub.searchErr = nil
	freshRaw, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, pid, 5)
	if err != nil {
		t.Fatalf("fresh fetch after recovery failed: %v", err)
	}
	var freshResp ArenaPlayerResponse
	if err := json.Unmarshal(freshRaw, &freshResp); err != nil || freshResp.Stale {
		t.Fatalf("expected fresh non-stale response after recovery, got %s (%v)", freshRaw, err)
	}
	if stub.searchHits <= hitsBefore {
		t.Fatalf("expected upstream to be queried again after stale fallback, hits stayed %d", stub.searchHits)
	}

	// Without an existing stale entry, 429 surfaces as upstream 429 error (not swallowed).
	stub.searchErr = &upstream.Error{Status: http.StatusTooManyRequests, Code: "arena_lookup_rate_limited", Message: "limited", Upstream: "haneoka"}
	_, err = svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111112", 5)
	var up *upstream.Error
	if err == nil || !errors.As(err, &up) || up.Status != 429 || up.Code != "arena_lookup_rate_limited" {
		t.Fatalf("expected 429 rate limited error without stale cache, got %v", err)
	}
}
