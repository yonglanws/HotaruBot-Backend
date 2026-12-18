package upstream

import (
	"testing"
	"time"
)

func TestCeilTimeoutSecondsDoesNotOverflow(t *testing.T) {
	if got := CeilTimeoutSeconds(0); got != 0 {
		t.Fatalf("zero timeout = %d, want 0", got)
	}
	if got := CeilTimeoutSeconds(time.Second); got != 1 {
		t.Fatalf("one second timeout = %d, want 1", got)
	}
	if got := CeilTimeoutSeconds(time.Second + time.Nanosecond); got != 2 {
		t.Fatalf("fractional timeout = %d, want 2", got)
	}
	max := time.Duration(1<<63 - 1)
	got := CeilTimeoutSeconds(max)
	if got != 9223372036 {
		t.Fatalf("max timeout seconds = %d, want 9223372036", got)
	}
	if converted := time.Duration(got) * time.Second; converted <= 0 {
		t.Fatalf("converted max timeout overflowed: %v", converted)
	}
}
