package httpapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"hotarubot/ournotes-cloud/internal/cache"
	"hotarubot/ournotes-cloud/internal/config"
	"hotarubot/ournotes-cloud/internal/secret"
	"hotarubot/ournotes-cloud/internal/service"
	"hotarubot/ournotes-cloud/internal/store"
)

type stubProvider struct {
	profile []byte
	save    []byte
}

func (s *stubProvider) Name() string { return "stub" }
func (s *stubProvider) Profile(context.Context, string, string) (json.RawMessage, error) {
	return s.profile, nil
}
func (s *stubProvider) Profiles(context.Context, string, []string) (json.RawMessage, error) {
	return json.RawMessage(`{"players":[]}`), nil
}
func (s *stubProvider) Favorites(context.Context, string, string) (json.RawMessage, error) {
	return json.RawMessage(`{"totalFavorite":0}`), nil
}
func (s *stubProvider) EventRanking(context.Context, string, int64, []int) (json.RawMessage, error) {
	return json.RawMessage(`{"ranking":[{"rank":1,"point":100}]}`), nil
}
func (s *stubProvider) EventDeck(context.Context, string, int64, string) (json.RawMessage, error) {
	return json.RawMessage(`{"deck":{}}`), nil
}
func (s *stubProvider) GachaRates(context.Context, string, int64) (json.RawMessage, error) {
	return json.RawMessage(`{"rates":[]}`), nil
}
func (s *stubProvider) Announcements(context.Context, string, string) (json.RawMessage, error) {
	return json.RawMessage(`{"announcements":[]}`), nil
}
func (s *stubProvider) ProfileCard(context.Context, string, string, int) ([]byte, error) {
	return []byte("\x89PNG\r\n\x1a\n"), nil
}
func (s *stubProvider) Save(context.Context, string, string) ([]byte, error) {
	return s.save, nil
}

func gzipJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newTestServer(t *testing.T, provider *stubProvider, mutate ...func(*config.Config)) (*httptest.Server, config.Config) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Config{
		DataDir:                dir,
		DBPath:                 filepath.Join(dir, "test.db"),
		APIKey:                 "test-key",
		AdminKey:               "admin-key",
		OpenPlatformClientID:   "app_test",
		OpenPlatformInvite:     "https://bdon.moe/open-platform",
		UpstreamMode:           "gateway",
		UpstreamTimeout:        5 * time.Second,
		UpstreamMaxConcurrency: 4,
		CacheTTLProfile:        time.Minute,
		CacheTTLEvent:          time.Second,
		CacheTTLGacha:          time.Minute,
		CacheTTLAnnouncement:   time.Minute,
		CacheTTLCard:           time.Minute,
	}
	for _, fn := range mutate {
		fn(&cfg)
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	box, err := secret.New("", filepath.Join(dir, "save.key"))
	if err != nil {
		t.Fatal(err)
	}
	svc := service.New(cfg, st, cache.New(st), box, provider)
	t.Cleanup(svc.Close)
	server := httptest.NewServer(New(cfg, svc).Handler())
	t.Cleanup(server.Close)
	return server, cfg
}

func request(t *testing.T, client *http.Client, method, url, token string, body any) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp, payload
}

