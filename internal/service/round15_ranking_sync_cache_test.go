package service

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"net/http"
	"net/http/httptest"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/rankingclient"
	cloudstore "hotarubot-backend/ournotes-cloud/internal/store"
)

func TestRound15SyncRankingEventsInvalidatesEventsCacheOnSuccessOnly(t *testing.T) {
	var listHits, importHits atomic.Int32
	var failImport atomic.Bool
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/events/tw":
			listHits.Add(1)
			_, _ = w.Write([]byte(`{"events":[{"eventId":` + jsonNumber(listHits.Load()) + `}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/events/import":
			importHits.Add(1)
			if failImport.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"boom"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"upserted":1}`))
		default:
			t.Errorf("unexpected ranking upstream call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstreamSrv.Close()

	st, err := cloudstore.Open(filepath.Join(t.TempDir(), "round15.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := cache.New(st)
	defer c.Close()
	svc := &Service{
		cfg:     config.Config{RankingCacheTTLEvents: 5 * time.Minute},
		cache:   c,
		ranking: rankingclient.New(upstreamSrv.URL, "rank-read-key", "rank-admin-key", 2*time.Second),
	}

	// Prime cache with generation 1.
	_, err = svc.RankingEvents(context.Background(), "tw", "all", 20)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = svc.RankingEvents(context.Background(), "tw", "all", 20)
	if listHits.Load() != 1 {
		t.Fatalf("expected cached second read, got %d upstream hits", listHits.Load())
	}

	// Successful calendar sync must invalidate the cached event list.
	_, err = svc.SyncRankingEvents(context.Background(), json.RawMessage(`{"region":"tw","events":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := svc.RankingEvents(context.Background(), "tw", "all", 20)
	if err != nil {
		t.Fatal(err)
	}
	if listHits.Load() != 2 {
		t.Fatalf("event list served stale cached data after successful sync: upstream hits=%d", listHits.Load())
	}
	if string(fresh) == "" {
		t.Fatal("empty fresh payload")
	}

	// Failed sync must leave existing cache intact (avoid outage-induced stampede).
	failImport.Store(true)
	_, err = svc.SyncRankingEvents(context.Background(), json.RawMessage(`{"region":"tw","events":[]}`))
	if err == nil {
		t.Fatal("expected sync error on upstream 500")
	}
	_, err = svc.RankingEvents(context.Background(), "tw", "all", 20)
	if err != nil {
		t.Fatal(err)
	}
	if listHits.Load() != 2 {
		t.Fatalf("failed sync evicted cache unexpectedly: upstream hits=%d, want 2", listHits.Load())
	}
}

func jsonNumber(n int32) string {
	b, _ := json.Marshal(int(n))
	return string(b)
}
