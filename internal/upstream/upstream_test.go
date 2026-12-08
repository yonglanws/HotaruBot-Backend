package upstream

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGatewayProfilePathAndAuth(t *testing.T) {
	var gotPath, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"p","profileId":"21111111111"}}`)
	}))
	defer server.Close()

	gateway := NewGateway(server.URL, "secret-key", 5, 2, 0)
	raw, err := gateway.Profile(context.Background(), "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/tw/profile/21111111111" {
		t.Fatalf("unexpected path: %s", gotPath)
	}
	if gotAuth != "Bearer secret-key" {
		t.Fatalf("unexpected auth: %s", gotAuth)
	}
	if string(raw) == "" {
		t.Fatal("empty body")
	}
}

func TestOpenPlatformSavePath(t *testing.T) {
	var gotPath, gotAccept string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write([]byte("gzip-bytes"))
	}))
	defer server.Close()

	client := NewOpenPlatform(server.URL, "sm_live_test", 5, 2, 0)
	raw, err := client.Save(context.Background(), "intl", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/saves/intl/21111111111" {
		t.Fatalf("unexpected path: %s", gotPath)
	}
	if gotAccept != "application/gzip" {
		t.Fatalf("unexpected accept: %s", gotAccept)
	}
	if string(raw) != "gzip-bytes" {
		t.Fatalf("unexpected body: %s", raw)
	}
}

func TestGatewayClassifiesMaintenance(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"kind":"maintenance"}}`)
	}))
	defer server.Close()

	gateway := NewGateway(server.URL, "secret-key", 5, 2, 0)
	_, err := gateway.Profile(context.Background(), "tw", "21111111111")
	var upstreamErr *Error
	if !asError(err, &upstreamErr) {
		t.Fatalf("expected upstream error, got %v", err)
	}
	if upstreamErr.Status != http.StatusServiceUnavailable || upstreamErr.Code != "maintenance" {
		t.Fatalf("unexpected error: %+v", upstreamErr)
	}
	if upstreamErr.Message == "" {
		t.Fatal("expected a default message")
	}
	if !IsRetryable(err) {
		t.Fatal("503 should be retryable")
	}
}

func TestOpenPlatformNotFoundMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not_found"}`)
	}))
	defer server.Close()

	client := NewOpenPlatform(server.URL, "sm_live_test", 5, 2, 0)
	_, err := client.Save(context.Background(), "intl", "21111111111")
	var upstreamErr *Error
	if !asError(err, &upstreamErr) {
		t.Fatalf("expected upstream error, got %v", err)
	}
	if upstreamErr.Code != "not_found" || upstreamErr.Message != "not found" {
		t.Fatalf("unexpected error: %+v", upstreamErr)
	}
}

func TestRouterFallsBackOnRetryable(t *testing.T) {
	gatewayCalls, openCalls := 0, 0
	gatewayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayCalls++
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"kind":"maintenance"}}`)
	}))
	defer gatewayServer.Close()
	openServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"from-open"}}`)
	}))
	defer openServer.Close()

	router := NewRouter("hybrid", NewGateway(gatewayServer.URL, "gw", 5, 2, 0), NewOpenPlatform(openServer.URL, "op", 5, 2, 0))
	raw, err := router.Profile(context.Background(), "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if gatewayCalls != 1 || openCalls != 1 {
		t.Fatalf("unexpected calls gateway=%d open=%d", gatewayCalls, openCalls)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["playerProfile"].(map[string]any)["id"] != "from-open" {
		t.Fatalf("unexpected payload: %s", raw)
	}
}

func TestRouterDoesNotFallBackOnNotFound(t *testing.T) {
	gatewayCalls, openCalls := 0, 0
	gatewayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayCalls++
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"kind":"not_found"}}`)
	}))
	defer gatewayServer.Close()
	openServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openCalls++
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"from-open"}}`)
	}))
	defer openServer.Close()

	router := NewRouter("hybrid", NewGateway(gatewayServer.URL, "gw", 5, 2, 0), NewOpenPlatform(openServer.URL, "op", 5, 2, 0))
	_, err := router.Profile(context.Background(), "tw", "21111111111")
	if !IsNotFound(err) {
		t.Fatalf("expected 404, got %v", err)
	}
	if gatewayCalls != 1 || openCalls != 0 {
		t.Fatalf("404 must not fall back: gateway=%d open=%d", gatewayCalls, openCalls)
	}
}

