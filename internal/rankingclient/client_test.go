package rankingclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

func TestDisabledClient(t *testing.T) {
	client := New("", "key", "", time.Second)
	if client.Configured() {
		t.Fatal("an empty base must be disabled")
	}
	if _, err := client.Get(context.Background(), "/v1/events/tw", nil); !errors.Is(err, ErrDisabled) {
		t.Fatalf("got %v, want ErrDisabled", err)
	}
}

func TestGetSendsBearerAndQuery(t *testing.T) {
	var auth, path, query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		path = r.URL.Path
		query = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"events":[]}`))
	}))
	defer server.Close()

	client := New(server.URL, "api-key", "admin-key", time.Second)
	payload, err := client.Get(context.Background(), "/v1/events/tw", url.Values{"status": {"ongoing"}})
	if err != nil {
		t.Fatal(err)
	}
	if string(payload) != `{"events":[]}` {
		t.Fatalf("payload: %s", payload)
	}
	if auth != "Bearer api-key" {
		t.Fatalf("auth: %q", auth)
	}
	if path != "/v1/events/tw" || query != "status=ongoing" {
		t.Fatalf("path=%q query=%q", path, query)
	}
}

func TestAdminUsesTheAdminKey(t *testing.T) {
	var auth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"upserted":1}`))
	}))
	defer server.Close()

	client := New(server.URL, "api-key", "admin-key", time.Second)
	if _, err := client.PostAdmin(context.Background(), "/v1/admin/events/import", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer admin-key" {
		t.Fatalf("auth: %q", auth)
	}
}

func TestAdminWithoutKeyIsUnavailable(t *testing.T) {
	client := New("http://127.0.0.1:1", "api-key", "", time.Second)
	_, err := client.PostAdmin(context.Background(), "/v1/admin/events/import", []byte(`{}`))
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("got %v", err)
	}
	if upstreamErr.Status != http.StatusServiceUnavailable || upstreamErr.Code != "ranking_admin_not_configured" {
		t.Fatalf("error: %+v", upstreamErr)
	}
}

func TestErrorMapping(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		retryAfter string
		wantStatus int
		wantCode   string
		wantRetry  time.Duration
	}{
		{"not found", 404, `{"error":{"code":"event_not_found","message":"no event"}}`, "", 404, "event_not_found", 0},
		{"rate limited", 429, `{"error":{"code":"rate_limited"}}`, "7", 429, "rate_limited", 7 * time.Second},
		{"database down", 503, `{"error":{"code":"database_unavailable"}}`, "", 503, "ranking_unavailable", 0},
		{"service unavailable with code", 503, `{"error":{"code":"boom"}}`, "", 502, "ranking_upstream", 0},
		{"service unavailable plain text", 503, `boom`, "", 502, "ranking_upstream", 0},
		{"service unavailable empty", 503, ``, "", 502, "ranking_upstream", 0},
		{"bad gateway", 502, `{"error":{"code":"boom"}}`, "", 502, "ranking_upstream", 0},
		{"server error", 500, `{"error":{"code":"boom"}}`, "", 502, "ranking_upstream", 0},
		{"bad credentials", 401, `{"error":{"code":"unauthorized"}}`, "", 502, "ranking_upstream", 0},
		{"plain text", 500, `boom`, "", 502, "ranking_upstream", 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if test.retryAfter != "" {
					w.Header().Set("Retry-After", test.retryAfter)
				}
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			client := New(server.URL, "key", "admin", time.Second)
			_, err := client.Get(context.Background(), "/v1/events/tw", nil)
			var upstreamErr *upstream.Error
			if !errors.As(err, &upstreamErr) {
				t.Fatalf("got %v", err)
			}
			if upstreamErr.Status != test.wantStatus || upstreamErr.Code != test.wantCode {
				t.Fatalf("got %d/%s, want %d/%s", upstreamErr.Status, upstreamErr.Code, test.wantStatus, test.wantCode)
			}
			if upstreamErr.RetryAfter != test.wantRetry {
				t.Fatalf("retry after: %v", upstreamErr.RetryAfter)
			}
		})
	}
}

func TestCanceledRankingRequestDoesNotCountAsUpstreamFailure(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := New(server.URL, "fixture", "", time.Second)
	done := make(chan error, 1)
	go func() { _, err := client.Get(ctx, "/v1/events/tw", nil); done <- err }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("ranking request did not start")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("wanted local cancellation, got %v", err)
	}
	if stats := client.Stats(); stats.Requests != 1 || stats.Errors != 0 || stats.CircuitOpen {
		t.Fatalf("local cancellation was counted as upstream failure: %+v", stats)
	}
}

