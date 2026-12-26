// Package rankingclient talks to the standalone moenotes-ranking service. It
// keeps its own circuit breaker so a ranking outage does not make every plugin
// request wait for the client timeout.
package rankingclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

// ErrDisabled means RANKING_BASE is empty; the caller should surface 503
// ranking_disabled instead of attempting a request.
var ErrDisabled = errors.New("ranking service is not configured")

const (
	maxBody         = 8 << 20
	breakerFailures = 3
	breakerCooldown = 30 * time.Second
	upstreamName    = "moenotes-ranking"
)

// Client is a small JSON client with a three-strike circuit breaker.
type Client struct {
	base     string
	key      string
	adminKey string
	http     *http.Client

	mu         sync.Mutex
	failures   int
	openUntil  time.Time
	halfOpen   bool
	generation uint64

	requests     atomic.Uint64
	errors       atomic.Uint64
	circuitSkips atomic.Uint64
}

// Stats is the ranking client's scrapeable counters.
type Stats struct {
	Requests     uint64 `json:"requests"`
	Errors       uint64 `json:"errors"`
	CircuitSkips uint64 `json:"circuitSkips"`
	CircuitOpen  bool   `json:"circuitOpen"`
}

// Stats returns a snapshot for /metrics and /v1/status.
func (c *Client) Stats() Stats {
	if c == nil {
		return Stats{}
	}
	c.mu.Lock()
	open := time.Now().Before(c.openUntil)
	c.mu.Unlock()
	return Stats{
		Requests:     c.requests.Load(),
		Errors:       c.errors.Load(),
		CircuitSkips: c.circuitSkips.Load(),
		CircuitOpen:  open,
	}
}

func New(base, key, adminKey string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	// Never inherit ambient HTTP_PROXY/HTTPS_PROXY from DefaultTransport: an
	// environment proxy could otherwise receive internal ranking bearer keys
	// in cleartext or route loopback/private service traffic off-host.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.MaxIdleConnsPerHost = 16
	return &Client{
		base:     strings.TrimRight(strings.TrimSpace(base), "/"),
		key:      strings.TrimSpace(key),
		adminKey: strings.TrimSpace(adminKey),
		http: &http.Client{
			Transport: transport,
			Timeout:   timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// CloseIdleConnections releases pooled keep-alive connections.
func (c *Client) CloseIdleConnections() {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

func (c *Client) Configured() bool {
	return c != nil && c.base != "" && c.key != ""
}

// Get calls a read endpoint with the service bearer.
func (c *Client) Get(ctx context.Context, path string, query url.Values) (json.RawMessage, error) {
	return c.do(ctx, http.MethodGet, path, query, nil, false)
}

// PostAdmin calls an admin endpoint with the admin bearer.
func (c *Client) PostAdmin(ctx context.Context, path string, body []byte) (json.RawMessage, error) {
	return c.do(ctx, http.MethodPost, path, nil, body, true)
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body []byte, admin bool) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !c.Configured() {
		return nil, ErrDisabled
	}
	if !validServicePath(path) {
		return nil, &upstream.Error{
			Status:   http.StatusBadRequest,
			Code:     "invalid_request",
			Message:  "invalid ranking request path",
			Upstream: upstreamName,
		}
	}
	probe, allowed, generation := c.allow()
	if !allowed {
		c.circuitSkips.Add(1)
		return nil, &upstream.Error{
			Status:   http.StatusServiceUnavailable,
			Code:     "ranking_unavailable",
			Message:  "ranking service is cooling down after repeated failures",
			Upstream: upstreamName,
		}
	}
	c.requests.Add(1)
	payload, err := c.call(ctx, method, path, query, body, admin)
	if localErr := ctx.Err(); localErr != nil {
		if probe {
			c.releaseProbe(generation)
		}
		return nil, localErr
	}
	if err != nil {
		c.errors.Add(1)
	}
	c.record(err, probe, generation)
	return payload, err
}

func (c *Client) releaseProbe(generation uint64) {
	c.mu.Lock()
	if generation == c.generation {
		c.halfOpen = false
	}
	c.mu.Unlock()
}

func (c *Client) call(ctx context.Context, method, path string, query url.Values, body []byte, admin bool) (json.RawMessage, error) {
	key := c.key
	if admin {
		key = c.adminKey
		if key == "" {
			return nil, &upstream.Error{
				Status:   http.StatusServiceUnavailable,
				Code:     "ranking_admin_not_configured",
				Message:  "RANKING_ADMIN_KEY is not configured",
				Upstream: upstreamName,
			}
		}
	}
	endpoint := c.base + "/" + strings.TrimLeft(path, "/")
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, &upstream.Error{Status: http.StatusBadGateway, Code: "ranking_upstream", Message: "ranking service request failed", Upstream: upstreamName}
	}
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, classifyTransport(err)
	}
	defer func() { _ = response.Body.Close() }()
	payload, readErr := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
	if readErr != nil {
		return nil, classifyTransport(readErr)
	}
	if int64(len(payload)) > maxBody {
		return nil, &upstream.Error{
			Status:   http.StatusBadGateway,
			Code:     "ranking_response_too_large",
			Message:  "ranking response exceeded size limit",
			Upstream: upstreamName,
		}
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		if len(payload) == 0 {
			return nil, &upstream.Error{
				Status:   http.StatusBadGateway,
				Code:     "invalid_response",
				Message:  "ranking service returned an empty response",
				Upstream: upstreamName,
			}
		}
		if !json.Valid(payload) {
			return nil, &upstream.Error{
				Status:   http.StatusBadGateway,
				Code:     "invalid_response",
				Message:  "ranking service returned invalid JSON",
				Upstream: upstreamName,
			}
		}
		return json.RawMessage(payload), nil
	}
	return nil, errorFrom(response, payload)
}

func classifyTransport(err error) error {
	if errors.Is(err, context.Canceled) {
		return &upstream.Error{Status: 0, Code: "request_canceled", Message: "request canceled", Upstream: upstreamName}
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return &upstream.Error{Status: http.StatusGatewayTimeout, Code: "ranking_timeout", Message: "ranking request timed out", Upstream: upstreamName}
	}
	return &upstream.Error{Status: http.StatusBadGateway, Code: "ranking_upstream", Message: "ranking service request failed", Upstream: upstreamName}
}

func errorFrom(response *http.Response, payload []byte) error {
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(payload, &body)
	rawCode := boundErrorCode(body.Error.Code)
	result := &upstream.Error{
		RetryAfter: parseRetryAfter(response.Header.Get("Retry-After")),
		Upstream:   upstreamName,
	}
	switch response.StatusCode {
	case http.StatusBadRequest:
		// The ranking service uses a single validation code. Never forward
		// arbitrary raw status bodies or code strings to the plugin.
		result.Status = http.StatusBadRequest
		result.Code = "invalid_request"
		result.Message = "invalid request"
	case http.StatusNotFound:
		result.Status = http.StatusNotFound
		if rawCode == "event_not_found" || rawCode == "not_found" {
			result.Code = rawCode
		} else {
			result.Code = "not_found"
		}
		result.Message = "ranking resource not found"
	case http.StatusTooManyRequests:
		result.Status = http.StatusTooManyRequests
		result.Code = "rate_limited"
		result.Message = "ranking request was rate limited"
	case http.StatusServiceUnavailable:
		if rawCode == "database_unavailable" {
			result.Status = http.StatusServiceUnavailable
			result.Code = "ranking_unavailable"
			result.Message = "ranking service database is unavailable"
		} else {
			// Only a database outage maps to 503 ranking_unavailable; other
			// 503 responses (misconfiguration, proxy errors) are upstream
			// failures and follow the generic 502 ranking_upstream mapping.
			result.Status = http.StatusBadGateway
			result.Code = "ranking_upstream"
			result.Message = "ranking service request failed"
		}
	case http.StatusGatewayTimeout:
		// Always normalize 504 to the documented timeout code, regardless of
		// whatever code or raw message the ranking service included.
		result.Status = http.StatusGatewayTimeout
		result.Code = "ranking_timeout"
		result.Message = "ranking request timed out"
	case http.StatusUnauthorized, http.StatusForbidden:
		result.Status = http.StatusBadGateway
		result.Code = "ranking_upstream"
		result.Message = "ranking rejected the cloud credentials"
	default:
		// Never forward raw 5xx(and other) codes or messages from the ranking
		// service: they may contain SQL, paths, or credential metadata.
		result.Status = http.StatusBadGateway
		result.Code = "ranking_upstream"
		result.Message = "ranking service request failed"
	}
	return result
}

func parseRetryAfter(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	const maxRetryAfter = 24 * time.Hour
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		if seconds >= int64(maxRetryAfter/time.Second) {
			return maxRetryAfter
		}
		return time.Duration(seconds) * time.Second
	} else if errors.Is(err, strconv.ErrRange) && !strings.HasPrefix(raw, "-") {
		return maxRetryAfter
	}
	if when, err := http.ParseTime(raw); err == nil {
		if remaining := time.Until(when); remaining > 0 {
			if remaining > maxRetryAfter {
				return maxRetryAfter
			}
			return remaining
		}
	}
	return 0
}

