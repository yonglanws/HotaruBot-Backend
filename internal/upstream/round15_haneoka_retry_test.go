package upstream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRound15HaneokaPersistent503RetriesExactlyOnce(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"kind":"unavailable"}}`))
	}))
	defer srv.Close()

	client := NewHaneoka(srv.URL, 5*time.Second, 1, 0)
	_, err := client.ArenaPlayer(context.Background(), "tw", 2, 1, "20000000001")
	var ue *Error
	if !errors.As(err, &ue) || ue.Code != "arena_lookup_unavailable" || ue.Status != http.StatusServiceUnavailable {
		t.Fatalf("persistent 503 error = %v, want 503 arena_lookup_unavailable", err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("persistent 503 produced %d HTTP requests, want exactly 2 (1 attempt + 1 retry)", got)
	}
}

func TestRound15HaneokaUnavailableRetryRespectsMinBudgetAndKeeps503(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			// Respond ~10ms before the 600ms budget expires: retry sleep alone
			// is 250ms, so unfixed code sleeps until ~840ms past start.
			time.Sleep(590 * time.Millisecond)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"kind":"unavailable"}}`))
			return
		}
		time.Sleep(300 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	client := NewHaneoka(srv.URL, 600*time.Millisecond, 1, 0)
	start := time.Now()
	_, err := client.ArenaPlayer(context.Background(), "tw", 2, 1, "20000000001")
	elapsed := time.Since(start)

	if got := hits.Load(); got != 1 {
		t.Fatalf("retry attempted with insufficient remaining budget: hits=%d, want 1", got)
	}
	var ue *Error
	if !errors.As(err, &ue) || ue.Code != "arena_lookup_unavailable" || ue.Status != http.StatusServiceUnavailable {
		t.Fatalf("503 was rewritten to another error: %v", err)
	}
	if elapsed > 700*time.Millisecond {
		t.Fatalf("get exceeded configured budget after 503 retry sleep: elapsed=%v (timeout=600ms)", elapsed)
	}
}

func TestRound15HaneokaRetryHonorsLimiter(t *testing.T) {
	var mu sync.Mutex
	var stamps []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		stamps = append(stamps, time.Now())
		n := len(stamps)
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"kind":"unavailable"}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	// RPS=2 with burst=1: second request cannot pass limiter until ~500ms after
	// the first token was consumed, even though the retry sleep is only 250ms.
	client := NewHaneoka(srv.URL, 5*time.Second, 1, 2)
	if _, err := client.ArenaPlayer(context.Background(), "tw", 2, 1, "20000000001"); err != nil {
		t.Fatalf("expected retry to succeed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(stamps) != 2 {
		t.Fatalf("got %d upstream requests, want 2", len(stamps))
	}
	if gap := stamps[1].Sub(stamps[0]); gap < 450*time.Millisecond {
		t.Fatalf("retry bypassed token-bucket limiter: request gap = %v, want >= ~500ms for RPS=2", gap)
	}
}

func TestRound15HaneokaSplitTimeoutLeavesRoomForDelayAndBudget(t *testing.T) {
	need := haneokaFirstAttemptCap + haneokaRetryDelay + haneokaRetryMinBudget
	if haneokaSplitTimeoutFrom < need {
		t.Fatalf("haneokaSplitTimeoutFrom=%v cannot fit firstCap=%v + delay=%v + minBudget=%v (%v)",
			haneokaSplitTimeoutFrom, haneokaFirstAttemptCap, haneokaRetryDelay, haneokaRetryMinBudget, need)
	}
}
