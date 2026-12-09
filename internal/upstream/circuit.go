package upstream

import (
	"sync"
	"time"
)

const (
	defaultBreakerThreshold = 5
	defaultBreakerCooldown  = 30 * time.Second
)

type circuitState uint8

const (
	circuitClosed circuitState = iota
	circuitOpen
	circuitHalfOpen
)

// circuitBreaker prevents hybrid mode from stalling on a dead primary gateway
// for UPSTREAM_TIMEOUT on every request.
type circuitBreaker struct {
	mu         sync.Mutex
	threshold  int
	cooldown   time.Duration
	state      circuitState
	generation uint64
	failures   int
	openUntil  time.Time
}

func newCircuitBreaker(threshold int, cooldown time.Duration) *circuitBreaker {
	if threshold < 1 {
		threshold = defaultBreakerThreshold
	}
	if cooldown <= 0 {
		cooldown = defaultBreakerCooldown
	}
	return &circuitBreaker{
		threshold: threshold,
		cooldown:  cooldown,
	}
}

// allow returns a permit for this generation. A slow call from before the
// circuit opened cannot resolve or release the current half-open probe.
func (b *circuitBreaker) allow(now time.Time) (generation uint64, allowed bool) {
	if b == nil {
		return 0, true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case circuitOpen:
		if now.Before(b.openUntil) {
			return 0, false
		}
		b.state = circuitHalfOpen
	case circuitHalfOpen:
		return 0, false
	}
	return b.generation, true
}

func (b *circuitBreaker) finish(generation uint64, err error, now time.Time) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if generation != b.generation {
		return
	}
	if isLocalFailure(err) {
		if b.state == circuitHalfOpen {
			// The cooldown already elapsed. Release only this probe without
			// treating it as either recovery or a reason to start a new cooldown.
			b.state = circuitOpen
			b.generation++
		}
		return
	}
	if !IsRetryable(err) {
		// A successful or definitive response (e.g. 404) proves reachability.
		if b.state == circuitHalfOpen {
			b.state = circuitClosed
			b.generation++
			b.openUntil = time.Time{}
		}
		b.failures = 0
		return
	}
	b.failures++
	if b.state == circuitHalfOpen || b.failures >= b.threshold {
		b.state = circuitOpen
		b.generation++
		b.openUntil = now.Add(b.cooldown)
		b.failures = 0
	}
}

func (b *circuitBreaker) snapshot(now time.Time) (isOpen bool, until time.Time) {
	if b == nil {
		return false, time.Time{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == circuitOpen && now.Before(b.openUntil) {
		return true, b.openUntil.UTC()
	}
	return false, time.Time{}
}
