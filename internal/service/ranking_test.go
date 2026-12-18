package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

func rankingTestConfig(t *testing.T, base string) config.Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.RankingBase = base
	cfg.RankingAPIKey = "ranking-key"
	cfg.RankingAdminKey = "ranking-admin"
	cfg.RankingClientTimeout = time.Second
	cfg.RankingCacheTTLLine = time.Minute
	cfg.RankingCacheTTLHistory = time.Minute
	cfg.RankingCacheTTLEvents = time.Minute
	return cfg
}

func TestRankingLineCachesCanonicalRanks(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	lastRanks := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		lastRanks = r.URL.Query().Get("ranks")
		mu.Unlock()
		_, _ = w.Write([]byte(`{"tiers":[]}`))
	}))
	defer server.Close()

	svc := newTestServiceWithConfig(t, rankingTestConfig(t, server.URL), &fakeProvider{})
	ranks := []int{10, 1, 100}
	payload, err := svc.RankingLine(context.Background(), "tw", 42, ranks)
	if err != nil {
		t.Fatal(err)
	}
	if string(payload) != `{"tiers":[]}` {
		t.Fatalf("payload: %s", payload)
	}
	if _, err := svc.RankingLine(context.Background(), "tw", 42, []int{1, 10, 100}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("upstream calls = %d, want 1", calls)
	}
	if lastRanks != "1,10,100" {
		t.Fatalf("ranks query = %q", lastRanks)
	}
	if ranks[0] != 10 || ranks[1] != 1 || ranks[2] != 100 {
		t.Fatalf("caller slice was mutated: %v", ranks)
	}
}

func TestRankingEventsCanonicalizesDefaults(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	lastQuery := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		lastQuery = r.URL.RawQuery
		mu.Unlock()
		_, _ = w.Write([]byte(`{"events":[]}`))
	}))
	defer server.Close()

	svc := newTestServiceWithConfig(t, rankingTestConfig(t, server.URL), &fakeProvider{})
	if _, err := svc.RankingEvents(context.Background(), "tw", "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RankingEvents(context.Background(), "tw", "all", 20); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if calls != 1 || lastQuery != "limit=20&status=all" {
		mu.Unlock()
		t.Fatalf("calls=%d query=%q", calls, lastQuery)
	}
	mu.Unlock()

	if _, err := svc.RankingEvents(context.Background(), "tw", "all", 500); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 || lastQuery != "limit=100&status=all" {
		t.Fatalf("calls=%d query=%q", calls, lastQuery)
	}
}

func TestRankingDisabled(t *testing.T) {
	svc := newTestServiceWithConfig(t, testConfig(t), &fakeProvider{})
	if _, err := svc.RankingLine(context.Background(), "tw", 42, nil); !errors.Is(err, ErrRankingDisabled) {
		t.Fatalf("line: %v", err)
	}
	if _, err := svc.RankingEvents(context.Background(), "tw", "all", 20); !errors.Is(err, ErrRankingDisabled) {
		t.Fatalf("events: %v", err)
	}
	if _, err := svc.SyncRankingEvents(context.Background(), json.RawMessage(`{}`)); !errors.Is(err, ErrRankingDisabled) {
		t.Fatalf("sync: %v", err)
	}
}

func TestRankingValidation(t *testing.T) {
	svc := newTestServiceWithConfig(t, rankingTestConfig(t, "http://127.0.0.1:1"), &fakeProvider{})
	ctx := context.Background()
	tests := []struct {
		name string
		call func() error
	}{
		{"bad region", func() error {
			_, err := svc.RankingLine(ctx, "cn", 42, nil)
			return err
		}},
		{"bad event", func() error {
			_, err := svc.RankingLine(ctx, "tw", 0, nil)
			return err
		}},
		{"bad rank", func() error {
			_, err := svc.RankingLine(ctx, "tw", 42, []int{0})
			return err
		}},
		{"too many ranks", func() error {
			ranks := make([]int, 101)
			for i := range ranks {
				ranks[i] = i + 1
			}
			_, err := svc.RankingLine(ctx, "tw", 42, ranks)
			return err
		}},
		{"bad status", func() error {
			_, err := svc.RankingEvents(ctx, "tw", "bogus", 20)
			return err
		}},
		{"bad step", func() error {
			_, err := svc.RankingHistory(ctx, "tw", 42, nil, 0, 0, "2h")
			return err
		}},
		{"inverted window", func() error {
			_, err := svc.RankingHistory(ctx, "tw", 42, nil, 100, 100, "1h")
			return err
		}},
		{"negative from", func() error {
			_, err := svc.RankingHistory(ctx, "tw", 42, nil, -1, 0, "1h")
			return err
		}},
		{"negative to", func() error {
			_, err := svc.RankingHistory(ctx, "tw", 42, nil, 0, -1, "1h")
			return err
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var validation *ValidationError
			if err := test.call(); !errors.As(err, &validation) {
				t.Fatalf("got %v, want a validation error", err)
			}
		})
	}
	_, err := svc.RankingHistory(ctx, "tw", 42, nil, 0, -1, "1h")
	var negativeTo *ValidationError
	if !errors.As(err, &negativeTo) || negativeTo.Field != "to" {
		t.Fatalf("negative to = %v, want to validation error", err)
	}
}

func TestRankingSyncUsesAdminKey(t *testing.T) {
	var auth string
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		body, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"upserted":2}`))
	}))
	defer server.Close()

	svc := newTestServiceWithConfig(t, rankingTestConfig(t, server.URL), &fakeProvider{})
	payload, err := svc.SyncRankingEvents(context.Background(), json.RawMessage(`{"region":"tw","events":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(payload) != `{"upserted":2}` {
		t.Fatalf("payload: %s", payload)
	}
	if auth != "Bearer ranking-admin" {
		t.Fatalf("auth: %q", auth)
	}
	if string(body) != `{"region":"tw","events":[]}` {
		t.Fatalf("body: %s", body)
	}
}

func TestRankingProxyPassesUpstreamErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"event_not_found","message":"no such event"}}`))
	}))
	defer server.Close()

	svc := newTestServiceWithConfig(t, rankingTestConfig(t, server.URL), &fakeProvider{})
	_, err := svc.RankingLine(context.Background(), "tw", 42, nil)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("got %v", err)
	}
	if upstreamErr.Status != http.StatusNotFound || upstreamErr.Code != "event_not_found" {
		t.Fatalf("error: %+v", upstreamErr)
	}
}