func TestGatewayHasNoSave(t *testing.T) {
	gateway := NewGateway("http://127.0.0.1:1", "gw", 1, 1, 0)
	_, err := gateway.Save(context.Background(), "intl", "1")
	var upstreamErr *Error
	if !asError(err, &upstreamErr) || upstreamErr.Code != "unsupported" {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRouterCircuitBreakerOpensAndRecovers(t *testing.T) {
	gatewayHealthy := false
	gatewayCalls, openCalls := 0, 0
	gatewayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayCalls++
		if !gatewayHealthy {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"kind":"maintenance"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"from-gateway"}}`)
	}))
	defer gatewayServer.Close()
	openServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"from-open"}}`)
	}))
	defer openServer.Close()

	router := NewRouter("hybrid", NewGateway(gatewayServer.URL, "gw", 5, 2, 0), NewOpenPlatform(openServer.URL, "op", 5, 2, 0))
	router.breaker = newCircuitBreaker(2, 40*time.Millisecond)

	for i := 0; i < 2; i++ {
		if _, err := router.Profile(context.Background(), "tw", "1"); err != nil {
			t.Fatal(err)
		}
	}
	if gatewayCalls != 2 || openCalls != 2 {
		t.Fatalf("expected 2 failures before open, got gateway=%d open=%d", gatewayCalls, openCalls)
	}
	if !router.Stats().GatewayCircuitOpen {
		t.Fatal("expected gateway circuit to be open")
	}

	// While circuit is open, gateway must be skipped.
	if _, err := router.Profile(context.Background(), "tw", "1"); err != nil {
		t.Fatal(err)
	}
	if gatewayCalls != 2 || openCalls != 3 || router.Stats().CircuitSkips != 1 {
		t.Fatalf("expected circuit skip, got gateway=%d open=%d skips=%d", gatewayCalls, openCalls, router.Stats().CircuitSkips)
	}

	// After cooldown and recovery, half-open probe restores closed state.
	gatewayHealthy = true
	time.Sleep(60 * time.Millisecond)
	raw, err := router.Profile(context.Background(), "tw", "1")
	if err != nil {
		t.Fatal(err)
	}
	if gatewayCalls != 3 || router.Stats().GatewayCircuitOpen {
		t.Fatalf("expected half-open probe recovery, stats=%+v", router.Stats())
	}
	if !strings.Contains(string(raw), "from-gateway") {
		t.Fatalf("expected gateway payload after recovery, got %s", raw)
	}
}

func asError(err error, target **Error) bool {
	value, ok := err.(*Error)
	if ok {
		*target = value
	}
	return ok
}

func TestLimiterIsNilWhenDisabled(t *testing.T) {
	if NewGateway("http://127.0.0.1:1", "gw", 1, 1, 0).limiter != nil {
		t.Fatal("expected no limiter when requestsPerSecond is 0")
	}
	if NewOpenPlatform("http://127.0.0.1:1", "op", 1, 1, 0).limiter != nil {
		t.Fatal("expected no limiter when requestsPerSecond is 0")
	}
}

func TestLimiterIsConfiguredWhenEnabled(t *testing.T) {
	gateway := NewGateway("http://127.0.0.1:1", "gw", 1, 1, 4)
	if gateway.limiter == nil {
		t.Fatal("expected a limiter when requestsPerSecond is positive")
	}
	if got := gateway.limiter.Limit(); got != 4 {
		t.Fatalf("unexpected limit: %v", got)
	}
	if got := gateway.limiter.Burst(); got != 1 {
		t.Fatalf("unexpected burst: %d", got)
	}
}

func TestLimiterSpacesRequests(t *testing.T) {
	const rps = 20.0
	var mu sync.Mutex
	var stamps []time.Time
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		stamps = append(stamps, time.Now())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"p"}}`)
	}))
	defer server.Close()

	gateway := NewGateway(server.URL, "gw", 5, 4, rps)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := gateway.Profile(ctx, "tw", "21111111111"); err != nil {
			t.Fatal(err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(stamps) != 3 {
		t.Fatalf("expected 3 requests, got %d", len(stamps))
	}
	minGap := time.Duration(float64(time.Second) / rps)
	// Allow a small scheduling slack below the theoretical interval.
	slack := 15 * time.Millisecond
	for i := 1; i < len(stamps); i++ {
		gap := stamps[i].Sub(stamps[i-1])
		if gap < minGap-slack {
			t.Fatalf("request %d arrived after %v, want at least %v", i, gap, minGap)
		}
	}
}

func TestLimiterRespectsContextCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"p"}}`)
	}))
	defer server.Close()

	gateway := NewGateway(server.URL, "gw", 5, 4, 0.5)
	// Consume the single burst token.
	if _, err := gateway.Profile(context.Background(), "tw", "21111111111"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := gateway.Profile(ctx, "tw", "21111111111"); err == nil {
		t.Fatal("expected the limiter wait to fail on a cancelled context")
	}
}
