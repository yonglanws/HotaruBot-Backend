package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

var ErrOwnerVerifierUnavailable = errors.New("save owner verifier is unavailable")

const (
	defaultOwnerVerifierPath    = "/v1/saves/verify-owner"
	defaultOwnerVerifierTimeout = 5 * time.Second
	verifierMaxResponseBytes    = 1 << 20
	verifierBreakerThreshold    = 3
	verifierBreakerCooldown     = 30 * time.Second
)

type requestIDKey struct{}

// WithRequestID attaches an incoming/generated X-Request-Id for upstream
// correlation in service-level HTTP clients.
func WithRequestID(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, requestIDKey{}, id)
}

func requestIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// NewSaveOwnerVerifier constructs the configured SaveOwnerVerifier.
// Production defaults to "disabled" (fail-closed with 503 owner_verifier_unavailable).
func NewSaveOwnerVerifier(cfg config.Config, providers ...upstream.SaveLinkProvider) (SaveOwnerVerifier, error) {
	mode := strings.ToLower(strings.TrimSpace(cfg.OwnerVerifierMode))
	if mode == "" {
		mode = "disabled"
	}
	switch mode {
	case "disabled":
		return disabledSaveOwnerVerifier{}, nil
	case "mock":
		return mockSaveOwnerVerifier{
			verified:     cfg.OwnerVerifierMockVerified,
			accountID:    strings.TrimSpace(cfg.OwnerVerifierMockAccountID),
			proofVersion: strings.TrimSpace(cfg.OwnerVerifierMockProofVersion),
		}, nil
	case "starmoe":
		if len(providers) != 1 || providers[0] == nil || strings.TrimSpace(cfg.OpenPlatformAppKey) == "" || strings.TrimSpace(cfg.OpenPlatformClientID) == "" {
			return nil, fmt.Errorf("StarMoe save-link verifier requires the Open Platform provider and application configuration")
		}
		return starMoeSaveOwnerVerifier{clientID: strings.TrimSpace(cfg.OpenPlatformClientID), key: strings.TrimSpace(cfg.OpenPlatformAppKey), provider: providers[0]}, nil
	case "http":
		base := strings.TrimRight(strings.TrimSpace(cfg.OwnerVerifierBase), "/")
		token := strings.TrimSpace(cfg.OwnerVerifierToken)
		if token == "" {
			token = strings.TrimSpace(cfg.OpenPlatformAppKey)
		}
		if base == "" {
			return disabledSaveOwnerVerifier{}, nil
		}
		parsed, err := url.Parse(base)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return nil, fmt.Errorf("OWNER_VERIFIER_BASE must be a valid http(s) URL")
		}
		path := strings.TrimSpace(cfg.OwnerVerifierPath)
		if path == "" {
			path = defaultOwnerVerifierPath
		}
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		header := strings.TrimSpace(cfg.OwnerVerifierAuthHeader)
		if header == "" {
			header = "Authorization"
		}
		prefix := cfg.OwnerVerifierAuthPrefix
		if !cfg.OwnerVerifierAuthPrefixSet {
			if strings.EqualFold(header, "Authorization") {
				prefix = "Bearer "
			} else {
				prefix = ""
			}
		}
		timeout := cfg.OwnerVerifierTimeout
		if timeout <= 0 {
			timeout = defaultOwnerVerifierTimeout
		}
		return &httpSaveOwnerVerifier{
			base:       base,
			path:       path,
			authHeader: header,
			authPrefix: prefix,
			token:      token,
			client: &http.Client{
				Timeout: timeout,
				CheckRedirect: func(*http.Request, []*http.Request) error {
					return http.ErrUseLastResponse
				},
			},
			cooldown:  verifierBreakerCooldown,
			threshold: verifierBreakerThreshold,
		}, nil
	default:
		return nil, fmt.Errorf("OWNER_VERIFIER_MODE must be disabled, starmoe, http or mock")
	}
}

type disabledSaveOwnerVerifier struct{}