func TestTimeoutMapsTo504(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(150 * time.Millisecond)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	client := New(server.URL, "key", "", 20*time.Millisecond)
	_, err := client.Get(context.Background(), "/v1/events/tw", nil)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("got %v", err)
	}
	if upstreamErr.Status != http.StatusGatewayTimeout || upstreamErr.Code != "ranking_timeout" {
		t.Fatalf("error: %+v", upstreamErr)
	}
}

func TestCircuitOpensAfterThreeFailures(t *testing.T) {
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, `{"error":{"code":"boom"}}`, http.StatusInternalServerError)
	}))
	defer server.Close()
	client := New(server.URL, "key", "", time.Second)
	for i := 0; i < 3; i++ {
		if _, err := client.Get(context.Background(), "/v1/events/tw", nil); err == nil {
			t.Fatalf("call %d unexpectedly succeeded", i+1)
		}
	}
	if hits.Load() != 3 {
		t.Fatalf("hits: %d", hits.Load())
	}
	_, err := client.Get(context.Background(), "/v1/events/tw", nil)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("got %v", err)
	}
	if upstreamErr.Status != http.StatusServiceUnavailable || upstreamErr.Code != "ranking_unavailable" {
		t.Fatalf("breaker error: %+v", upstreamErr)
	}
	if hits.Load() != 3 {
		t.Fatalf("open circuit still called upstream: %d", hits.Load())
	}
}

func TestSuccessResetsTheFailureStreak(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		call := calls.Add(1)
		if call == 3 || call == 6 {
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		http.Error(w, `{"error":{"code":"boom"}}`, http.StatusInternalServerError)
	}))
	defer server.Close()
	client := New(server.URL, "key", "", time.Second)
	for i := 0; i < 6; i++ {
		_, _ = client.Get(context.Background(), "/v1/events/tw", nil)
	}
	if calls.Load() != 6 {
		t.Fatalf("circuit opened despite the successful probes: %d", calls.Load())
	}
}

func TestNonJSONSuccessRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html>proxy error</html>`))
	}))
	defer server.Close()
	client := New(server.URL, "key", "", time.Second)
	_, err := client.Get(context.Background(), "/v1/events/tw", nil)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("got %v", err)
	}
	if upstreamErr.Status != http.StatusBadGateway || upstreamErr.Code != "invalid_response" {
		t.Fatalf("unexpected error: %+v", upstreamErr)
	}
}

func TestErrorFieldsAndRetryAfterBounded(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "99999999999999999999")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"` + strings.Repeat("c", 500) +
			`","message":"` + strings.Repeat("错", 1000) + `"}}`))
	}))
	defer server.Close()
	client := New(server.URL, "key", "", time.Second)
	_, err := client.Get(context.Background(), "/v1/events/tw", nil)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("got %v", err)
	}
	if len(upstreamErr.Code) > 64 {
		t.Fatalf("code length=%d", len(upstreamErr.Code))
	}
	if len(upstreamErr.Message) > 512 {
		t.Fatalf("message length=%d", len(upstreamErr.Message))
	}
	if upstreamErr.RetryAfter != 24*time.Hour {
		t.Fatalf("retry after=%v", upstreamErr.RetryAfter)
	}
}

func TestOversizedResponseReturnsTooLargeError(t *testing.T) {
	oversized := strings.Repeat("a", int(maxBody)+128)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":"` + oversized + `"}`))
	}))
	defer server.Close()
	client := New(server.URL, "key", "", time.Second)
	_, err := client.Get(context.Background(), "/v1/events/tw", nil)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("expected upstream error, got %v", err)
	}
	if upstreamErr.Status != http.StatusBadGateway || upstreamErr.Code != "ranking_response_too_large" {
		t.Fatalf("unexpected error: %+v", upstreamErr)
	}
}

func TestAdminWithoutKeyDoesNotOpenCircuit(t *testing.T) {
	client := New("http://127.0.0.1:1", "key", "", time.Second)
	for i := 0; i < breakerFailures+2; i++ {
		_, err := client.PostAdmin(context.Background(), "/v1/admin/events/import", []byte(`{}`))
		var upstreamErr *upstream.Error
		if !errors.As(err, &upstreamErr) || upstreamErr.Code != "ranking_admin_not_configured" {
			t.Fatalf("call %d: got %v", i+1, err)
		}
	}
	if stats := client.Stats(); stats.CircuitOpen {
		t.Fatalf("admin configuration error opened the circuit: %+v", stats)
	}
}

