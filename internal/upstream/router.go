package upstream

import (
	"context"
	"encoding/json"
	"net/http"
)

// Router selects a provider per query and can fall back from the self-hosted
// gateway to the Open Platform on transport, rate-limit or 5xx failures.
type Router struct {
	mode    string
	gateway *Gateway
	open    *OpenPlatform
}

func NewRouter(mode string, gateway *Gateway, open *OpenPlatform) *Router {
	return &Router{mode: mode, gateway: gateway, open: open}
}

func (r *Router) Name() string { return "router:" + r.mode }

func (r *Router) GatewayConfigured() bool { return r.gateway != nil && r.gateway.Configured() }
func (r *Router) OpenConfigured() bool    { return r.open != nil && r.open.Configured() }

func (r *Router) json(ctx context.Context, op string, primary, secondary func() (json.RawMessage, error)) (json.RawMessage, error) {
	if r.mode == "openplatform" {
		if !r.OpenConfigured() {
			return nil, notConfigured("openplatform")
		}
		return secondary()
	}
	if r.mode == "gateway" {
		if !r.GatewayConfigured() {
			return nil, notConfigured("gateway")
		}
		return primary()
	}
	// hybrid
	if !r.GatewayConfigured() {
		if !r.OpenConfigured() {
			return nil, notConfigured("hybrid")
		}
		return secondary()
	}
	result, err := primary()
	if err == nil || !IsRetryable(err) || !r.OpenConfigured() {
		return result, err
	}
	return secondary()
}

func (r *Router) bytes(ctx context.Context, op string, primary, secondary func() ([]byte, error)) ([]byte, error) {
	if r.mode == "openplatform" {
		if !r.OpenConfigured() {
			return nil, notConfigured("openplatform")
		}
		return secondary()
	}
	if r.mode == "gateway" {
		if !r.GatewayConfigured() {
			return nil, notConfigured("gateway")
		}
		return primary()
	}
	if !r.GatewayConfigured() {
		if !r.OpenConfigured() {
			return nil, notConfigured("hybrid")
		}
		return secondary()
	}
	result, err := primary()
	if err == nil || !IsRetryable(err) || !r.OpenConfigured() {
		return result, err
	}
	return secondary()
}

func (r *Router) Profile(ctx context.Context, region, profileID string) (json.RawMessage, error) {
	return r.json(ctx, "profile",
		func() (json.RawMessage, error) { return r.gateway.Profile(ctx, region, profileID) },
		func() (json.RawMessage, error) { return r.open.Profile(ctx, region, profileID) })
}

func (r *Router) Profiles(ctx context.Context, region string, accountIDs []string) (json.RawMessage, error) {
	return r.json(ctx, "profiles",
		func() (json.RawMessage, error) { return r.gateway.Profiles(ctx, region, accountIDs) },
		func() (json.RawMessage, error) { return r.open.Profiles(ctx, region, accountIDs) })
}

func (r *Router) Favorites(ctx context.Context, region, playerID string) (json.RawMessage, error) {
	return r.json(ctx, "favorites",
		func() (json.RawMessage, error) { return r.gateway.Favorites(ctx, region, playerID) },
		func() (json.RawMessage, error) { return r.open.Favorites(ctx, region, playerID) })
}

func (r *Router) EventRanking(ctx context.Context, region string, eventID int64, ranks []int) (json.RawMessage, error) {
	return r.json(ctx, "event-ranking",
		func() (json.RawMessage, error) { return r.gateway.EventRanking(ctx, region, eventID, ranks) },
		func() (json.RawMessage, error) { return r.open.EventRanking(ctx, region, eventID, ranks) })
}

func (r *Router) EventDeck(ctx context.Context, region string, eventID int64, playerID string) (json.RawMessage, error) {
	return r.json(ctx, "event-deck",
		func() (json.RawMessage, error) { return r.gateway.EventDeck(ctx, region, eventID, playerID) },
		func() (json.RawMessage, error) { return r.open.EventDeck(ctx, region, eventID, playerID) })
}

func (r *Router) GachaRates(ctx context.Context, region string, gachaID int64) (json.RawMessage, error) {
	return r.json(ctx, "gacha-rates",
		func() (json.RawMessage, error) { return r.gateway.GachaRates(ctx, region, gachaID) },
		func() (json.RawMessage, error) { return r.open.GachaRates(ctx, region, gachaID) })
}

func (r *Router) Announcements(ctx context.Context, region, tab string) (json.RawMessage, error) {
	return r.json(ctx, "announcements",
		func() (json.RawMessage, error) { return r.gateway.Announcements(ctx, region, tab) },
		func() (json.RawMessage, error) { return r.open.Announcements(ctx, region, tab) })
}

func (r *Router) ProfileCard(ctx context.Context, region, profileID string, page int) ([]byte, error) {
	return r.bytes(ctx, "profile-card",
		func() ([]byte, error) { return r.gateway.ProfileCard(ctx, region, profileID, page) },
		func() ([]byte, error) { return r.open.ProfileCard(ctx, region, profileID, page) })
}

// Save always uses the Open Platform: the gateway has no save endpoint.
func (r *Router) Save(ctx context.Context, saveServer, accountID string) ([]byte, error) {
	if !r.OpenConfigured() {
		return nil, &Error{Status: http.StatusServiceUnavailable, Code: "not_configured", Message: "OPEN_PLATFORM_APP_KEY is required for saves", Upstream: "starmoe-open-platform"}
	}
	return r.open.Save(ctx, saveServer, accountID)
}

func notConfigured(mode string) *Error {
	return &Error{Status: http.StatusServiceUnavailable, Code: "not_configured", Message: "no upstream is configured for mode " + mode, Upstream: "router"}
}