func (disabledSaveOwnerVerifier) Disabled() bool { return true }

func (disabledSaveOwnerVerifier) VerifySaveOwner(context.Context, model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
	return model.SaveOwnerGrant{}, ErrOwnerVerifierUnavailable
}

type mockSaveOwnerVerifier struct {
	verified     bool
	accountID    string
	proofVersion string
}

func (mockSaveOwnerVerifier) mockMode() bool { return true }

func (m mockSaveOwnerVerifier) VerifySaveOwner(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
	if !m.verified {
		return model.SaveOwnerGrant{}, ErrProofRequired
	}
	accountID := m.accountID
	if accountID == "" {
		accountID = subject.ProfileID
	}
	proofVersion := m.proofVersion
	if proofVersion == "" {
		proofVersion = "mock-v1"
	}
	return model.SaveOwnerGrant{
		Subject:           subject,
		DownloadAccountID: accountID,
		ProofVersion:      proofVersion,
	}, nil
}

type httpSaveOwnerVerifier struct {
	base       string
	path       string
	authHeader string
	authPrefix string
	token      string
	client     *http.Client

	mu         sync.Mutex
	threshold  int
	cooldown   time.Duration
	failures   int
	openUntil  time.Time
	halfOpen   bool
	generation uint64
}

type verifyOwnerRequest struct {
	AppID     string `json:"appId"`
	Platform  string `json:"platform"`
	Sender    string `json:"sender"`
	Region    string `json:"region"`
	ProfileID string `json:"profileId"`
}

type verifyOwnerResponse struct {
	Verified          bool   `json:"verified"`
	DownloadAccountID string `json:"downloadAccountId"`
	ProofVersion      string `json:"proofVersion"`
	SaveVersion       string `json:"saveVersion"`
	UploadedAt        int64  `json:"uploadedAt"`
}

