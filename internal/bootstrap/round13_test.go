package bootstrap

import (
	"context"
	"testing"
	"time"
)

func TestInflightTrackerWaitRechecksAfterReentry(t *testing.T) {
	tracker := &inflightTracker{}
	if !tracker.enter() {
		t.Fatal("fresh tracker rejected handler")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan bool, 1)
	go func() { done <- tracker.wait(ctx) }()
	time.Sleep(20 * time.Millisecond)
	// Atomically replace the idle channel while keeping one handler active.
	// Using leave+enter in a loop leaves a zero-count window that a waiter can
	// legitimately observe, making the test flaky under scheduler pressure.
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

func TestInflightTrackerCloseRejectsNewHandlers(t *testing.T) {
	tracker := &inflightTracker{}
	if !tracker.enter() {
		t.Fatal("initial handler rejected")
	}
	tracker.close()
	if tracker.enter() {
		t.Fatal("closed tracker admitted a new handler")
	}
	tracker.leave()
	if !tracker.wait(context.Background()) {
		t.Fatal("closed tracker did not become idle after active handler left")
	}
}