func TestHalfOpenAllowsOnlyOneProbe(t *testing.T) {
	var calls atomic.Int64
	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		call := calls.Add(1)
		if call <= breakerFailures {
			http.Error(w, `{"error":{"code":"boom"}}`, http.StatusInternalServerError)
			return
		}
		if call == breakerFailures+1 {
			close(probeStarted)
			<-releaseProbe
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	client := New(server.URL, "key", "", 2*time.Second)
	for i := 0; i < breakerFailures; i++ {
		if _, err := client.Get(context.Background(), "/v1/events/tw", nil); err == nil {
			t.Fatalf("failure %d unexpectedly succeeded", i+1)
		}
	}
	client.mu.Lock()
	client.openUntil = time.Now().Add(-time.Second)
	client.mu.Unlock()

	probeDone := make(chan error, 1)
	go func() {
		_, err := client.Get(context.Background(), "/v1/events/tw", nil)
		probeDone <- err
	}()
	select {
	case <-probeStarted:
	case <-time.After(time.Second):
		t.Fatal("half-open probe did not start")
	}
	if _, err := client.Get(context.Background(), "/v1/events/tw", nil); err == nil {
		t.Fatal("concurrent call bypassed the half-open probe gate")
	}
	close(releaseProbe)
	if err := <-probeDone; err != nil {
		t.Fatalf("probe failed: %v", err)
	}
	if _, err := client.Get(context.Background(), "/v1/events/tw", nil); err != nil {
		t.Fatalf("circuit did not close after a successful probe: %v", err)
	}
	if calls.Load() != breakerFailures+2 {
		t.Fatalf("upstream calls: %d", calls.Load())
	}
}

func TestDefinitiveResponseResetsFailureStreak(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch calls.Add(1) {
		case 1, 2, 4, 5:
			http.Error(w, `{"error":{"code":"boom"}}`, http.StatusInternalServerError)
		case 3:
			http.Error(w, `{"error":{"code":"event_not_found"}}`, http.StatusNotFound)
		}
	}))
	defer server.Close()
	client := New(server.URL, "key", "", time.Second)
	for i := 0; i < 5; i++ {
		_, _ = client.Get(context.Background(), "/v1/events/tw", nil)
	}
	if stats := client.Stats(); stats.CircuitOpen {
		t.Fatalf("definitive response did not reset the failure streak: %+v", stats)
	}
	if calls.Load() != 5 {
		t.Fatalf("calls = %d, want 5 (breaker opened early)", calls.Load())
	}
}

func TestRankingClientDoesNotFollowRedirects(t *testing.T) {
	var redirected atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
	}))
	defer server.Close()
	client := New(server.URL, "key", "", time.Second)
	_, err := client.Get(context.Background(), "/v1/events/tw", nil)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusBadGateway {
		t.Fatalf("redirect returned %v, want mapped 502", err)
	}
	if redirected.Load() != 0 {
		t.Fatalf("ranking client followed redirect and forwarded bearer: hits=%d", redirected.Load())
	}
}