func TestHealthIsPublic(t *testing.T) {
	server, _ := newTestServer(t, &stubProvider{})
	resp, body := request(t, server.Client(), http.MethodGet, server.URL+"/healthz", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
}

func TestReadyzReportsReady(t *testing.T) {
	server, _ := newTestServer(t, &stubProvider{})
	resp, body := request(t, server.Client(), http.MethodGet, server.URL+"/readyz", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if !bytes.Contains(body, []byte(`"ready"`)) {
		t.Fatalf("unexpected body: %s", body)
	}
}

func TestReadyzReportsUnavailableWhenStoreClosed(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{
		DataDir:                dir,
		DBPath:                 filepath.Join(dir, "test.db"),
		APIKey:                 "test-key",
		UpstreamMode:           "gateway",
		UpstreamTimeout:        5 * time.Second,
		UpstreamMaxConcurrency: 1,
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.New("", filepath.Join(dir, "save.key"))
	if err != nil {
		t.Fatal(err)
	}
	svc := service.New(cfg, st, cache.New(st), box, &stubProvider{})
	t.Cleanup(svc.Close)
	server := httptest.NewServer(New(cfg, svc).Handler())
	t.Cleanup(server.Close)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	resp, body := request(t, server.Client(), http.MethodGet, server.URL+"/readyz", "", nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if !bytes.Contains(body, []byte("not_ready")) {
		t.Fatalf("unexpected body: %s", body)
	}
	if !bytes.Contains(body, []byte("database is not ready")) || bytes.Contains(body, []byte("database is closed")) {
		t.Fatalf("readiness error leaked internals: %s", body)
	}
}

func TestOpenPlatformInvite(t *testing.T) {
	server, _ := newTestServer(t, &stubProvider{})
	resp, body := request(t, server.Client(), http.MethodGet, server.URL+"/v1/openplatform/invite", "test-key", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	var data map[string]string
	if err := json.Unmarshal(body, &data); err != nil {
		t.Fatal(err)
	}
	if data["clientId"] != "app_test" {
		t.Fatalf("unexpected clientId: %s", body)
	}
	if data["invite"] != "https://bdon.moe/open-platform?invite=app_test" {
		t.Fatalf("unexpected invite: %s", body)
	}
}

func TestAPIKeyRequired(t *testing.T) {
	server, _ := newTestServer(t, &stubProvider{})
	resp, _ := request(t, server.Client(), http.MethodGet, server.URL+"/v1/status", "", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}
}

func TestProfileAndBindingFlow(t *testing.T) {
	provider := &stubProvider{
		profile: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111111","name":"Test Player","rankExp":"10"}}`),
		save: gzipJSON(t, map[string]any{
			"_player": map[string]any{
				"_profileId":   21111111111,
				"_name":        "Test Player",
				"_memberCards": []any{map[string]any{"_masterId": 101}},
			},
		}),
	}
	server, _ := newTestServer(t, provider)
	client := server.Client()

	resp, body := request(t, client, http.MethodGet, server.URL+"/v1/profile/tw/21111111111", "test-key", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("profile status=%d body=%s", resp.StatusCode, body)
	}
	var profile map[string]any
	if err := json.Unmarshal(body, &profile); err != nil {
		t.Fatal(err)
	}
	if profile["name"] != "Test Player" {
		t.Fatalf("unexpected profile: %s", body)
	}

	resp, body = request(t, client, http.MethodPost, server.URL+"/v1/bindings", "test-key", map[string]any{
		"platform": "qq", "platformUserId": "user-1", "region": "tw", "profileId": "21111111111",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("binding status=%d body=%s", resp.StatusCode, body)
	}
	var binding struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(body, &binding); err != nil {
		t.Fatal(err)
	}

	resp, body = request(t, client, http.MethodPost, server.URL+"/v1/saves/import", "test-key", map[string]any{"bindingId": binding.ID})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("import status=%d body=%s", resp.StatusCode, body)
	}
	var summary map[string]any
	if err := json.Unmarshal(body, &summary); err != nil {
		t.Fatal(err)
	}
	if summary["accountId"] != "21111111111" {
		t.Fatalf("unexpected summary: %s", body)
	}

	resp, body = request(t, client, http.MethodGet, server.URL+"/v1/inventory/1", "test-key", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("inventory status=%d body=%s", resp.StatusCode, body)
	}

	resp, body = request(t, client, http.MethodPost, server.URL+"/v1/deck/jobs", "test-key", map[string]any{
		"bindingId": binding.ID, "eventId": 42, "difficulty": "expert",
	})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("deck status=%d body=%s", resp.StatusCode, body)
	}
	var job map[string]any
	if err := json.Unmarshal(body, &job); err != nil {
		t.Fatal(err)
	}
	if job["status"] != "unavailable" {
		t.Fatalf("expected unavailable job, got %s", body)
	}
}

func TestAdminKey(t *testing.T) {
	server, _ := newTestServer(t, &stubProvider{})
	resp, _ := request(t, server.Client(), http.MethodGet, server.URL+"/v1/admin/status", "test-key", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected admin 401, got %d", resp.StatusCode)
	}
	resp, body := request(t, server.Client(), http.MethodGet, server.URL+"/v1/admin/status", "admin-key", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin status=%d body=%s", resp.StatusCode, body)
	}
}

func TestCardEndpointReturnsPNG(t *testing.T) {
	server, _ := newTestServer(t, &stubProvider{})
	resp, body := request(t, server.Client(), http.MethodGet, server.URL+"/v1/profile/tw/21111111111/card/1", "test-key", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("card status=%d body=%s", resp.StatusCode, body)
	}
	if resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("unexpected content type: %s", resp.Header.Get("Content-Type"))
	}
}

func TestDeckCatalogProxiesAndCaches(t *testing.T) {
	var hits int32
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/catalog/intl" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer worker-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"events":[{"id":4,"itemId":71}],"musics":[{"id":100001,"difficulties":["expert"],"title":{"zh-Hans":"迷星叫"}}]}`)
	}))
	defer worker.Close()

	server, _ := newTestServer(t, &stubProvider{}, func(cfg *config.Config) {
		cfg.HaneokaWorkerURL = worker.URL
		cfg.HaneokaWorkerToken = "worker-key"
	})

	resp, body := request(t, server.Client(), http.MethodGet, server.URL+"/v1/deck/catalog/tw", "test-key", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("catalog status=%d body=%s", resp.StatusCode, body)
	}
	if !bytes.Contains(body, []byte("迷星叫")) {
		t.Fatalf("catalog body=%s", body)
	}

	resp, _ = request(t, server.Client(), http.MethodGet, server.URL+"/v1/deck/catalog/en", "test-key", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("catalog en status=%d", resp.StatusCode)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("expected one worker call, got %d", got)
	}

	resp, _ = request(t, server.Client(), http.MethodGet, server.URL+"/v1/deck/catalog/xx", "test-key", nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad region, got %d", resp.StatusCode)
	}
}

