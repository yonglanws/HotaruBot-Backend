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
// 404/400/401/403 are definitive; transport, timeout, rate limit and 5xx are not.
func IsRetryable(err error) bool {
	var e *Error
	if !errors.As(err, &e) {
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

// Provider is the query surface shared by the self-hosted gateway and the
// StarMoe Open Platform.
type Provider interface {
	Name() string
	Profile(ctx context.Context, region, profileID string) (json.RawMessage, error)
	Profiles(ctx context.Context, region string, accountIDs []string) (json.RawMessage, error)
	Favorites(ctx context.Context, region, playerID string) (json.RawMessage, error)
	EventRanking(ctx context.Context, region string, eventID int64, ranks []int) (json.RawMessage, error)
	EventDeck(ctx context.Context, region string, eventID int64, playerID string) (json.RawMessage, error)
	GachaRates(ctx context.Context, region string, gachaID int64) (json.RawMessage, error)
	Announcements(ctx context.Context, region, tab string) (json.RawMessage, error)
	ProfileCard(ctx context.Context, region, profileID string, page int) ([]byte, error)
	Save(ctx context.Context, saveServer, accountID string) ([]byte, error)
}