func TestRankingClientIgnoresStaleInFlightResponses(t *testing.T) {
	var calls atomic.Int32
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseFirst) })
	defer release()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client := New(server.URL, "key", "", 5*time.Second)
	firstResult := make(chan error, 1)
	go func() {
		_, err := client.Get(context.Background(), "/v1/events/tw", nil)
		firstResult <- err
	}()
	<-firstStarted
	for i := 0; i < 3; i++ {
		if _, err := client.Get(context.Background(), "/v1/events/tw", nil); err == nil {
			t.Fatalf("failure call %d unexpectedly succeeded", i+1)
		}
	}
	if calls.Load() != 4 {
		t.Fatalf("calls after opening failures = %d, want 4", calls.Load())
	}
	var upstreamErr *upstream.Error
	if _, err := client.Get(context.Background(), "/v1/events/tw", nil); !errors.As(err, &upstreamErr) ||
		upstreamErr.Status != http.StatusServiceUnavailable || upstreamErr.Code != "ranking_unavailable" {
		t.Fatalf("open circuit call = %v, want 503 ranking_unavailable", err)
	}
	if calls.Load() != 4 {
		t.Fatalf("open circuit reached upstream: calls=%d", calls.Load())
	}

	release()
	select {
	case err := <-firstResult:
		if err != nil {
			t.Fatalf("in-flight success = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("in-flight request did not finish")
	}
	if _, err := client.Get(context.Background(), "/v1/events/tw", nil); !errors.As(err, &upstreamErr) ||
		upstreamErr.Status != http.StatusServiceUnavailable || upstreamErr.Code != "ranking_unavailable" {
		t.Fatalf("post-stale call = %v, want open circuit", err)
	}
	if calls.Load() != 4 {
		t.Fatalf("stale in-flight success reset the cooldown: calls=%d, want 4", calls.Load())
	}
}

func TestErrorResponsesUseFixedSafeCodesAndMessages(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		wantStatus  int
		wantCode    string
		wantMessage string
	}{
		{"validation", 400, `{"error":{"code":"invalid_request","message":"raw sql detail"}}`, 400, "invalid_request", "invalid request"},
		{"unknown validation code", 400, `{"error":{"code":"injected_code","message":"secret"}}`, 400, "invalid_request", "invalid request"},
		{"event missing", 404, `{"error":{"code":"event_not_found","message":"secret path"}}`, 404, "event_not_found", "ranking resource not found"},
		{"unknown not found", 404, `{"error":{"code":"injected","message":"secret"}}`, 404, "not_found", "ranking resource not found"},
		{"rate limited", 429, `{"error":{"code":"rate_limited","message":"secret"}}`, 429, "rate_limited", "ranking request was rate limited"},
		{"database unavailable", 503, `{"error":{"code":"database_unavailable","message":"sqlite secret"}}`, 503, "ranking_unavailable", "ranking service database is unavailable"},
		{"gateway timeout raw", 504, `{"error":{"code":"injected","message":"secret"}}`, 504, "ranking_timeout", "ranking request timed out"},
		{"server error raw", 500, `{"error":{"code":"injected","message":"secret"}}`, 502, "ranking_upstream", "ranking service request failed"},
		{"bad gateway raw", 502, `{"error":{"code":"injected","message":"secret"}}`, 502, "ranking_upstream", "ranking service request failed"},
		{"non-database 503", 503, `{"error":{"code":"injected","message":"secret"}}`, 502, "ranking_upstream", "ranking service request failed"},
		{"credentials", 401, `{"error":{"code":"unauthorized","message":"raw token"}}`, 502, "ranking_upstream", "ranking rejected the cloud credentials"},
		{"forbidden", 403, `{"error":{"code":"forbidden","message":"raw policy"}}`, 502, "ranking_upstream", "ranking rejected the cloud credentials"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			client := New(server.URL, "key", "admin", time.Second)
			_, err := client.Get(context.Background(), "/v1/events/tw", nil)
			var upstreamErr *upstream.Error
			if !errors.As(err, &upstreamErr) {
				t.Fatalf("got %v", err)
			}
			if upstreamErr.Status != test.wantStatus || upstreamErr.Code != test.wantCode || upstreamErr.Message != test.wantMessage {
				t.Fatalf("got %d/%s/%q, want %d/%s/%q", upstreamErr.Status, upstreamErr.Code, upstreamErr.Message, test.wantStatus, test.wantCode, test.wantMessage)
			}
			if strings.Contains(upstreamErr.Message, "secret") || strings.Contains(upstreamErr.Message, "raw") {
				t.Fatalf("leaked raw message: %q", upstreamErr.Message)
			}
		})
	}
}

func TestEmptySuccessResponseIsRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	client := New(server.URL, "key", "", time.Second)
	_, err := client.Get(context.Background(), "/v1/events/tw", nil)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusBadGateway || upstreamErr.Code != "invalid_response" {
		t.Fatalf("empty success response = %v, want 502 invalid_response", err)
	}
}

func TestTransportFailureUsesDocumentedUpstreamCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.Close()
	client := New(server.URL, "key", "", time.Second)
	_, err := client.Get(context.Background(), "/v1/events/tw", nil)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("got %v", err)
	}
	if upstreamErr.Status != http.StatusBadGateway || upstreamErr.Code != "ranking_upstream" || upstreamErr.Message != "ranking service request failed" {
		t.Fatalf("transport error = %+v", upstreamErr)
	}
}