func validSaveVersion(value string) bool {
	if value == "" {
		return true
	}
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func (v *httpSaveOwnerVerifier) allow(now time.Time) (probe bool, ok bool, generation uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	generation = v.generation
	if v.openUntil.IsZero() {
		return false, true, generation
	}
	if now.Before(v.openUntil) {
		return false, false, generation
	}
	if v.halfOpen {
		return false, false, generation
	}
	v.halfOpen = true
	return true, true, generation
}

func (v *httpSaveOwnerVerifier) record(probe bool, transientFailure bool, now time.Time, generation uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	// Responses from requests admitted before the circuit opened must not
	// close or extend the current cooldown.
	if generation != v.generation {
		return
	}
	if probe {
		v.halfOpen = false
	}
	if !transientFailure {
		v.failures = 0
		v.openUntil = time.Time{}
		return
	}
	v.failures++
	if probe || v.failures >= v.threshold {
		v.openUntil = now.Add(v.cooldown)
		v.failures = 0
		v.generation++
	}
}

func (v *httpSaveOwnerVerifier) VerifySaveOwner(ctx context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
	if err := ctx.Err(); err != nil {
		return model.SaveOwnerGrant{}, err
	}
	if v.token == "" {
		return model.SaveOwnerGrant{}, ErrOwnerVerifierUnavailable
	}
	if !model.ValidPlayerID(subject.Sender) && subject.Sender != "" {
		// Sender IDs can contain more characters than opaque player IDs, but
		// must never be a dot segment or a path separator in the verifier URL.
		if subject.Sender == "." || subject.Sender == ".." || strings.ContainsAny(subject.Sender, "/\\") {
			return model.SaveOwnerGrant{}, ErrProofRequired
		}
	}
	probe, allowed, generation := v.allow(time.Now())
	if !allowed {
		return model.SaveOwnerGrant{}, ErrOwnerVerifierUnavailable
	}

	grant, transientFailure, err := v.doVerify(ctx, subject)
	if err != nil && (errors.Is(err, context.Canceled) || ctx.Err() != nil) {
		if probe {
			v.mu.Lock()
			if generation == v.generation {
				v.halfOpen = false
			}
			v.mu.Unlock()
		}
		if cause := ctx.Err(); cause != nil {
			return model.SaveOwnerGrant{}, cause
		}
		return model.SaveOwnerGrant{}, context.Canceled
	}
	v.record(probe, transientFailure, time.Now(), generation)
	return grant, err
}

func (v *httpSaveOwnerVerifier) doVerify(ctx context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, bool, error) {
	endpoint := v.base + v.renderPath(subject)
	body, err := json.Marshal(verifyOwnerRequest{
		AppID:     subject.AppID,
		Platform:  subject.Platform,
		Sender:    subject.Sender,
		Region:    subject.Region,
		ProfileID: subject.ProfileID,
	})
	if err != nil {
		return model.SaveOwnerGrant{}, false, ErrOwnerVerifierUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return model.SaveOwnerGrant{}, true, ErrOwnerVerifierUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if v.token != "" {
		req.Header.Set(v.authHeader, v.authPrefix+v.token)
	}
	if reqID := requestIDFromContext(ctx); reqID != "" {
		req.Header.Set("X-Request-Id", reqID)
	}

	resp, err := v.client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return model.SaveOwnerGrant{}, false, context.Canceled
		}
		return model.SaveOwnerGrant{}, true, ErrOwnerVerifierUnavailable
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusUnauthorized:
		// The verifier rejected the cloud's own credential; this is a
		// configuration/availability failure, not a user ownership denial.
		return model.SaveOwnerGrant{}, false, ErrOwnerVerifierUnavailable
	case http.StatusForbidden, http.StatusNotFound:
		return model.SaveOwnerGrant{}, false, ErrProofRequired
	case http.StatusTooManyRequests:
		retryAfter := parseVerifierRetryAfter(resp.Header.Get("Retry-After"))
		if retryAfter <= 0 {
			retryAfter = 30 * time.Second
		}
		return model.SaveOwnerGrant{}, false, &OwnerVerifierRateLimitError{RetryAfter: retryAfter}
	case http.StatusOK:
		raw, err := io.ReadAll(io.LimitReader(resp.Body, verifierMaxResponseBytes+1))
		if err != nil || len(raw) > verifierMaxResponseBytes {
			return model.SaveOwnerGrant{}, true, ErrOwnerVerifierUnavailable
		}
		var payload verifyOwnerResponse
		if err := json.Unmarshal(raw, &payload); err != nil {
			return model.SaveOwnerGrant{}, true, ErrOwnerVerifierUnavailable
		}
		if !payload.Verified {
			return model.SaveOwnerGrant{}, false, ErrProofRequired
		}
		if !validDownloadAccount(payload.DownloadAccountID) ||
			payload.ProofVersion == "" || len(payload.ProofVersion) > 128 ||
			strings.TrimSpace(payload.ProofVersion) != payload.ProofVersion ||
			!validSaveVersion(payload.SaveVersion) || payload.UploadedAt < 0 {
			return model.SaveOwnerGrant{}, false, ErrProofRequired
		}
		return model.SaveOwnerGrant{
			Subject:           subject,
			DownloadAccountID: payload.DownloadAccountID,
			ProofVersion:      payload.ProofVersion,
			SaveVersion:       payload.SaveVersion,
			UploadedAt:        payload.UploadedAt,
		}, false, nil
	default:
		return model.SaveOwnerGrant{}, true, ErrOwnerVerifierUnavailable
	}
}

func parseVerifierRetryAfter(raw string) time.Duration {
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

func (v *httpSaveOwnerVerifier) renderPath(subject model.SaveOwnerSubject) string {
	r := strings.NewReplacer(
		"{appId}", url.PathEscape(subject.AppID),
		"{platform}", url.PathEscape(subject.Platform),
		"{sender}", url.PathEscape(subject.Sender),
		"{region}", url.PathEscape(subject.Region),
		"{profileId}", url.PathEscape(subject.ProfileID),
	)
	return r.Replace(v.path)
}
