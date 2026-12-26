package service

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

type stubArenaStaleLookup struct {
	searchRaw []byte
	windowRaw []byte
	searchErr error
}

func (s *stubArenaStaleLookup) ArenaPlayer(context.Context, string, int64, int64, string) ([]byte, error) {
	if s.searchErr != nil {
		return nil, s.searchErr
	}
	return s.searchRaw, nil
}

func (s *stubArenaStaleLookup) ArenaRankingWindow(context.Context, string, int64, int64, int64) ([]byte, error) {
	return s.windowRaw, nil
}

func TestArenaPlayerStaleFallback(t *testing.T) {
	svc, _ := newTestService(t, &fakeProvider{})
	svc.cfg.CacheTTLEvent = 20 * time.Millisecond
	stub := &stubArenaStaleLookup{
		searchRaw: []byte(`{"region":"tw","seasonId":2,"bandId":1,"profileId":"21111111113","observedAtMs":1797650000000,"row":{"rank":42,"profileId":"21111111113","name":"Test","point":1234}}`),
		windowRaw: []byte(`{"region":"tw","seasonId":2,"bandId":1,"start":42,"end":42,"maxRank":100,"observedAtMs":1797650000000,"rows":[{"rank":42,"profileId":"21111111113","name":"Test","point":1234}]}`),
	}
	svc.SetArenaLookup(stub)

	raw, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111113", 5)
	if err != nil {
		t.Fatalf("initial fetch failed: %v", err)
	}
	var first ArenaPlayerResponse
	if err := json.Unmarshal(raw, &first); err != nil || first.Stale || first.Rank != 42 {
		t.Fatalf("unexpected initial response: %s (%v)", raw, err)
	}

	if _, err := svc.cache.PurgePrefix(context.Background(), "arena-player:"); err != nil {
		t.Fatalf("purge cache failed: %v", err)
	}
	stub.searchErr = &upstream.Error{Status: http.StatusGatewayTimeout, Code: "arena_lookup_timeout", Message: "timeout", Upstream: "haneoka"}
	rawStale, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111113", 5)
	if err != nil {
		t.Fatalf("expected stale fallback on timeout, got %v", err)
	}
	var staleResp ArenaPlayerResponse
	if err := json.Unmarshal(rawStale, &staleResp); err != nil || !staleResp.Stale || staleResp.StaleReason != "arena_lookup_timeout" {
		t.Fatalf("unexpected stale response: %s (%v)", rawStale, err)
	}

	// Ensure stale fallback was NOT written into the fresh cache.
	if _, err := svc.cache.PurgePrefix(context.Background(), "arena-player:"); err != nil {
		t.Fatalf("purge cache failed: %v", err)
	}
	// Definitive 404 must NOT return stale data.
	stub.searchErr = &upstream.Error{Status: http.StatusNotFound, Code: "arena_player_not_found", Message: "not found", Upstream: "haneoka"}
	if _, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111113", 5); err == nil {
		t.Fatalf("expected 404 not to use stale fallback")
	}

	// Expired stale entry must NOT be returned.
	key := cache.Key("arena-player", "tw", "2", "1", "21111111113", "5")
	svc.arenaStaleMu.Lock()
	e := svc.arenaStale[key]
	e.storedAt = time.Now().Add(-arenaStaleTTL - time.Second)
	svc.arenaStale[key] = e
	svc.arenaStaleMu.Unlock()
	stub.searchErr = &upstream.Error{Status: http.StatusServiceUnavailable, Code: "arena_lookup_unavailable", Message: "down", Upstream: "haneoka"}
	if _, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111113", 5); err == nil {
		t.Fatalf("expected expired stale entry not to be returned")
	}
}
