package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/service"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, cache.ErrCacheOverloaded) {
		writeJSONError(w, http.StatusServiceUnavailable, "overloaded", "service is busy; retry shortly")
		return
	}
	if errors.Is(err, service.ErrProofRequired) {
		writeJSONError(w, http.StatusForbidden, "proof_required", "save owner proof is required")
		return
	}
	if errors.Is(err, service.ErrBindingLinksDisabled) {
		writeJSONError(w, http.StatusServiceUnavailable, "binding_links_disabled", "MoeNotes binding links are disabled")
		return
	}
	var linkLimit *service.BindingLinkRateLimitError
	if errors.As(err, &linkLimit) {
		seconds := int((linkLimit.RetryAfter + time.Second - 1) / time.Second)
		if seconds < 1 {
			seconds = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		writeJSONError(w, http.StatusTooManyRequests, "binding_link_rate_limited", "binding link request is too frequent; retry later")
		return
	}
	var verifyLimit *service.OwnerVerifierRateLimitError
	if errors.As(err, &verifyLimit) {
		seconds := int((verifyLimit.RetryAfter + time.Second - 1) / time.Second)
		if seconds < 1 {
			seconds = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		writeJSONError(w, http.StatusTooManyRequests, "owner_verifier_rate_limited", "save owner verifier is rate limited; retry later")
		return
	}
	if errors.Is(err, service.ErrOwnerVerifierUnavailable) {
		slog.Warn("save owner verifier unavailable", "request_id", requestIDFrom(r))
		writeJSONError(w, http.StatusServiceUnavailable, "owner_verifier_unavailable", "save owner verifier is unavailable")
		return
	}
	if errors.Is(err, store.ErrBindingLimitExceeded) {
		writeJSONError(w, http.StatusBadRequest, "binding_limit_exceeded", "binding limit exceeded for this region")
		return
	}
	var validation *service.ValidationError
	if errors.As(err, &validation) {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", validation.Error())
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	if errors.Is(err, service.ErrSaveFormat) {
		writeJSONError(w, http.StatusBadGateway, "invalid_save", "save format is invalid")
		return
	}
	if errors.Is(err, service.ErrRankingDisabled) {
		writeJSONError(w, http.StatusServiceUnavailable, "ranking_disabled", "ranking history service is not configured")
		return
	}
	// Wrapped local context failures (for example an upstream.Error whose
	// Unwrap returns context.Canceled/DeadlineExceeded) must keep their
	// documented 499/504 semantics instead of falling into the 502 branch.
	if errors.Is(err, service.ErrArenaLookupDisabled) {
		writeJSONError(w, http.StatusServiceUnavailable, "arena_lookup_disabled", "arena player lookup is not configured")
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		writeJSONError(w, http.StatusGatewayTimeout, "request_timeout", "request deadline exceeded")
		return
	}
	if errors.Is(err, context.Canceled) {
		writeJSONError(w, 499, "request_canceled", "request canceled")
		return
	}
	var upstreamErr *upstream.Error
	if errors.As(err, &upstreamErr) {
		status := http.StatusBadGateway
		switch upstreamErr.Status {
		case http.StatusBadRequest:
			status = http.StatusBadRequest
		case http.StatusNotFound:
			status = http.StatusNotFound
		case http.StatusTooManyRequests:
			status = http.StatusTooManyRequests
			if upstreamErr.RetryAfter > 0 {
				seconds := int((upstreamErr.RetryAfter + time.Second - 1) / time.Second)
				if seconds < 1 {
					seconds = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(seconds))
			}
		case http.StatusServiceUnavailable:
			status = http.StatusServiceUnavailable
		case http.StatusGatewayTimeout:
			status = http.StatusGatewayTimeout
		case 0:
			if upstreamErr.Code == "timeout" {
				writeJSONError(w, http.StatusGatewayTimeout, "request_timeout", "request deadline exceeded")
				return
			}
			if upstreamErr.Code == "canceled" {
				writeJSONError(w, 499, "request_canceled", "request canceled")
				return
			}
			status = http.StatusBadGateway
		}
		code := upstreamErr.Code
		if code == "" {
			code = "upstream"
		}
		slog.Warn("upstream failure", "request_id", requestIDFrom(r), "upstream", upstreamErr.Upstream, "status", upstreamErr.Status, "code", code)
		message := upstreamErr.Message
		if privateBindingPath(r.URL.Path) || status >= http.StatusInternalServerError {
			message = safeUpstreamMessage(status, code)
		}
		writeJSONError(w, status, code, message)
		return
	}
	slog.Error("request failed", "request_id", requestIDFrom(r), "error_type", fmt.Sprintf("%T", err))
	writeJSONError(w, http.StatusInternalServerError, "internal", "internal server error")
}

// privateBindingPath covers routes whose responses surface upstream or
// internal dependency failures to chat users. Never forward arbitrary upstream
// error text on these paths; the machine code is the stable contract.
func privateBindingPath(path string) bool {
	return strings.HasPrefix(path, "/v1/binding") ||
		strings.HasPrefix(path, "/v1/saves") ||
		strings.HasPrefix(path, "/v1/inventory") ||
		strings.HasPrefix(path, "/v1/deck")
}

func safeUpstreamMessage(status int, code string) string {
	switch code {
	case "deck_queue_full":
		return "deck queue is full; try again shortly"
	case "deck_user_limit":
		return "too many active deck jobs; try again shortly"
	case "binding_link_rate_limited", "profile_rate_limited", "save_rate_limited":
		return "upstream request was rate limited; retry later"
	case "binding_link_timeout", "save_timeout", "request_timeout":
		return "upstream request timed out"
	case "invalid_response":
		return "upstream returned an invalid response"
	case "invalid_save":
		return "save format is invalid"
	case "ranking_disabled":
		return "ranking history service is not configured"
	case "ranking_timeout":
		return "ranking history service timed out"
	case "ranking_unavailable", "ranking_upstream", "ranking_response_too_large":
		return "ranking history service is unavailable"
	case "arena_lookup_timeout":
		return "arena lookup service timed out"
	case "arena_lookup_rate_limited":
		return "arena lookup service is rate limited; retry later"
	case "arena_lookup_unavailable", "arena_lookup_failed", "arena_lookup_invalid_response", "arena_lookup_response_too_large":
		return "arena lookup service is unavailable"
	case "worker_timeout":
		return "deck worker timed out"
	case "worker_unreachable", "worker_read", "invalid_worker_url":
		return "deck worker is unavailable"
	}
	switch status {
	case http.StatusNotFound:
		return "not found"
	case http.StatusBadRequest:
		return "invalid request"
	case http.StatusTooManyRequests:
		return "upstream request was rate limited; retry later"
	case http.StatusServiceUnavailable:
		return "upstream service is unavailable"
	case http.StatusGatewayTimeout:
		return "upstream request timed out"
	default:
		return "upstream request failed"
	}
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	var body errorBody
	body.Error.Code = code
	body.Error.Message = message
	writeJSON(w, status, body)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if value == nil {
		return
	}
	_ = json.NewEncoder(w).Encode(value)
}

func writeRawJSON(w http.ResponseWriter, status int, raw []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func parsePositiveInt64(raw, field string) (int64, error) {
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 {
		return 0, &service.ValidationError{Field: field, Message: "must be a positive integer"}
	}
	return value, nil
}

func parseNonNegativeInt64(raw, field string) (int64, error) {
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, &service.ValidationError{Field: field, Message: "must be a non-negative integer"}
	}
	return value, nil
}
