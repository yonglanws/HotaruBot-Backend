package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"
)

// Haneoka is the public game-records client used for Arena personal lookup.
// It is separate from Provider because neither the self-hosted gateway nor
// the Open Platform contract exposes a profileId -> Arena rank lookup.
type Haneoka struct {
	base    string
	client  *http.Client
	maxBody int64
	sem     chan struct{}
	limiter *rate.Limiter
}

const haneokaMaxBody = 8 << 20

// NewHaneoka builds the public arena lookup client with the same bounded
// concurrency and optional client-side token bucket as the game upstreams.
func NewHaneoka(base string, timeout time.Duration, concurrency int, requestsPerSecond float64) *Haneoka {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if concurrency < 1 {
		concurrency = 1
	}
	var limiter *rate.Limiter
	if requestsPerSecond > 0 {
		limiter = rate.NewLimiter(rate.Limit(requestsPerSecond), 1)
	}
	return &Haneoka{
		base: strings.TrimRight(strings.TrimSpace(base), "/"),
		client: &http.Client{
			Timeout: timeout,
			// Public lookup responses must not redirect the cloud to another
			// target (including loopback or internal addresses).
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		maxBody: haneokaMaxBody,
		sem:     make(chan struct{}, concurrency),
		limiter: limiter,
	}
}

func (h *Haneoka) Configured() bool { return h != nil && h.base != "" }

func (h *Haneoka) arenaPath(region string, seasonID, bandID int64, action string) string {
	return "/api/v1/game/records/" + url.PathEscape(region) + "/arena/seasons/" +
		strconv.FormatInt(seasonID, 10) + "/leagues/" + strconv.FormatInt(bandID, 10) + "/" + action
}

// ArenaPlayer returns the raw search response for one public profile id.
func (h *Haneoka) ArenaPlayer(ctx context.Context, region string, seasonID, bandID int64, profileID string) ([]byte, error) {
	query := url.Values{}
	query.Set("profileId", profileID)
	return h.get(ctx, h.arenaPath(region, seasonID, bandID, "search"), query)
}

// ArenaRankingWindow returns the raw ranking page starting at start.
func (h *Haneoka) ArenaRankingWindow(ctx context.Context, region string, seasonID, bandID, start int64) ([]byte, error) {
	query := url.Values{}
	query.Set("start", strconv.FormatInt(start, 10))
	return h.get(ctx, h.arenaPath(region, seasonID, bandID, "ranking"), query)
}

func (h *Haneoka) get(ctx context.Context, path string, query url.Values) ([]byte, error) {
	if !h.Configured() {
		return nil, &Error{Status: http.StatusServiceUnavailable, Code: "arena_lookup_disabled", Message: "arena lookup is not configured", Upstream: "haneoka"}
	}
	if err := ctx.Err(); err != nil {
		return nil, haneokaTransportError(ctx, err)
	}
	if h.sem != nil {
		select {
		case h.sem <- struct{}{}:
			defer func() { <-h.sem }()
		case <-ctx.Done():
			return nil, haneokaTransportError(ctx, ctx.Err())
		}
	}
	if h.limiter != nil {
		if err := h.limiter.Wait(ctx); err != nil {
			cause := ctx.Err()
			if cause == nil {
				cause = context.DeadlineExceeded
			}
			return nil, haneokaTransportError(ctx, cause)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, haneokaTransportError(ctx, err)
	}
	endpoint := h.base + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, arenaLookupUnavailable()
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "HotaruBot-OurNotes/1.0")
	response, err := h.client.Do(request)
	if err != nil {
		return nil, haneokaTransportError(ctx, err)
	}
	defer func() { _ = response.Body.Close() }()
	payload, readErr := io.ReadAll(io.LimitReader(response.Body, h.maxBody+1))
	if readErr != nil {
		return nil, haneokaTransportError(ctx, readErr)
	}
	if int64(len(payload)) > h.maxBody {
		return nil, &Error{Status: http.StatusBadGateway, Code: "arena_lookup_response_too_large", Message: "arena lookup response is too large", Upstream: "haneoka"}
	}
	if response.StatusCode == http.StatusOK {
		return payload, nil
	}
	return nil, haneokaHTTPError(response, payload)
}

func arenaLookupUnavailable() *Error {
	return &Error{Status: http.StatusServiceUnavailable, Code: "arena_lookup_unavailable", Message: "arena lookup is temporarily unavailable", Upstream: "haneoka"}
}

func haneokaTransportError(ctx context.Context, err error) *Error {
	if errors.Is(err, context.Canceled) {
		return localError("haneoka", context.Canceled, ctx.Err() == context.Canceled)
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return &Error{Status: http.StatusGatewayTimeout, Code: "arena_lookup_timeout", Message: "arena lookup timed out", Upstream: "haneoka"}
	}
	return arenaLookupUnavailable()
}

func haneokaHTTPError(response *http.Response, payload []byte) *Error {
	var envelope struct {
		Error struct {
			Kind string `json:"kind"`
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(payload, &envelope)
	kind := strings.TrimSpace(envelope.Error.Kind)
	if kind == "" {
		kind = strings.TrimSpace(envelope.Error.Code)
	}
	status := response.StatusCode
	switch status {
	case http.StatusNotFound:
		return &Error{Status: http.StatusNotFound, Code: "arena_player_not_found", Message: "该玩家未在当前激奏榜单上榜", Upstream: "haneoka"}
	case http.StatusTooManyRequests:
		return &Error{Status: http.StatusTooManyRequests, Code: "arena_lookup_rate_limited", Message: "arena lookup is rate limited", RetryAfter: parseRetryAfter(response.Header.Get("Retry-After")), Upstream: "haneoka"}
	case http.StatusServiceUnavailable:
		return arenaLookupUnavailable()
	default:
		code := "arena_lookup_failed"
		if kind == "invalid_request" {
			code = "arena_lookup_invalid_request"
		}
		return &Error{Status: http.StatusBadGateway, Code: code, Message: "arena lookup failed", Upstream: "haneoka"}
	}
}
