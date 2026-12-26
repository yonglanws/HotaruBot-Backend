package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

type round15UpsertProfileProvider struct {
	fakeProvider
	err error
}

func (p *round15UpsertProfileProvider) Profile(ctx context.Context, region, profileID string) (json.RawMessage, error) {
	if p.err != nil {
		return nil, p.err
	}
	return json.RawMessage(`{"playerProfile":{"id":"synthetic-player-1","profileId":"` + profileID + `","name":"Synthetic"}}`), nil
}

func TestRound15UpsertBindingStatusCodeAndRetryAfter429Timeout(t *testing.T) {
	cases := []struct {
		name        string
		providerErr error
		wantStatus  int
		wantCode    string
		wantIs      error
	}{
		{
			name:        "429 rate limited",
			providerErr: &upstream.Error{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "too many requests", Upstream: "upstream"},
			wantStatus:  http.StatusTooManyRequests,
			wantCode:    "rate_limited",
		},
		{
			name:        "504 upstream timeout",
			providerErr: &upstream.Error{Status: http.StatusGatewayTimeout, Code: "upstream_timeout", Message: "upstream timed out", Upstream: "upstream"},
			wantStatus:  http.StatusGatewayTimeout,
			wantCode:    "upstream_timeout",
		},
		{
			name:        "context deadline exceeded",
			providerErr: context.DeadlineExceeded,
			wantIs:      context.DeadlineExceeded,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := store.Open(":memory:")
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			defer st.Close()
			provider := &round15UpsertProfileProvider{err: tc.providerErr}
			svc := &Service{
				cfg:      config.Config{CacheTTLProfile: time.Minute, MaxBindingsPerRegion: 5},
				store:    st,
				cache:    cache.New(st),
				upstream: provider,
			}
			const sender = "synthetic-openid-upsert-1"
			_, _, err = svc.UpsertBinding(context.Background(), "qq_official", sender, "jp", "10000000001", false)
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if tc.wantIs != nil {
				if !errors.Is(err, tc.wantIs) {
					t.Fatalf("errors.Is(%v, %v) = false", err, tc.wantIs)
				}
			} else {
				var up *upstream.Error
				if !errors.As(err, &up) {
					t.Fatalf("expected *upstream.Error, got %T (%v)", err, err)
				}
				if up.Status != tc.wantStatus || up.Code != tc.wantCode {
					t.Fatalf("status/code = %d/%q, want %d/%q", up.Status, up.Code, tc.wantStatus, tc.wantCode)
				}
			}
			rows, listErr := st.ListBindings(context.Background(), "qq_official", sender)
			if listErr != nil {
				t.Fatalf("list bindings: %v", listErr)
			}
			if len(rows) != 0 {
				t.Fatalf("expected 0 bindings persisted on upstream failure, got %d", len(rows))
			}

			// Recovery retry must succeed immediately (429/timeout is not negatively cached).
			provider.err = nil
			b, created, err := svc.UpsertBinding(context.Background(), "qq_official", sender, "jp", "10000000001", false)
			if err != nil || !created {
				t.Fatalf("retry after transient failure failed: created=%v err=%v", created, err)
			}
			if b.ProfileID != "10000000001" || b.Region != "jp" {
				t.Fatalf("unexpected persisted binding: %+v", b)
			}
		})
	}
}