func TestProfilesFavoritesAndSaveProgressionEndpoints(t *testing.T) {
	provider := &stubProvider{
		profile: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111111","name":"Tomori"}}`),
		save: gzipJSON(t, map[string]any{
			"_player": map[string]any{
				"_profileId":  21111111111,
				"_characters": []any{map[string]any{"_masterId": 10, "_exp": 800}},
			},
		}),
	}
	server, _ := newTestServer(t, provider)

	resp, body := request(t, server.Client(), http.MethodGet, server.URL+"/v1/profiles/tw?accountIds=21111111111", "test-key", nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("players")) {
		t.Fatalf("profiles status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = request(t, server.Client(), http.MethodGet, server.URL+"/v1/player/tw/player-1/favorites", "test-key", nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("totalFavorite")) {
		t.Fatalf("favorites status=%d body=%s", resp.StatusCode, body)
	}

	resp, body = request(t, server.Client(), http.MethodPost, server.URL+"/v1/bindings", "test-key", map[string]any{
		"platform":       "qq",
		"platformUserId": "u1",
		"region":         "tw",
		"profileId":      "21111111111",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create binding status=%d body=%s", resp.StatusCode, body)
	}
	var binding struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(body, &binding); err != nil {
		t.Fatal(err)
	}
	resp, body = request(t, server.Client(), http.MethodGet, server.URL+"/v1/saves/progression/"+strconv.FormatInt(binding.ID, 10)+"?autoImport=1", "test-key", nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"10":800`)) {
		t.Fatalf("progression status=%d body=%s", resp.StatusCode, body)
	}
}

func TestRankingDisabledReturns503(t *testing.T) {
	server, _ := newTestServer(t, &stubProvider{})
	resp, body := request(t, server.Client(), http.MethodGet, server.URL+"/v1/ranking/events/tw", "test-key", nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Error.Code != "ranking_disabled" {
		t.Fatalf("code=%q body=%s", payload.Error.Code, body)
	}
}

func TestRankingProxyForwardsAndCaches(t *testing.T) {
	var calls atomic.Int64
	var auth string
	ranking := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"tiers":[{"rank":1,"score":100}]}`))
	}))
	defer ranking.Close()

	server, _ := newTestServer(t, &stubProvider{}, func(cfg *config.Config) {
		cfg.RankingBase = ranking.URL
		cfg.RankingAPIKey = "ranking-key"
		cfg.RankingCacheTTLLine = time.Minute
	})
	for i := 0; i < 2; i++ {
		resp, body := request(t, server.Client(), http.MethodGet,
			server.URL+"/v1/ranking/events/tw/42/line?ranks=10,1,100", "test-key", nil)
		if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"rank":1`)) {
			t.Fatalf("status=%d body=%s", resp.StatusCode, body)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("ranking calls=%d, want 1 (cloud cache)", calls.Load())
	}
	if auth != "Bearer ranking-key" {
		t.Fatalf("auth=%q", auth)
	}
}

func TestRankingProxyMapsNotFound(t *testing.T) {
	ranking := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"event_not_found","message":"no such event"}}`))
	}))
	defer ranking.Close()
	server, _ := newTestServer(t, &stubProvider{}, func(cfg *config.Config) {
		cfg.RankingBase = ranking.URL
		cfg.RankingAPIKey = "ranking-key"
	})
	resp, body := request(t, server.Client(), http.MethodGet,
		server.URL+"/v1/ranking/events/tw/42/line", "test-key", nil)
	if resp.StatusCode != http.StatusNotFound || !bytes.Contains(body, []byte("event_not_found")) {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
}

func TestRankingProxyMapsTimeoutTo504(t *testing.T) {
	ranking := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(150 * time.Millisecond)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer ranking.Close()
	server, _ := newTestServer(t, &stubProvider{}, func(cfg *config.Config) {
		cfg.RankingBase = ranking.URL
		cfg.RankingAPIKey = "ranking-key"
		cfg.RankingClientTimeout = 20 * time.Millisecond
	})
	resp, body := request(t, server.Client(), http.MethodGet,
		server.URL+"/v1/ranking/events/tw/42/line", "test-key", nil)
	if resp.StatusCode != http.StatusGatewayTimeout || !bytes.Contains(body, []byte("ranking_timeout")) {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
}

func TestRankingSyncUsesTheRankingAdminKey(t *testing.T) {
	var auth string
	var body []byte
	ranking := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		body, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"upserted":1}`))
	}))
	defer ranking.Close()
	server, _ := newTestServer(t, &stubProvider{}, func(cfg *config.Config) {
		cfg.RankingBase = ranking.URL
		cfg.RankingAPIKey = "ranking-key"
		cfg.RankingAdminKey = "ranking-admin"
	})
	resp, responseBody := request(t, server.Client(), http.MethodPost,
		server.URL+"/v1/ranking/events/sync", "test-key",
		map[string]any{"region": "tw", "events": []any{}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, responseBody)
	}
	if auth != "Bearer ranking-admin" {
		t.Fatalf("ranking auth=%q", auth)
	}
	if !bytes.Contains(body, []byte(`"region":"tw"`)) {
		t.Fatalf("ranking body=%s", body)
	}
}
