package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestInflightTrackerWaitsForHandlersAndHonorsDrainTimeout(t *testing.T) {
	tracker := &inflightTracker{}
	if !tracker.wait(context.Background()) {
		t.Fatal("empty tracker should be immediately idle")
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	handler := tracker.wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(entered)
		<-release
	}))
	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		close(done)
	}()
	<-entered
	timeoutCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if tracker.wait(timeoutCtx) {
		t.Fatal("tracker reported idle while a handler was still active")
	}
	close(release)
	<-done
	if !tracker.wait(context.Background()) {
		t.Fatal("tracker did not observe handler completion")
	}
}
