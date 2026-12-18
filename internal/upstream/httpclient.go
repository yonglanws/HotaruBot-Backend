package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/time/rate"
)

const defaultMaxBody = 32 << 20 // 32 MiB

type HTTPClient struct {
	name    string
	base    string
	key     string
	client  *http.Client
	sem     chan struct{}
	limiter *rate.Limiter
	maxBody int64

	responses   atomic.Uint64
	rateLimited atomic.Uint64
}

func NewHTTPClient(name, base, key string, timeout time.Duration, concurrency int, requestsPerSecond float64) *HTTPClient {
	if concurrency < 1 {
		concurrency = 1
	}
	var limiter *rate.Limiter
	if requestsPerSecond > 0 {
		limiter = rate.NewLimiter(rate.Limit(requestsPerSecond), 1)
	}
	return &HTTPClient{
		name:    name,
		base:    strings.TrimRight(base, "/"),
		key:     strings.TrimSpace(key),
		client:  &http.Client{Timeout: timeout},
		sem:     make(chan struct{}, concurrency),
		limiter: limiter,
		maxBody: defaultMaxBody,
	}
}

func (c *HTTPClient) Name() string { return c.name }

func (c *HTTPClient) Configured() bool { return c.key != "" && c.base != "" }

func (c *HTTPClient) get(ctx context.Context, path string, query url.Values, accept string) ([]byte, error) {
	return c.do(ctx, http.MethodGet, path, query, accept, nil, c.maxBody)
}

func (c *HTTPClient) do(ctx context.Context, method, path string, query url.Values, accept string, payload []byte, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, localError(c.name, err, false)
	}
	if !c.Configured() {
		return nil, &Error{Status: http.StatusServiceUnavailable, Code: "not_configured", Message: c.name + " is not configured", Upstream: c.name}
	}
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return nil, localError(c.name, ctx.Err(), false)
	}
	if c.limiter != nil {
		if err := c.limiter.Wait(ctx); err != nil {
			cause := ctx.Err()
			if cause == nil {
				// With burst 1, Wait can only reject one token early if
				// the wait would exceed the caller's remaining deadline.
				cause = context.DeadlineExceeded
			}
			return nil, localError(c.name, cause, false)
		}
	}

	endpoint := c.base + "/" + strings.TrimLeft(path, "/")
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	var bodyReader io.Reader
	if payload != nil {
		bodyReader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return nil, &Error{Status: 0, Code: "invalid_request", Message: "invalid request", Upstream: c.name}
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// The semaphore or limiter may have become available just as ctx was
	// canceled. Do not hand a known-canceled request to the transport.
	if err := ctx.Err(); err != nil {
		return nil, localError(c.name, err, false)
	}
	// Never follow redirects from an API upstream: a redirect could change the
	// target path or forward the application bearer credential.
	client := *c.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, classifyTransport(ctx, c.name, err)
	}
	defer resp.Body.Close()
	// Count the HTTP response, not local semaphore, limiter or transport
	// failures. This is the denominator of the upstream 429 alert.
	c.responses.Add(1)
	if resp.StatusCode == http.StatusTooManyRequests {
		c.rateLimited.Add(1)
	}

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if readErr != nil {
		return nil, classifyTransport(ctx, c.name, readErr)
	}
	if int64(len(body)) > limit {
		return nil, &Error{Status: http.StatusBadGateway, Code: "too_large", Message: "upstream response exceeds the local limit", Upstream: c.name}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, classifyHTTP(c.name, resp.StatusCode, body, resp.Header)
	}
	// A 200 with an HTML error page or truncated JSON must not look like a
	// successful query: callers would cache and return it for the full TTL.
	if accept == "application/json" && !json.Valid(body) {
		return nil, &Error{
			Status:   http.StatusBadGateway,
			Code:     "invalid_response",
			Message:  "upstream returned invalid JSON",
			Upstream: c.name,
		}
	}
	if accept == "image/png" && !ValidPNG(body) {
		return nil, &Error{
			Status:   http.StatusBadGateway,
			Code:     "invalid_response",
			Message:  "upstream returned invalid PNG",
			Upstream: c.name,
		}
	}
	return body, nil
}

var pngSignature = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

