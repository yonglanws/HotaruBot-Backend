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
	timeout time.Duration
	maxBody int64
	sem     chan struct{}
	limiter *rate.Limiter
}

const (
	haneokaMaxBody = 8 << 20

	// A single bounded retry smooths over flaky public upstream responses.
	// The delay is short so one transient failure does not dominate latency.
	haneokaRetryDelay = 250 * time.Millisecond
	// A retry never runs with less than this much remaining budget.
	haneokaRetryMinBudget = 2 * time.Second
	// Long configured timeouts are split: the first attempt is capped so the
	// retry still has a meaningful share of the original budget.
	haneokaFirstAttemptCap  = 6 * time.Second
	haneokaSplitTimeoutFrom = haneokaFirstAttemptCap + haneokaRetryDelay + haneokaRetryMinBudget
)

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
			// Per-attempt deadlines are applied with context timeouts in get
			// so the one retry can share the configured timeout budget.
			// Public lookup responses must not redirect the cloud to another
			// target (including loopback or internal addresses).
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		timeout: timeout,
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

	started := time.Now()
	deadline := started.Add(h.timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	attemptTimeout := h.timeout
	if h.timeout >= haneokaSplitTimeoutFrom {
		attemptTimeout = haneokaFirstAttemptCap
	}
	if remaining := time.Until(deadline); remaining < attemptTimeout {
		attemptTimeout = remaining
	}
	payload, err := h.attempt(ctx, endpoint, attemptTimeout)
	if err == nil {
		return payload, nil
	}
	if !haneokaRetryable(ctx, err, deadline) {
		return nil, err
	}
	if !sleepHaneokaRetry(ctx, haneokaRetryDelay) {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, err
	}
	retryTimeout := time.Until(deadline)
	if retryTimeout < haneokaRetryMinBudget {
		return nil, err
	}
	retryCtx, cancel := context.WithTimeout(ctx, retryTimeout)
	defer cancel()
	// Respect the configured client-side rate limit on the retry request too,
	// and keep the original error classification if waiting fails.
	if h.limiter != nil {
		if waitErr := h.limiter.Wait(retryCtx); waitErr != nil {
			return nil, err
		}
	}
	payload, retryErr := h.attempt(retryCtx, endpoint, time.Until(deadline))
	if retryErr != nil {
		return nil, retryErr
	}
	return payload, nil
}

// attempt performs one HTTP GET bounded by timeout in addition to the parent
// context deadline.
func (h *Haneoka) attempt(ctx context.Context, endpoint string, timeout time.Duration) ([]byte, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, arenaLookupUnavailable()
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "HotaruBot-OurNotes/1.0")
	response, err := h.client.Do(request)
	if err != nil {
		return nil, haneokaTransportError(attemptCtx, err)
	}
	defer func() { _ = response.Body.Close() }()
	payload, readErr := io.ReadAll(io.LimitReader(response.Body, h.maxBody+1))
	if readErr != nil {
		return nil, haneokaTransportError(attemptCtx, readErr)
	}
	if int64(len(payload)) > h.maxBody {
		return nil, &Error{Status: http.StatusBadGateway, Code: "arena_lookup_response_too_large", Message: "arena lookup response is too large", Upstream: "haneoka"}
	}
	if response.StatusCode == http.StatusOK {
		return payload, nil
	}
	return nil, haneokaHTTPError(response, payload)
}

// haneokaRetryable reports whether err is a transient failure worth one more
// attempt before deadline. Definitive failures (404, 429, invalid_request,
// oversized bodies, cancellation) and budget exhaustion never retry.
func haneokaRetryable(ctx context.Context, err error, deadline time.Time) bool {
	if ctx.Err() != nil || !time.Now().Before(deadline) {
		return false
	}
	var upstreamErr *Error
	if !errors.As(err, &upstreamErr) {
		return false
	}
	switch upstreamErr.Code {
	case "arena_lookup_unavailable", "arena_lookup_timeout":
		// Both transient classes may only retry when the retry delay plus a
		// meaningful minimum execution budget still fit before the deadline;
		// otherwise sleeping pushes the total call past h.timeout and risks
		// turning a 503 unavailable into a 504 timeout on a tiny retry.
		if time.Until(deadline) < haneokaRetryDelay+haneokaRetryMinBudget {
			return false
		}
		return true
	default:
		return false
	}
}

func sleepHaneokaRetry(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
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
