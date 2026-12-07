package upstream

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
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

	gateway := NewGateway(server.URL, "secret-key", 5, 2)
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

	client := NewOpenPlatform(server.URL, "sm_live_test", 5, 2)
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

	gateway := NewGateway(server.URL, "secret-key", 5, 2)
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

	client := NewOpenPlatform(server.URL, "sm_live_test", 5, 2)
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

	router := NewRouter("hybrid", NewGateway(gatewayServer.URL, "gw", 5, 2), NewOpenPlatform(openServer.URL, "op", 5, 2))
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

	router := NewRouter("hybrid", NewGateway(gatewayServer.URL, "gw", 5, 2), NewOpenPlatform(openServer.URL, "op", 5, 2))
	_, err := router.Profile(context.Background(), "tw", "21111111111")
	if !IsNotFound(err) {
		t.Fatalf("expected 404, got %v", err)
	}
	if gatewayCalls != 1 || openCalls != 0 {
		t.Fatalf("404 must not fall back: gateway=%d open=%d", gatewayCalls, openCalls)
	}
}

func TestGatewayHasNoSave(t *testing.T) {
	gateway := NewGateway("http://127.0.0.1:1", "gw", 1, 1)
	_, err := gateway.Save(context.Background(), "intl", "1")
	var upstreamErr *Error
	if !asError(err, &upstreamErr) || upstreamErr.Code != "unsupported" {
		t.Fatalf("unexpected error: %v", err)
	}
}

func asError(err error, target **Error) bool {
	value, ok := err.(*Error)
	if ok {
		*target = value
	}
	return ok
}
