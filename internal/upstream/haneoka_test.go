package upstream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestHaneokaArenaPathsAndHeaders(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		if got := r.Header.Get("User-Agent"); got != "HotaruBot-OurNotes/1.0" {
			t.Errorf("user-agent=%q", got)
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	client := NewHaneoka(server.URL, time.Second)
	if _, err := client.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ArenaRankingWindow(context.Background(), "tw", 2, 1, 6101); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/api/v1/game/records/tw/arena/seasons/2/leagues/1/search?profileId=21111111111",
		"/api/v1/game/records/tw/arena/seasons/2/leagues/1/ranking?start=6101",
	}
	if len(paths) != len(want) {
		t.Fatalf("paths=%v", paths)
	}
	for i := range want {
		if paths[i] != want[i] {
			t.Fatalf("path[%d]=%q, want %q", i, paths[i], want[i])
		}
	}
}

func TestHaneokaErrorsAreClassifiedWithoutBodyLeak(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   int
		code   string
	}{
		{http.StatusNotFound, `{"error":{"kind":"not_found","message":"secret detail"}}`, http.StatusNotFound, "arena_player_not_found"},
		{http.StatusTooManyRequests, `{"error":{"kind":"rate_limited"}}`, http.StatusTooManyRequests, "arena_lookup_rate_limited"},
		{http.StatusServiceUnavailable, `{"error":{"kind":"unavailable"}}`, http.StatusServiceUnavailable, "arena_lookup_unavailable"},
		{http.StatusBadRequest, `{"error":{"kind":"invalid_request"}}`, http.StatusBadGateway, "arena_lookup_invalid_request"},
		{http.StatusInternalServerError, `{"error":{"kind":"boom"}}`, http.StatusBadGateway, "arena_lookup_failed"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		client := NewHaneoka(server.URL, time.Second)
		_, err := client.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111")
		server.Close()
		var upstreamErr *Error
		if !errors.As(err, &upstreamErr) {
			t.Fatalf("status=%d: expected upstream.Error, got %T %v", tc.status, err, err)
		}
		if upstreamErr.Status != tc.want || upstreamErr.Code != tc.code {
			t.Fatalf("status=%d: got %d %q, want %d %q", tc.status, upstreamErr.Status, upstreamErr.Code, tc.want, tc.code)
		}
		if upstreamErr.Message == "secret detail" || upstreamErr.Message == "" {
			t.Fatalf("status=%d: unsafe or empty message %q", tc.status, upstreamErr.Message)
		}
	}
}

func TestHaneokaDisabled(t *testing.T) {
	client := NewHaneoka("", time.Second)
	if client.Configured() {
		t.Fatal("empty base must be disabled")
	}
	_, err := client.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111")
	var upstreamErr *Error
	if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusServiceUnavailable || upstreamErr.Code != "arena_lookup_disabled" {
		t.Fatalf("got %v", err)
	}
}

func TestHaneokaTransportFailuresMapToUnavailableOrTimeout(t *testing.T) {
	t.Run("unreachable", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
		url := server.URL
		server.Close()
		client := NewHaneoka(url, time.Second)
		_, err := client.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111")
		var upstreamErr *Error
		if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusServiceUnavailable || upstreamErr.Code != "arena_lookup_unavailable" {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			<-release
		}))
		defer server.Close()
		defer close(release)
		client := NewHaneoka(server.URL, 50*time.Millisecond)
		_, err := client.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111")
		var upstreamErr *Error
		if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusGatewayTimeout || upstreamErr.Code != "arena_lookup_timeout" {
			t.Fatalf("got %v", err)
		}
	})
}

func TestHaneokaDoesNotFollowRedirects(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/internal", http.StatusFound)
	}))
	defer server.Close()
	client := NewHaneoka(server.URL, time.Second)
	_, err := client.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111")
	var upstreamErr *Error
	if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusBadGateway || upstreamErr.Code != "arena_lookup_failed" {
		t.Fatalf("redirect returned %v, want 502 arena_lookup_failed", err)
	}
	if redirected.Load() != 0 {
		t.Fatalf("Haneoka client followed redirect to another target: hits=%d", redirected.Load())
	}
}
