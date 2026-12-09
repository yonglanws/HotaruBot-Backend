package upstream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func TestOpenPlatformLimiterRejectsDeadlineBeforeRequest(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(server.Close)
	// A 100s refill interval cannot fit into the request's deadline; no sleeps
	// or timing assertions are needed to distinguish rejection from a dispatch.
	platform := NewOpenPlatform(server.URL, t.Name(), 5, 1, 0.01)
	profile := func() error {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		_, err := platform.Profile(ctx, "tw", "20000000001")
		return err
	}
	if err := profile(); err != nil {
		t.Fatalf("request using the initial token: %v", err)
	}
	var upstreamErr *Error
	if err := profile(); !errors.Is(err, context.DeadlineExceeded) || IsRetryable(err) || !errors.As(err, &upstreamErr) || upstreamErr.Status != 0 || upstreamErr.Code != "timeout" || upstreamErr.Upstream != platform.Name() {
		t.Fatalf("request without time for another token: got %v, want a non-retryable local timeout", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("upstream saw %d requests, want 1 before the rejected wait", got)
	}

	// Restore budget and ensure the sole concurrency slot was released.
	platform.limiter.SetLimit(rate.Inf)
	if err := profile(); err != nil {
		t.Fatalf("request after the rejected wait: %v", err)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("upstream saw %d requests, want 2 after restoring budget", got)
	}
}
