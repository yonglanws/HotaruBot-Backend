package upstream

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOpenPlatformSaveRejectsBodyOver8MiB(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(bytes.Repeat([]byte("x"), maxSaveResponseBytes+1))
	}))
	defer server.Close()
	client := NewOpenPlatform(server.URL, "sm_live_test", 5, 2, 0)
	_, err := client.Save(context.Background(), "intl", "21111111111")
	var upstreamErr *Error
	if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusBadGateway || upstreamErr.Code != "too_large" {
		t.Fatalf("got %v, want 502 too_large", err)
	}
}

func TestClassifyHTTPFillsMissingMessageFromStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":{"code":"unrecognized"}}`))
	}))
	defer server.Close()
	client := NewGateway(server.URL, "secret-key", 5, 2, 0)
	_, err := client.Profile(context.Background(), "tw", "21111111111")
	var upstreamErr *Error
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("got %v", err)
	}
	if upstreamErr.Code != "unrecognized" || upstreamErr.Message != http.StatusText(http.StatusBadGateway) {
		t.Fatalf("unexpected error: %+v", upstreamErr)
	}
}
