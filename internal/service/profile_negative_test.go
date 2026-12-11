package service

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

func TestProfileReplaysDefinitive404(t *testing.T) {
	fake := &fakeProvider{err: &upstream.Error{Status: http.StatusNotFound, Code: "not_found", Message: "missing"}}
	svc, _ := newTestService(t, fake)

	for i := 0; i < 2; i++ {
		_, err := svc.Profile(context.Background(), "tw", "21111111111")
		var upstreamErr *upstream.Error
		if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusNotFound || upstreamErr.Code != "not_found" {
			t.Fatalf("call %d err = %v, want the same 404 not_found", i+1, err)
		}
	}
	if fake.profileHits != 1 {
		t.Fatalf("upstream hits = %d, want 1 for a remembered 404", fake.profileHits)
	}
}

func TestProfileDoesNotRememberTransientUpstreamErrors(t *testing.T) {
	for _, status := range []int{0, http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			fake := &fakeProvider{err: &upstream.Error{Status: status, Code: "upstream"}}
			svc, _ := newTestService(t, fake)

			for i := 0; i < 2; i++ {
				if _, err := svc.Profile(context.Background(), "tw", "21111111111"); err == nil {
					t.Fatalf("call %d succeeded, want upstream error", i+1)
				}
			}
			if fake.profileHits != 2 {
				t.Fatalf("upstream hits = %d, want 2 for status %d", fake.profileHits, status)
			}
		})
	}
}
