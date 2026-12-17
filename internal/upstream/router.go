package upstream

import (
	"context"
	"encoding/json"
	"errors"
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

func callTracked[T any](ctx context.Context, stats *providerCounters, routeCount *atomic.Uint64, fn func() (T, error)) (T, error) {
	if err := ctx.Err(); err != nil {
		var zero T
		return zero, localError("router", err, false)
	}
	res, err := fn()
	local := isLocalFailure(err)
	dispatched := !local
	if local {
		var detail *Error
		dispatched = errors.As(err, &detail) && detail.dispatched
	}
	if dispatched {
		stats.requests.Add(1)
		if routeCount != nil {
			routeCount.Add(1)
		}
	}
	if err != nil && !local {
		stats.errors.Add(1)
	}
	return res, err
}

func route[T any](ctx context.Context, r *Router, primary, secondary func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, localError("router", err, false)
	}
	if r.mode == "openplatform" {
		if !r.OpenConfigured() {
			return zero, notConfigured("openplatform")
		}
		return callTracked(ctx, &r.openStats, nil, secondary)
	}
	if r.mode == "gateway" {
		if !r.GatewayConfigured() {
			return zero, notConfigured("gateway")
		}
		return callTracked(ctx, &r.gatewayStats, nil, primary)
	}
	// hybrid
	if !r.GatewayConfigured() {
		if !r.OpenConfigured() {
			return zero, notConfigured("hybrid")
		}
		return callTracked(ctx, &r.openStats, nil, secondary)
	}
	if !r.OpenConfigured() {
		return callTracked(ctx, &r.gatewayStats, nil, primary)
	}
	generation, allowed := r.breaker.allow(time.Now())
	if !allowed {
		return callTracked(ctx, &r.openStats, &r.circuitSkips, secondary)
	}
	result, err := callTracked(ctx, &r.gatewayStats, nil, primary)
	r.breaker.finish(generation, err, time.Now())
	if !IsRetryable(err) {
		return result, err
	}
	return callTracked(ctx, &r.openStats, &r.fallbacks, secondary)
}

func (r *Router) Profile(ctx context.Context, region, profileID string) (json.RawMessage, error) {
	return route(ctx, r,
		func() (json.RawMessage, error) { return r.gateway.Profile(ctx, region, profileID) },
		func() (json.RawMessage, error) { return r.open.Profile(ctx, region, profileID) })
}

func (r *Router) Profiles(ctx context.Context, region string, accountIDs []string) (json.RawMessage, error) {
	return route(ctx, r,
		func() (json.RawMessage, error) { return r.gateway.Profiles(ctx, region, accountIDs) },
		func() (json.RawMessage, error) { return r.open.Profiles(ctx, region, accountIDs) })
}

func (r *Router) Favorites(ctx context.Context, region, playerID string) (json.RawMessage, error) {
	return route(ctx, r,
		func() (json.RawMessage, error) { return r.gateway.Favorites(ctx, region, playerID) },
		func() (json.RawMessage, error) { return r.open.Favorites(ctx, region, playerID) })
}

func (r *Router) EventRanking(ctx context.Context, region string, eventID int64, ranks []int) (json.RawMessage, error) {
	return route(ctx, r,
		func() (json.RawMessage, error) { return r.gateway.EventRanking(ctx, region, eventID, ranks) },
		func() (json.RawMessage, error) { return r.open.EventRanking(ctx, region, eventID, ranks) })
}

func (r *Router) ChallengeRanking(ctx context.Context, region string, challengeMusicID int64) (json.RawMessage, error) {
	return route(ctx, r,
		func() (json.RawMessage, error) { return r.gateway.ChallengeRanking(ctx, region, challengeMusicID) },
		func() (json.RawMessage, error) { return r.open.ChallengeRanking(ctx, region, challengeMusicID) })
}

func (r *Router) ChallengeTotalRanking(ctx context.Context, region string, eventID int64) (json.RawMessage, error) {
	return route(ctx, r,
		func() (json.RawMessage, error) { return r.gateway.ChallengeTotalRanking(ctx, region, eventID) },
		func() (json.RawMessage, error) { return r.open.ChallengeTotalRanking(ctx, region, eventID) })
}

func (r *Router) MusicRanking(ctx context.Context, region string, musicID int64) (json.RawMessage, error) {
	return route(ctx, r,
		func() (json.RawMessage, error) { return r.gateway.MusicRanking(ctx, region, musicID) },
		func() (json.RawMessage, error) { return r.open.MusicRanking(ctx, region, musicID) })
}

