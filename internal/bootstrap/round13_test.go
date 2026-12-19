package bootstrap

import (
	"context"
	"testing"
	"time"
)

func TestInflightTrackerWaitRechecksAfterReentry(t *testing.T) {
	tracker := &inflightTracker{}
	tracker.enter()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan bool, 1)
	go func() { done <- tracker.wait(ctx) }()
	time.Sleep(20 * time.Millisecond)
	for i := 0; i < 100; i++ {
		tracker.leave()
		tracker.enter()
	}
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