// ValidPNG reports whether body starts with the PNG file signature. Callers
// use this before caching image responses so an HTML error page served with
// HTTP 200 cannot poison the card cache for its full TTL.
func ValidPNG(body []byte) bool {
	return bytes.HasPrefix(body, pngSignature)
}

func classifyHTTP(upstreamName string, status int, body []byte, header http.Header) *Error {
	code, message := parseErrorBody(body)
	if code == "" {
		code = defaultCode(status)
	}
	if message == "" {
		message = defaultMessage(code)
	}
	if message == "" {
		message = http.StatusText(status)
	}
	if message == "" {
		message = "upstream request failed"
	}
	retryAfter := parseRetryAfter(header.Get("Retry-After"))
	if status == http.StatusTooManyRequests && retryAfter == 0 {
		retryAfter = 60 * time.Second
	}
	return &Error{
		Status:     status,
		Code:       code,
		Message:    message,
		RetryAfter: retryAfter,
		Upstream:   upstreamName,
	}
}

func parseErrorBody(body []byte) (code, message string) {
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || len(envelope.Error) == 0 {
		return "", ""
	}
	// Gateway form: {"error":{"kind":"maintenance"}}
	var object struct {
		Kind    string `json:"kind"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(envelope.Error, &object); err == nil {
		code = boundErrorCode(firstNonEmpty(object.Kind, object.Code))
		message = boundErrorMessage(object.Message)
		if code != "" || message != "" {
			return code, message
		}
	}
	// Open Platform form: {"error":"invalid_api_key"}
	var text string
	if err := json.Unmarshal(envelope.Error, &text); err == nil {
		return boundErrorCode(text), ""
	}
	return "", ""
}

// Upstream error fields are caller-visible on public routes and use memory in
// the cloud/plugin path. Bound both so a malformed error body cannot amplify a
// small upstream failure into a multi-megabyte response.
func boundErrorCode(value string) string {
	value = strings.TrimSpace(value)
	const limit = 64
	if len(value) <= limit {
		return value
	}
	return truncateUTF8(value, limit)
}

func boundErrorMessage(value string) string {
	value = strings.TrimSpace(value)
	const limit = 512
	if len(value) <= limit {
		return value
	}
	const ellipsis = "…" // 3 UTF-8 bytes
	return truncateUTF8(value, limit-len(ellipsis)) + ellipsis
}

func truncateUTF8(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	for limit > 0 && limit < len(value) && !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit]
}

func defaultCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusRequestEntityTooLarge:
		return "too_large"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusBadGateway:
		return "upstream"
	case http.StatusServiceUnavailable:
		return "unavailable"
	case http.StatusGatewayTimeout:
		return "timeout"
	default:
		return fmt.Sprintf("http_%d", status)
	}
}

func defaultMessage(code string) string {
	switch code {
	case "invalid_request":
		return "invalid request"
	case "unauthorized":
		return "unauthorized"
	case "invalid_api_key":
		return "invalid API key"
	case "insufficient_scope":
		return "insufficient scope"
	case "not_found":
		return "not found"
	case "too_large":
		return "payload too large"
	case "rate_limited":
		return "rate limited"
	case "maintenance":
		return "upstream maintenance"
	case "upstream":
		return "upstream failure"
	case "unavailable":
		return "service unavailable"
	case "timeout":
		return "upstream timeout"
	default:
		return ""
	}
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
		if d := time.Until(when); d > 0 {
			if d > maxRetryAfter {
				return maxRetryAfter
			}
			return d
		}
	}
	return 0
}

func classifyTransport(ctx context.Context, upstreamName string, err error) *Error {
	if cause := ctx.Err(); cause != nil {
		return localError(upstreamName, cause, true)
	}
	// http.Client.Timeout and other transport deadlines leave the supplied
	// context live; those failures still belong to the provider attempt.
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Status: 0, Code: "timeout", Message: "upstream request timed out", Upstream: upstreamName}
	}
	if errors.Is(err, context.Canceled) {
		return &Error{Status: 0, Code: "canceled", Message: "request canceled", Upstream: upstreamName}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &Error{Status: 0, Code: "timeout", Message: "upstream request timed out", Upstream: upstreamName}
	}
	return &Error{Status: 0, Code: "network", Message: "upstream request failed", Upstream: upstreamName}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
