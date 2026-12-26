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

func TestHaneokaRetriesTransient503Once(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"kind":"unavailable"}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	client := NewHaneoka(server.URL, 5*time.Second, 1, 0)
	got, err := client.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111113")
	if err != nil {
		t.Fatalf("expected retry to succeed, got %v", err)
	}
	if string(got) != `{"ok":true}` || hits.Load() != 2 {
		t.Fatalf("unexpected result=%q hits=%d", got, hits.Load())
	}
}

func TestHaneokaDoesNotRetryDefinitiveOrCanceledErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		code   string
	}{
		{"404", http.StatusNotFound, "arena_player_not_found"},
		{"429", http.StatusTooManyRequests, "arena_lookup_rate_limited"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{}`))
			}))
			defer server.Close()

			client := NewHaneoka(server.URL, 5*time.Second, 1, 0)
			_, err := client.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111113")
			var upstreamErr *Error
			if !errors.As(err, &upstreamErr) || upstreamErr.Code != tc.code {
				t.Fatalf("expected %s, got %v", tc.code, err)
			}
			if hits.Load() != 1 {
				t.Fatalf("expected no retry, got %d hits", hits.Load())
			}
		})
	}

	var canceledHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		canceledHits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := NewHaneoka(server.URL, 5*time.Second, 1, 0)
	if _, err := client.ArenaPlayer(ctx, "tw", 2, 1, "21111111113"); err == nil {
		t.Fatalf("expected canceled error")
	}
	if canceledHits.Load() != 0 {
		t.Fatalf("expected zero hits on pre-canceled ctx, got %d", canceledHits.Load())
	}
}
