package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestInflightTrackerWaitDoesNotStaleSnapshot(t *testing.T) {
	tracker := &inflightTracker{}
	if !tracker.enter() {
		t.Fatal("fresh tracker rejected handler")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan bool, 1)
	go func() { done <- tracker.wait(ctx) }()
	time.Sleep(20 * time.Millisecond)
	// Atomically replace the idle channel while keeping one handler active so
	// there is no zero-count window the waiter could observe.
	tracker.mu.Lock()
	close(tracker.idle)
	tracker.idle = make(chan struct{})
	tracker.mu.Unlock()
	select {
	case idle := <-done:
		if idle {
			t.Fatal("tracker reported idle while a re-entered handler was active")
		}
	case <-time.After(30 * time.Millisecond):
	}
	tracker.leave()
	if !tracker.wait(context.Background()) {
		t.Fatal("tracker did not observe final idle state")
	}
}

func TestInflightTrackerCloseRejectsNewRequests(t *testing.T) {
	tracker := &inflightTracker{}
	tracker.close()
	called := false
	handler := tracker.wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		called = true
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if called {
		t.Fatal("closed tracker invoked wrapped handler")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	if !tracker.wait(context.Background()) {
		t.Fatal("closed idle tracker should be idle")
	}
}
