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
	mu               sync.Mutex
	threshold        int
	cooldown         time.Duration
	state            circuitState
	failures         int
	openUntil        time.Time
	halfOpenInFlight bool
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

func (b *circuitBreaker) allow(now time.Time) bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case circuitClosed:
		return true
	case circuitOpen:
		if now.Before(b.openUntil) {
			return false
		}
		b.state = circuitHalfOpen
		b.halfOpenInFlight = true
		return true
	case circuitHalfOpen:
		if b.halfOpenInFlight {
			return false
		}
		b.halfOpenInFlight = true
		return true
	default:
		return true
	}
}

func (b *circuitBreaker) recordSuccess() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state = circuitClosed
	b.failures = 0
	b.openUntil = time.Time{}
	b.halfOpenInFlight = false
}

func (b *circuitBreaker) recordRetryableFailure(now time.Time) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == circuitHalfOpen {
		b.state = circuitOpen
		b.openUntil = now.Add(b.cooldown)
		b.halfOpenInFlight = false
		return
	}
	b.failures++
	if b.failures >= b.threshold {
		b.state = circuitOpen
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
