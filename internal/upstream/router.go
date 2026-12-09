package upstream

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"time"
)

// Stats summarizes upstream traffic, fallbacks, and primary gateway circuit state.
type Stats struct {
	GatewayRequests    uint64     `json:"gatewayRequests"`
	GatewayErrors      uint64     `json:"gatewayErrors"`
	GatewayResponses   uint64     `json:"gatewayResponses"`
	GatewayRateLimited uint64     `json:"gatewayRateLimited"`
	OpenRequests       uint64     `json:"openRequests"`
	OpenErrors         uint64     `json:"openErrors"`
	OpenResponses      uint64     `json:"openResponses"`
	OpenRateLimited    uint64     `json:"openRateLimited"`
	Fallbacks          uint64     `json:"fallbacks"`
	CircuitSkips       uint64     `json:"circuitSkips"`
	GatewayCircuitOpen bool       `json:"gatewayCircuitOpen"`
	GatewayOpenUntil   *time.Time `json:"gatewayOpenUntil,omitempty"`
}

type providerCounters struct {
	requests atomic.Uint64
	errors   atomic.Uint64
}

// Router selects a provider per query and can fall back from the self-hosted
// gateway to the Open Platform on transport, rate-limit or 5xx failures.
type Router struct {
	mode    string
	gateway *Gateway
	open    *OpenPlatform
	breaker *circuitBreaker

	gatewayStats providerCounters
	openStats    providerCounters
	fallbacks    atomic.Uint64
	circuitSkips atomic.Uint64
}

func NewRouter(mode string, gateway *Gateway, open *OpenPlatform) *Router {
	return &Router{
		mode:    mode,
		gateway: gateway,
		open:    open,
		breaker: newCircuitBreaker(defaultBreakerThreshold, defaultBreakerCooldown),
	}
}

func (r *Router) Name() string { return "router:" + r.mode }

func (r *Router) GatewayConfigured() bool { return r.gateway != nil && r.gateway.Configured() }
func (r *Router) OpenConfigured() bool    { return r.open != nil && r.open.Configured() }

func (r *Router) Stats() Stats {
	isOpen, until := r.breaker.snapshot(time.Now())
	stats := Stats{
		GatewayRequests:    r.gatewayStats.requests.Load(),
		GatewayErrors:      r.gatewayStats.errors.Load(),
		OpenRequests:       r.openStats.requests.Load(),
		OpenErrors:         r.openStats.errors.Load(),
		Fallbacks:          r.fallbacks.Load(),
		CircuitSkips:       r.circuitSkips.Load(),
		GatewayCircuitOpen: isOpen,
	}
	if r.GatewayConfigured() {
		stats.GatewayRateLimited = r.gateway.rateLimited.Load()
		stats.GatewayResponses = r.gateway.responses.Load()
	}
	if r.OpenConfigured() {
		stats.OpenRateLimited = r.open.rateLimited.Load()
		stats.OpenResponses = r.open.responses.Load()
	}
	if isOpen {
		stats.GatewayOpenUntil = &until
	}
	return stats
}

func (r *Router) callOpen(fn func() ([]byte, error)) ([]byte, error) {
	return callTracked(&r.openStats, fn)
}

func callTracked[T any](stats *providerCounters, fn func() (T, error)) (T, error) {
	stats.requests.Add(1)
	res, err := fn()
	if err != nil {
		stats.errors.Add(1)
	}
	return res, err
}

