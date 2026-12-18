package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Error is one classified upstream failure.
type Error struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
	Upstream   string

	// Only local cancellation/admission errors wrap the caller's context error.
	// A configured HTTP client timeout is a provider error, not a local one.
	contextErr error
	dispatched bool
}

func (e *Error) Unwrap() error { return e.contextErr }

func localError(upstreamName string, cause error, dispatched bool) *Error {
	code, message := "timeout", "request deadline exceeded"
	if errors.Is(cause, context.Canceled) {
		code, message = "canceled", "request canceled"
	}
	return &Error{Code: code, Message: message, Upstream: upstreamName, contextErr: cause, dispatched: dispatched}
}

func isLocalFailure(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (e *Error) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s: %s (HTTP %d, %s)", e.Upstream, e.Message, e.Status, e.Code)
	}
	return fmt.Sprintf("%s: HTTP %d (%s)", e.Upstream, e.Status, e.Code)
}

func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// IsRetryable reports whether a different upstream may answer the same query.
// Caller cancellation, local admission timeouts, and definitive HTTP errors
// (e.g. 404/400/401/403) are not retryable provider failures.
func IsRetryable(err error) bool {
	var e *Error
	if !errors.As(err, &e) || e.contextErr != nil {
		return false
	}
	switch e.Status {
	case 0, http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func timeoutOf(seconds int) time.Duration {
	if seconds < 1 {
		seconds = 12
	}
	return time.Duration(seconds) * time.Second
}

// CeilTimeoutSeconds converts a configured timeout to whole seconds without
// overflowing the ceiling addition, clamping to the largest duration that can
// still be represented when converted back to time.Duration.
func CeilTimeoutSeconds(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	seconds := d / time.Second
	if d%time.Second != 0 {
		seconds++
	}
	const maxTimeoutSeconds = time.Duration(9223372036)
	if seconds > maxTimeoutSeconds {
		seconds = maxTimeoutSeconds
	}
	return int(seconds)
}

// SaveLinkProvider is the separate Open Platform consent contract. A game
// gateway can supply public profiles but cannot establish save ownership.
type SaveLinkProvider interface {
	StartSaveLink(ctx context.Context, clientID, subject string) (SaveLinkStart, error)
	SaveLinkStatus(ctx context.Context, clientID, subject, ticket string) (SaveLinkStatus, error)
	VerifySaveOwner(ctx context.Context, clientID, subject, region, profileID string) (SaveOwnerProof, error)
}

// Provider is the query surface shared by the self-hosted gateway and the
// StarMoe Open Platform.
type Provider interface {
	Name() string
	Profile(ctx context.Context, region, profileID string) (json.RawMessage, error)
	Profiles(ctx context.Context, region string, accountIDs []string) (json.RawMessage, error)
	Favorites(ctx context.Context, region, playerID string) (json.RawMessage, error)
	EventRanking(ctx context.Context, region string, eventID int64, ranks []int) (json.RawMessage, error)
	ChallengeRanking(ctx context.Context, region string, challengeMusicID int64) (json.RawMessage, error)
	ChallengeTotalRanking(ctx context.Context, region string, eventID int64) (json.RawMessage, error)
	MusicRanking(ctx context.Context, region string, musicID int64) (json.RawMessage, error)
	ArenaRanking(ctx context.Context, region string, seasonID, rankingStart, rankingEnd int64, bandID *int64) (json.RawMessage, error)
	ArenaDeckTrend(ctx context.Context, region string, seasonID, musicID int64) (json.RawMessage, error)
	EventDeck(ctx context.Context, region string, eventID int64, playerID string) (json.RawMessage, error)
	Circle(ctx context.Context, region, circleID string) (json.RawMessage, error)
	CircleSearch(ctx context.Context, region, name string) (json.RawMessage, error)
	GachaRates(ctx context.Context, region string, gachaID int64) (json.RawMessage, error)
	Announcements(ctx context.Context, region, tab string) (json.RawMessage, error)
	ProfileCard(ctx context.Context, region, profileID string, page int) ([]byte, error)
	Save(ctx context.Context, saveServer, accountID string) ([]byte, error)
}
