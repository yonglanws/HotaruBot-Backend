package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/secret"
	"hotarubot-backend/ournotes-cloud/internal/service"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

type stubArenaLookup struct {
	search string
	window string
	err    error
	hits   atomic.Int32
}

func (s *stubArenaLookup) ArenaPlayer(context.Context, string, int64, int64, string) ([]byte, error) {
	s.hits.Add(1)
	if s.err != nil {
		return nil, s.err
	}
	return []byte(s.search), nil
}

func (s *stubArenaLookup) ArenaRankingWindow(context.Context, string, int64, int64, int64) ([]byte, error) {
	s.hits.Add(1)
	if s.err != nil {
		return nil, s.err
	}
	return []byte(s.window), nil
}

func newArenaPlayerServer(t *testing.T, lookup *stubArenaLookup) (*httptest.Server, config.Config) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Config{
		DataDir:       dir,
		DBPath:        filepath.Join(dir, "test.db"),
		APIKey:        "change-me",
		UpstreamMode:  "gateway",
		CacheTTLEvent: time.Minute,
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
	provider := upstream.NewGateway("http://127.0.0.1:1", "change-me", 5, 1, 0)
	svc := service.New(cfg, st, cache.New(st), box, provider)
	if lookup != nil {
		svc.SetArenaLookup(lookup)
	}
	t.Cleanup(svc.Close)
	server := httptest.NewServer(New(cfg, svc).Handler())
	t.Cleanup(server.Close)
	return server, cfg
}

func arenaPlayerFixture() *stubArenaLookup {
	row := func(rank int, point int, id, name string) string {
		return `{"rank":` + itoaTest(rank) + `,"tied":false,"playerId":"p-` + id + `","profileId":"` + id +
			`","name":"` + name + `","rankExp":100,"favoriteMemberCardId":64,"point":` + itoaTest(point) +
			`,"deckId":1,"deckName":"deck","cards":[]}`
	}
	return &stubArenaLookup{
		search: `{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","observedAtMs":2000,"row":` +
			row(10, 500, "21111111111", "self") + `}`,
		window: `{"region":"tw","seasonId":"2","bandId":"1","start":5,"end":104,"maxRank":20,"observedAtMs":2000,"rows":[` +
			row(9, 501, "21111111110", "p9") + `,` + row(10, 500, "21111111111", "self") + `,` +
			row(11, 499, "21111111112", "p11") + `]}`,
	}
}

func itoaTest(value int) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func TestArenaPlayerEndpoint(t *testing.T) {
	lookup := arenaPlayerFixture()
	server, cfg := newArenaPlayerServer(t, lookup)
	path := "/v1/arena/TW/2/player/21111111111?bandId=1&window=5"
	for i := 0; i < 2; i++ {
		resp, raw := request(t, server.Client(), http.MethodGet, server.URL+path, cfg.APIKey, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
		}
		var body service.ArenaPlayerResponse
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		if body.Region != "tw" || body.Rank != 10 || body.Point != 500 || body.WindowStart != 5 ||
			body.WindowEnd != 15 || len(body.Ranking) != 3 || !body.Ranking[1].IsSelf {
			t.Fatalf("unexpected body: %+v", body)
		}
	}
	if lookup.hits.Load() != 2 {
		t.Fatalf("expected one search + one window call across cache hits, got %d", lookup.hits.Load())
	}
}

func TestArenaPlayerEndpointValidationAndAuth(t *testing.T) {
	lookup := arenaPlayerFixture()
	server, cfg := newArenaPlayerServer(t, lookup)
	resp, _ := request(t, server.Client(), http.MethodGet, server.URL+"/v1/arena/tw/2/player/21111111111?bandId=1", "", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d", resp.StatusCode)
	}
	for _, path := range []string{
		"/v1/arena/cn/2/player/21111111111?bandId=1",
		"/v1/arena/tw/0/player/21111111111?bandId=1",
		"/v1/arena/tw/2/player/21111111111",
		"/v1/arena/tw/2/player/21111111111?bandId=0",
		"/v1/arena/tw/2/player/21111111111?bandId=1&bandId=2",
		"/v1/arena/tw/2/player/21111111111?bandId=1&window=0",
		"/v1/arena/tw/2/player/21111111111?bandId=1&window=50",
		"/v1/arena/tw/2/player/31119987976?bandId=1",
	} {
		resp, raw := request(t, server.Client(), http.MethodGet, server.URL+path, cfg.APIKey, nil)
		if resp.StatusCode != http.StatusBadRequest || !bytes.Contains(raw, []byte(`"invalid_request"`)) {
			t.Fatalf("path=%s status=%d body=%s", path, resp.StatusCode, raw)
		}
	}
	if lookup.hits.Load() != 0 {
		t.Fatalf("invalid requests reached lookup %d times", lookup.hits.Load())
	}
}

func TestArenaPlayerEndpointErrors(t *testing.T) {
	lookup := arenaPlayerFixture()
	server, cfg := newArenaPlayerServer(t, lookup)
	lookup.search = `{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","row":null}`
	resp, raw := request(t, server.Client(), http.MethodGet, server.URL+"/v1/arena/tw/2/player/21111111111?bandId=1", cfg.APIKey, nil)
	if resp.StatusCode != http.StatusNotFound || !bytes.Contains(raw, []byte(`arena_player_not_found`)) {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}

	disabled, cfg2 := newArenaPlayerServer(t, nil)
	resp, raw = request(t, disabled.Client(), http.MethodGet, disabled.URL+"/v1/arena/tw/2/player/21111111111?bandId=1", cfg2.APIKey, nil)
	if resp.StatusCode != http.StatusServiceUnavailable || !bytes.Contains(raw, []byte(`arena_lookup_disabled`)) {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}

	lookup.search = arenaPlayerFixture().search
	lookup.err = &upstream.Error{Status: http.StatusServiceUnavailable, Code: "arena_lookup_unavailable", Message: "internal detail", Upstream: "haneoka"}
	serverUnavailable, cfg4 := newArenaPlayerServer(t, lookup)
	resp, raw = request(t, serverUnavailable.Client(), http.MethodGet, serverUnavailable.URL+"/v1/arena/tw/2/player/21111111111?bandId=1", cfg4.APIKey, nil)
	if resp.StatusCode != http.StatusServiceUnavailable || !bytes.Contains(raw, []byte(`arena_lookup_unavailable`)) || bytes.Contains(raw, []byte("internal detail")) {
		t.Fatalf("unavailable status=%d body=%s", resp.StatusCode, raw)
	}

	lookup.window = `{"region":"tw","seasonId":"2","bandId":"1","start":5,"rows":[]}`
	lookup.err = nil
	server2, cfg3 := newArenaPlayerServer(t, lookup)
	resp, raw = request(t, server2.Client(), http.MethodGet, server2.URL+"/v1/arena/tw/2/player/21111111111?bandId=1&window=5", cfg3.APIKey, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"isSelf":true`)) {
		t.Fatalf("missing self fallback status=%d body=%s", resp.StatusCode, raw)
	}
}
