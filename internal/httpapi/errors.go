package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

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
	if errors.Is(err, service.ErrProofRequired) {
		writeJSONError(w, http.StatusForbidden, "proof_required", "save owner proof is required")
		return
	}
	if errors.Is(err, service.ErrOwnerVerifierUnavailable) {
		slog.Warn("save owner verifier unavailable", "request_id", requestIDFrom(r))
		writeJSONError(w, http.StatusServiceUnavailable, "owner_verifier_unavailable", "save owner verifier is unavailable")
		return
	}
	if errors.Is(err, store.ErrBindingLimitExceeded) {
		writeJSONError(w, http.StatusBadRequest, "binding_limit_exceeded", err.Error())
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
		writeJSONError(w, http.StatusBadGateway, "invalid_save", err.Error())
		return
	}
	if errors.Is(err, service.ErrRankingDisabled) {
		writeJSONError(w, http.StatusServiceUnavailable, "ranking_disabled", "ranking history service is not configured")
		return
	}
	var upstreamErr *upstream.Error
	if errors.As(err, &upstreamErr) {
		status := http.StatusBadGateway
		switch upstreamErr.Status {
		case http.StatusNotFound:
			status = http.StatusNotFound
		case http.StatusTooManyRequests:
			status = http.StatusTooManyRequests
			if upstreamErr.RetryAfter > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(int(upstreamErr.RetryAfter.Seconds())))
			}
		case http.StatusServiceUnavailable:
			status = http.StatusServiceUnavailable
		case http.StatusGatewayTimeout:
			status = http.StatusGatewayTimeout
		case 0:
			status = http.StatusBadGateway
		}
		code := upstreamErr.Code
		if code == "" {
			code = "upstream"
		}
		slog.Warn("upstream failure", "request_id", requestIDFrom(r), "upstream", upstreamErr.Upstream, "status", upstreamErr.Status, "code", code)
		writeJSONError(w, status, code, upstreamErr.Message)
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
	slog.Error("request failed", "request_id", requestIDFrom(r), "error_type", fmt.Sprintf("%T", err))
	writeJSONError(w, http.StatusInternalServerError, "internal", "internal server error")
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

func parseDurationSeconds(raw string, fallback time.Duration) time.Duration {
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	return time.Duration(value) * time.Second
}
