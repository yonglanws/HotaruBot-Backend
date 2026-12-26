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

type failingProfileProvider struct {
	fakeProvider
	err error
}

func (f *failingProfileProvider) Profile(ctx context.Context, region, profileID string) (json.RawMessage, error) {
	return nil, f.err
}

func TestUpsertBindingFailsClosedOnProfileError(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"not found", &upstream.Error{Status: http.StatusNotFound, Code: "not_found", Message: "missing"}},
		{"upstream 502", &upstream.Error{Status: http.StatusBadGateway, Code: "upstream_failure", Message: "bad gateway"}},
		{"upstream 503", &upstream.Error{Status: http.StatusServiceUnavailable, Code: "upstream_unavailable", Message: "down"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := store.Open(":memory:")
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			defer st.Close()
			svc := &Service{
				cfg:      config.Config{CacheTTLProfile: time.Minute, MaxBindingsPerRegion: 5},
				store:    st,
				cache:    cache.New(st),
				upstream: &failingProfileProvider{err: tc.err},
			}
			_, _, err = svc.UpsertBinding(context.Background(), "qq_official", "u1", "jp", "7495497667418757925", false)
			if !errors.Is(err, tc.err) {
				t.Fatalf("got err=%v, want %v", err, tc.err)
			}
			rows, listErr := st.ListBindings(context.Background(), "qq_official", "u1")
			if listErr != nil {
				t.Fatalf("list bindings: %v", listErr)
			}
			if len(rows) != 0 {
				t.Fatalf("expected 0 stored bindings on profile error, got %+v", rows)
			}
		})
	}
}
