package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/service"
)

type contextKey string

const requestIDKey contextKey = "request_id"

func (s *Server) middleware(next http.Handler) http.Handler {
	return s.requestID(s.recoverer(s.logging(next)))
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("panic in HTTP handler", "request_id", requestIDFrom(r), "panic_type", fmt.Sprintf("%T", recovered))
				writeJSONError(w, http.StatusInternalServerError, "internal", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-Id")
		if id == "" || len(id) > 64 {
			id = newRequestID()
		}
		w.Header().Set("X-Request-Id", id)
		ctx := context.WithValue(r.Context(), requestIDKey, id)
		ctx = service.WithRequestID(ctx, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		s.recordStatus(sw.status)
		slog.Info("http request",
			"request_id", requestIDFrom(r),
			"method", r.Method,
			"route", r.Pattern,
			"status", sw.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.validToken(r, s.cfg.APIKey) {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

type scopePolicy int

const (
	metadataScope scopePolicy = iota
	privateScope
	deckScope
	deckJobLookup
	bindingLinkScope
)

func (p scopePolicy) allowsAudience(audience string) bool {
	switch p {
	case metadataScope:
		return true
	case privateScope, bindingLinkScope:
		return audience == "private"
	case deckScope, deckJobLookup:
		return audience == "private" || audience == "group"
	default:
		return false
	}
}

func (p scopePolicy) requiresRegion() bool {
	return p == privateScope || p == deckScope
}

// A scope only identifies who the trusted app is acting for. The service
// still has to verify independent save ownership for every private request.
func (s *Server) bdonScope(next http.HandlerFunc, policy scopePolicy) http.Handler {
	authenticated := s.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var scope model.RequestScope
		present := false
		for name, target := range map[string]*string{
			"X-BDON-Platform": &scope.Platform, "X-BDON-Sender": &scope.Sender,
			"X-BDON-Region": &scope.Region, "X-BDON-Audience": &scope.Audience,
		} {
			values := r.Header.Values(name)
			if len(values) == 0 {
				continue
			}
			present = true
			if len(values) != 1 || values[0] == "" || strings.Contains(values[0], ",") {
				writeError(w, r, service.ErrProofRequired)
				return
			}
			*target = values[0]
		}
		if scope.Region != "" {
			region, ok := model.NormalizeRegion(scope.Region)
			if !ok {
				writeError(w, r, service.ErrProofRequired)
				return
			}
			scope.Region = region
		}
		if !present || !scope.Valid() ||
			!policy.allowsAudience(scope.Audience) ||
			policy.requiresRegion() && scope.Region == "" {
			writeError(w, r, service.ErrProofRequired)
			return
		}
		r = r.WithContext(service.WithRequestScope(r.Context(), scope))
		next(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		authenticated.ServeHTTP(w, r)
	})
}

func (s *Server) adminAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.AdminKey == "" {
			writeJSONError(w, http.StatusForbidden, "admin_disabled", "CLOUD_ADMIN_KEY is not configured")
			return
		}
		if !s.validToken(r, s.cfg.AdminKey) {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid admin token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) validToken(r *http.Request, expected string) bool {
	if expected == "" {
		return false
	}
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	token := strings.TrimSpace(strings.TrimPrefix(header, prefix))
	if token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(expected)) == 1
}

func requestIDFrom(r *http.Request) string {
	if value, ok := r.Context().Value(requestIDKey).(string); ok {
		return value
	}
	return ""
}

func newRequestID() string {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return time.Now().UTC().Format("20060102150405.000000000")
	}
	return hex.EncodeToString(buf)
}

type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) WriteHeader(status int) {
	if !w.wrote {
		w.wrote = true
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.wrote = true
	}
	return w.ResponseWriter.Write(p)
}
