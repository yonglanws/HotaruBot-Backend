package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

func TestRetryAfterSubsecondRoundsUpToOne(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	writeError(rec, req, &upstream.Error{
		Status:     http.StatusTooManyRequests,
		Code:       "rate_limited",
		Message:    "slow down",
		RetryAfter: 100 * time.Millisecond,
	})
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("status=%d Retry-After=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
}