func (r *Router) ArenaRanking(ctx context.Context, region string, seasonID, rankingStart, rankingEnd int64, bandID *int64) (json.RawMessage, error) {
	return route(ctx, r,
		func() (json.RawMessage, error) {
			return r.gateway.ArenaRanking(ctx, region, seasonID, rankingStart, rankingEnd, bandID)
		},
		func() (json.RawMessage, error) {
			return r.open.ArenaRanking(ctx, region, seasonID, rankingStart, rankingEnd, bandID)
		})
}

func (r *Router) ArenaDeckTrend(ctx context.Context, region string, seasonID, musicID int64) (json.RawMessage, error) {
	return route(ctx, r,
		func() (json.RawMessage, error) { return r.gateway.ArenaDeckTrend(ctx, region, seasonID, musicID) },
		func() (json.RawMessage, error) { return r.open.ArenaDeckTrend(ctx, region, seasonID, musicID) })
}

func (r *Router) EventDeck(ctx context.Context, region string, eventID int64, playerID string) (json.RawMessage, error) {
	return route(ctx, r,
		func() (json.RawMessage, error) { return r.gateway.EventDeck(ctx, region, eventID, playerID) },
		func() (json.RawMessage, error) { return r.open.EventDeck(ctx, region, eventID, playerID) })
}

func (r *Router) Circle(ctx context.Context, region, circleID string) (json.RawMessage, error) {
	return route(ctx, r,
		func() (json.RawMessage, error) { return r.gateway.Circle(ctx, region, circleID) },
		func() (json.RawMessage, error) { return r.open.Circle(ctx, region, circleID) })
}

func (r *Router) CircleSearch(ctx context.Context, region, name string) (json.RawMessage, error) {
	return route(ctx, r,
		func() (json.RawMessage, error) { return r.gateway.CircleSearch(ctx, region, name) },
		func() (json.RawMessage, error) { return r.open.CircleSearch(ctx, region, name) })
}

func (r *Router) GachaRates(ctx context.Context, region string, gachaID int64) (json.RawMessage, error) {
	return route(ctx, r,
		func() (json.RawMessage, error) { return r.gateway.GachaRates(ctx, region, gachaID) },
		func() (json.RawMessage, error) { return r.open.GachaRates(ctx, region, gachaID) })
}

func (r *Router) Announcements(ctx context.Context, region, tab string) (json.RawMessage, error) {
	return route(ctx, r,
		func() (json.RawMessage, error) { return r.gateway.Announcements(ctx, region, tab) },
		func() (json.RawMessage, error) { return r.open.Announcements(ctx, region, tab) })
}

func (r *Router) ProfileCard(ctx context.Context, region, profileID string, page int) ([]byte, error) {
	return route(ctx, r,
		func() ([]byte, error) { return r.gateway.ProfileCard(ctx, region, profileID, page) },
		func() ([]byte, error) { return r.open.ProfileCard(ctx, region, profileID, page) })
}

// Save always uses the Open Platform: the gateway has no save endpoint.
func (r *Router) Save(ctx context.Context, saveServer, accountID string) ([]byte, error) {
	if !r.OpenConfigured() {
		return nil, &Error{Status: http.StatusServiceUnavailable, Code: "not_configured", Message: "OPEN_PLATFORM_APP_KEY is required for saves", Upstream: "starmoe-open-platform"}
	}
	return callTracked(ctx, &r.openStats, nil, func() ([]byte, error) {
		return r.open.Save(ctx, saveServer, accountID)
	})
}

// Like Save, all pairing and proof requests are Open Platform only.
func (r *Router) StartSaveLink(ctx context.Context, clientID, subject string) (SaveLinkStart, error) {
	if !r.OpenConfigured() {
		return SaveLinkStart{}, notConfigured("openplatform")
	}
	return callTracked(ctx, &r.openStats, nil, func() (SaveLinkStart, error) {
		return r.open.StartSaveLink(ctx, clientID, subject)
	})
}

func (r *Router) SaveLinkStatus(ctx context.Context, clientID, subject, ticket string) (SaveLinkStatus, error) {
	if !r.OpenConfigured() {
		return SaveLinkStatus{}, notConfigured("openplatform")
	}
	return callTracked(ctx, &r.openStats, nil, func() (SaveLinkStatus, error) {
		return r.open.SaveLinkStatus(ctx, clientID, subject, ticket)
	})
}

func (r *Router) VerifySaveOwner(ctx context.Context, clientID, subject, region, profileID string) (SaveOwnerProof, error) {
	if !r.OpenConfigured() {
		return SaveOwnerProof{}, notConfigured("openplatform")
	}
	return callTracked(ctx, &r.openStats, nil, func() (SaveOwnerProof, error) {
		return r.open.VerifySaveOwner(ctx, clientID, subject, region, profileID)
	})
}

func notConfigured(mode string) *Error {
	return &Error{Status: http.StatusServiceUnavailable, Code: "not_configured", Message: "no upstream is configured for mode " + mode, Upstream: "router"}
}