func boundErrorCode(value string) string {
	return truncateUTF8(strings.TrimSpace(value), 64)
}

// validServicePath restricts internal ranking API paths to the exact ASCII
// route alphabet. Query parameters are always passed via url.Values separately,
// so ?, #, %, backslashes, dot segments and whitespace are all rejected.
func validServicePath(path string) bool {
	if !strings.HasPrefix(path, "/v1/") || len(path) > 512 || strings.Contains(path, "//") {
		return false
	}
	for i := 0; i < len(path); i++ {
		c := path[i]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9':
		case c == '/' || c == '_' || c == '-':
		default:
			return false
		}
	}
	return true
}

func truncateUTF8(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(value) <= limit {
		return value
	}
	for limit > 0 && !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit]
}

func (c *Client) allow() (probe bool, ok bool, generation uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	generation = c.generation
	if c.openUntil.IsZero() {
		return false, true, generation
	}
	if time.Now().Before(c.openUntil) {
		return false, false, generation
	}
	if c.halfOpen {
		return false, false, generation
	}
	c.halfOpen = true
	return true, true, generation
}

func (c *Client) record(err error, probe bool, generation uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// A slow response admitted before the breaker opened must not reset or
	// extend the active cooldown.
	if generation != c.generation {
		return
	}
	if probe {
		c.halfOpen = false
	}
	if err == nil {
		c.failures = 0
		c.openUntil = time.Time{}
		return
	}
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) {
		return
	}
	// Local configuration/credential checks never reached the ranking service.
	if upstreamErr.Code == "ranking_admin_not_configured" {
		return
	}
	switch upstreamErr.Status {
	case 0, http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		// A definitive response from the service proves reachability and
		// resets the consecutive failure streak.
		c.failures = 0
		if probe {
			c.openUntil = time.Time{}
		}
		return
	}
	if upstreamErr.Code == "request_canceled" {
		return
	}
	c.failures++
	if probe || c.failures >= breakerFailures {
		c.openUntil = time.Now().Add(breakerCooldown)
		c.failures = 0
		c.generation++
	}
}
