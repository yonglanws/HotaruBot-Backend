package httpapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/service"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

func TestMetricsReportsActualUpstream429AndCacheHits(t *testing.T) {
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/event/43/") {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer gateway.Close()
	open := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ranking":[{"rank":1,"point":100}]}`))
	}))
	defer open.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Config{APIKey: newRequestID(), AdminKey: newRequestID(), UpstreamMode: "hybrid", CacheTTLEvent: time.Minute}
	up := upstream.NewRouter(cfg.UpstreamMode, upstream.NewGateway(gateway.URL, newRequestID(), 3, 1, 0),
		upstream.NewOpenPlatform(open.URL, newRequestID(), 3, 1, 0))
	svc := service.New(cfg, st, cache.New(st), nil, up)
	defer svc.Close()
	srv := httptest.NewServer(New(cfg, svc).Handler())
	defer srv.Close()

	if resp, _ := request(t, srv.Client(), http.MethodGet, srv.URL+"/metrics", cfg.APIKey, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("non-admin metrics status = %d", resp.StatusCode)
	}
	for _, id := range []int{42, 42, 43} {
		resp, payload := request(t, srv.Client(), http.MethodGet, fmt.Sprintf("%s/v1/event/tw/%d/ranking?ranks=1", srv.URL, id), cfg.APIKey, nil)
		want := http.StatusOK
		if id == 43 {
			want = http.StatusNotFound
		}
		if resp.StatusCode != want {
			t.Fatalf("ranking status = %d, want %d: %s", resp.StatusCode, want, payload)
		}
	}

	resp, payload := request(t, srv.Client(), http.MethodGet, srv.URL+"/metrics", cfg.AdminKey, nil)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("metrics status = %d, content-type = %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	text := string(payload)
	for _, sample := range []string{
		"hotarubot_ready 1",
		"hotarubot_cache_memory_hits_total 1",
		"hotarubot_cache_misses_total 2",
		`hotarubot_upstream_requests_total{upstream="gateway",mode="hybrid"} 2`,
		`hotarubot_upstream_errors_total{upstream="gateway",mode="hybrid"} 2`,
		`hotarubot_upstream_responses_total{upstream="gateway",mode="hybrid"} 2`,
		`hotarubot_upstream_rate_limited_total{upstream="gateway",mode="hybrid"} 1`,
		`hotarubot_upstream_rate_limited_total{upstream="openplatform",mode="hybrid"} 0`,
		`hotarubot_upstream_fallbacks_total{mode="hybrid"} 1`,
		`hotarubot_http_requests_total{status="404"} 1`,
		`hotarubot_http_requests_total{status="401"} 1`,
	} {
		if !strings.Contains(text, sample+"\n") {
			t.Errorf("missing sample %s in metrics", sample)
		}
	}
	families := make(map[string]bool)
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "# TYPE ") {
			continue
		}
		name := strings.Fields(line)[2]
		if families[name] {
			t.Errorf("duplicate Prometheus TYPE for %s", name)
		}
		families[name] = true
	}
	if strings.Contains(text, cfg.APIKey) || strings.Contains(text, cfg.AdminKey) || strings.Contains(text, "/v1/event/") {
		t.Error("metrics contain credentials or request paths")
	}
}

func TestMetricsRemainAvailableWhenDatabaseIsNotReady(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{AdminKey: newRequestID()}
	svc := service.New(cfg, st, cache.New(st), nil, &stubProvider{})
	defer svc.Close()
	srv := httptest.NewServer(New(cfg, svc).Handler())
	defer srv.Close()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	resp, payload := request(t, srv.Client(), http.MethodGet, srv.URL+"/metrics", cfg.AdminKey, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(payload), "\nhotarubot_ready 0\n") ||
		!strings.Contains(string(payload), "\nhotarubot_deck_queue_depth 0\n") {
		t.Fatalf("status = %d, metrics did not expose not-ready and queue counters: %s", resp.StatusCode, payload)
	}
}
