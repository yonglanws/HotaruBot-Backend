package upstream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestUpstream429RatioUsesReceivedResponses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	up := NewRouter("gateway", NewGateway(srv.URL, t.Name(), 2, 1, 1), nil)
	if _, err := up.Favorites(t.Context(), "tw", "synthetic"); err == nil {
		t.Fatal("expected the gateway to reject the first call")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
	defer cancel()
	if _, err := up.Favorites(ctx, "tw", "synthetic"); err == nil {
		t.Fatal("expected the second call to time out before dispatch")
	}
	stats := up.Stats()
	if stats.GatewayRequests != 1 || stats.GatewayErrors != 1 || stats.GatewayResponses != 1 || stats.GatewayRateLimited != 1 {
		t.Fatalf("local limiter rejection was attributed to the provider: %+v", stats)
	}
}