func route[T any](r *Router, primary, secondary func() (T, error)) (T, error) {
	var zero T
	if r.mode == "openplatform" {
		if !r.OpenConfigured() {
			return zero, notConfigured("openplatform")
		}
		return callTracked(&r.openStats, secondary)
	}
	if r.mode == "gateway" {
		if !r.GatewayConfigured() {
			return zero, notConfigured("gateway")
		}
		return callTracked(&r.gatewayStats, primary)
	}
	// hybrid
	if !r.GatewayConfigured() {
		if !r.OpenConfigured() {
			return zero, notConfigured("hybrid")
		}
		return callTracked(&r.openStats, secondary)
	}
	now := time.Now()
	if r.OpenConfigured() && !r.breaker.allow(now) {
		r.circuitSkips.Add(1)
		return callTracked(&r.openStats, secondary)
	}
	result, err := callTracked(&r.gatewayStats, primary)
	if err == nil {
		r.breaker.recordSuccess()
		return result, nil
	}
	if !IsRetryable(err) {
		// Definitive responses (e.g. 404/400/401/403) prove gateway is healthy.
		r.breaker.recordSuccess()
		return result, err
	}
	r.breaker.recordRetryableFailure(time.Now())
	if !r.OpenConfigured() {
		return result, err
	}
	r.fallbacks.Add(1)
	return callTracked(&r.openStats, secondary)
}

func (r *Router) Profile(ctx context.Context, region, profileID string) (json.RawMessage, error) {
	return route(r,
		func() (json.RawMessage, error) { return r.gateway.Profile(ctx, region, profileID) },
		func() (json.RawMessage, error) { return r.open.Profile(ctx, region, profileID) })
}

func (r *Router) Profiles(ctx context.Context, region string, accountIDs []string) (json.RawMessage, error) {
	return route(r,
		func() (json.RawMessage, error) { return r.gateway.Profiles(ctx, region, accountIDs) },
		func() (json.RawMessage, error) { return r.open.Profiles(ctx, region, accountIDs) })
}

func (r *Router) Favorites(ctx context.Context, region, playerID string) (json.RawMessage, error) {
	return route(r,
		func() (json.RawMessage, error) { return r.gateway.Favorites(ctx, region, playerID) },
		func() (json.RawMessage, error) { return r.open.Favorites(ctx, region, playerID) })
}

func (r *Router) EventRanking(ctx context.Context, region string, eventID int64, ranks []int) (json.RawMessage, error) {
	return route(r,
		func() (json.RawMessage, error) { return r.gateway.EventRanking(ctx, region, eventID, ranks) },
		func() (json.RawMessage, error) { return r.open.EventRanking(ctx, region, eventID, ranks) })
}

func (r *Router) EventDeck(ctx context.Context, region string, eventID int64, playerID string) (json.RawMessage, error) {
	return route(r,
		func() (json.RawMessage, error) { return r.gateway.EventDeck(ctx, region, eventID, playerID) },
		func() (json.RawMessage, error) { return r.open.EventDeck(ctx, region, eventID, playerID) })
}

func (r *Router) GachaRates(ctx context.Context, region string, gachaID int64) (json.RawMessage, error) {
	return route(r,
		func() (json.RawMessage, error) { return r.gateway.GachaRates(ctx, region, gachaID) },
		func() (json.RawMessage, error) { return r.open.GachaRates(ctx, region, gachaID) })
}

func (r *Router) Announcements(ctx context.Context, region, tab string) (json.RawMessage, error) {
	return route(r,
		func() (json.RawMessage, error) { return r.gateway.Announcements(ctx, region, tab) },
		func() (json.RawMessage, error) { return r.open.Announcements(ctx, region, tab) })
}

func (r *Router) ProfileCard(ctx context.Context, region, profileID string, page int) ([]byte, error) {
	return route(r,
		func() ([]byte, error) { return r.gateway.ProfileCard(ctx, region, profileID, page) },
		func() ([]byte, error) { return r.open.ProfileCard(ctx, region, profileID, page) })
}

// Save always uses the Open Platform: the gateway has no save endpoint.
func (r *Router) Save(ctx context.Context, saveServer, accountID string) ([]byte, error) {
	if !r.OpenConfigured() {
		return nil, &Error{Status: http.StatusServiceUnavailable, Code: "not_configured", Message: "OPEN_PLATFORM_APP_KEY is required for saves", Upstream: "starmoe-open-platform"}
	}
	return r.callOpen(func() ([]byte, error) {
		return r.open.Save(ctx, saveServer, accountID)
	})
}

func notConfigured(mode string) *Error {
	return &Error{Status: http.StatusServiceUnavailable, Code: "not_configured", Message: "no upstream is configured for mode " + mode, Upstream: "router"}
}
