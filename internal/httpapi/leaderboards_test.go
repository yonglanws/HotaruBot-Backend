package httpapi

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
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

func newLeaderboardServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, config.Config) {
	t.Helper()
	remote := httptest.NewServer(handler)
	t.Cleanup(remote.Close)
	dir := t.TempDir()
	cfg := config.Config{
		DataDir:           dir,
		DBPath:            filepath.Join(dir, "test.db"),
		APIKey:            "change-me",
		UpstreamMode:      "gateway",
		CacheTTLEvent:     time.Minute,
		CacheTTLProfile:   time.Minute,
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
	provider := upstream.NewGateway(remote.URL, "change-me", 5, 2, 0)
	svc := service.New(cfg, st, cache.New(st), box, provider)
	t.Cleanup(svc.Close)
	server := httptest.NewServer(New(cfg, svc).Handler())
	t.Cleanup(server.Close)
	return server, cfg
}

func TestLeaderboardProxyPreservesPayloadAndCachesCanonicalRegion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		path    string
		pathTW  string
		remote  string
		payload string
	}{
		{
			name:    "music",
			path:    "/v1/music/TW/42/ranking",
			pathTW:  "/v1/music/tw/42/ranking",
			remote:  "/v1/tw/music/42/ranking",
			payload: `{"players":[{"score":90,"playerData":{"id":"9007199254740993"}},{"score":100}],"unknown":"retained"}`,
		},
		{
			name:    "arena",
			path:    "/v1/arena/TW/42/ranking/1/100",
			pathTW:  "/v1/arena/tw/42/ranking/1/100",
			remote:  "/v1/tw/arena/42/ranking/1/100",
			payload: `{"ranking":[{"rank":8,"point":10},{"rank":3}],"maxRank":"9007199254740993"}`,
		},
		{
			name:    "arena deck trend",
			path:    "/v1/arena/TW/42/music/100/deck-trend",
			pathTW:  "/v1/arena/tw/42/music/100/deck-trend",
			remote:  "/v1/tw/arena/42/music/100/deck-trend",
			payload: `{"trend":[{"deck":{}}],"unknown":"retained"}`,
		},
		{
			name:    "circle",
			path:    "/v1/circle/TW/123456789012345678901234",
			pathTW:  "/v1/circle/tw/123456789012345678901234",
			remote:  "/v1/tw/circle/123456789012345678901234",
			payload: `{"circle":{"id":123456789012345678901234},"unknown":"retained"}`,
		},
		{
			name:    "circle search",
			path:    "/v1/circles/TW/search?name=MyCircle",
			pathTW:  "/v1/circles/tw/search?name=MyCircle",
			remote:  "/v1/tw/circles/search/MyCircle",
			payload: `{"circles":[{"id":1}],"unknown":"retained"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			server, cfg := newLeaderboardServer(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.URL.Path != tc.remote {
					t.Errorf("upstream path=%s, want %s", r.URL.Path, tc.remote)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.payload)
			})
			for _, path := range []string{tc.path, tc.pathTW} {
				resp, raw := request(t, server.Client(), http.MethodGet, server.URL+path, cfg.APIKey, nil)
				if resp.StatusCode != http.StatusOK || string(raw) != tc.payload {
					t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
				}
			}
			if hits.Load() != 1 {
				t.Fatalf("normalized region should share cache, upstream calls=%d", hits.Load())
			}
		})
	}
}

func TestArenaLeaderboardKeepsBandPresenceAndQueryParametersInCache(t *testing.T) {
	var hits atomic.Int32
	server, cfg := newLeaderboardServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"path":"`+r.URL.Path+`"}`)
	})
	for _, tc := range []struct {
		path   string
		remote string
	}{
		{"/v1/arena/tw/42/ranking/1/10", "/v1/tw/arena/42/ranking/1/10"},
		{"/v1/arena/tw/42/ranking/1/10?bandId=0", "/v1/tw/arena/42/ranking/1/10/band/0"},
		{"/v1/arena/tw/42/ranking/1/10?bandId=2", "/v1/tw/arena/42/ranking/1/10/band/2"},
		{"/v1/arena/tw/43/ranking/1/10", "/v1/tw/arena/43/ranking/1/10"},
		{"/v1/arena/tw/42/ranking/11/20", "/v1/tw/arena/42/ranking/11/20"},
		{"/v1/arena/jp/42/ranking/1/10", "/v1/jp/arena/42/ranking/1/10"},
	} {
		for i := 0; i < 2; i++ {
			resp, raw := request(t, server.Client(), http.MethodGet, server.URL+tc.path, cfg.APIKey, nil)
			if resp.StatusCode != http.StatusOK || string(raw) != `{"path":"`+tc.remote+`"}` {
				t.Fatalf("path=%s status=%d body=%s", tc.path, resp.StatusCode, raw)
			}
		}
	}
	if hits.Load() != 6 {
		t.Fatalf("expected one call per distinct query, got %d", hits.Load())
	}
}

func TestLeaderboardRejectsInvalidParametersBeforeUpstream(t *testing.T) {
	var hits atomic.Int32
	server, cfg := newLeaderboardServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{}`)
	})
	for _, path := range []string{
		"/v1/music/cn/42/ranking",
		"/v1/music/tw/0/ranking",
		"/v1/music/tw/-1/ranking",
		"/v1/music/tw/no/ranking",
		"/v1/music/tw/9223372036854775808/ranking",
		"/v1/arena/cn/42/ranking/1/10",
		"/v1/arena/tw/0/ranking/1/10",
		"/v1/arena/tw/42/ranking/0/10",
		"/v1/arena/tw/42/ranking/20/10",
		"/v1/arena/tw/42/ranking/1/101",
		"/v1/arena/tw/42/ranking/1/10?bandId=-1",
		"/v1/arena/tw/42/ranking/1/10?bandId=abc",
		"/v1/arena/tw/42/ranking/1/10?bandId=",
		"/v1/arena/tw/42/ranking/1/10?bandId=0&bandId=1",
		"/v1/arena/cn/42/music/100/deck-trend",
		"/v1/arena/tw/0/music/100/deck-trend",
		"/v1/arena/tw/42/music/0/deck-trend",
		"/v1/arena/tw/42/music/no/deck-trend",
		"/v1/circle/cn/123",
		"/v1/circle/tw/abc",
		"/v1/circle/tw/12a",
		"/v1/circle/tw/1234567890123456789012345",
		"/v1/circles/cn/search?name=MyCircle",
		"/v1/circles/tw/search",
		"/v1/circles/tw/search?name=",
		"/v1/circles/tw/search?name=%20%20",
		"/v1/circles/tw/search?name=a/b",
		"/v1/circles/tw/search?name=a%0Ab",
		"/v1/circles/tw/search?name=" + strings.Repeat("x", 101),
	} {
		t.Run(path, func(t *testing.T) {
			resp, raw := request(t, server.Client(), http.MethodGet, server.URL+path, cfg.APIKey, nil)
			if resp.StatusCode != http.StatusBadRequest || !bytes.Contains(raw, []byte(`"invalid_request"`)) {
				t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid requests reached upstream %d times", hits.Load())
	}
}

func TestLeaderboardRequiresAuthentication(t *testing.T) {
	var hits atomic.Int32
	server, _ := newLeaderboardServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	})
	for _, path := range []string{"/v1/music/tw/42/ranking", "/v1/arena/tw/42/ranking/1/10",
		"/v1/arena/tw/42/music/100/deck-trend", "/v1/circle/tw/123", "/v1/circles/tw/search?name=MyCircle"} {
		resp, _ := request(t, server.Client(), http.MethodGet, server.URL+path, "", nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s returned %d", path, resp.StatusCode)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("unauthenticated request reached upstream")
	}
}

func TestLeaderboardDoesNotCacheUpstreamErrors(t *testing.T) {
	for _, path := range []string{"/v1/music/tw/42/ranking", "/v1/arena/tw/42/ranking/1/10",
		"/v1/arena/tw/42/music/100/deck-trend", "/v1/circle/tw/123", "/v1/circles/tw/search?name=MyCircle"} {
		t.Run(path, func(t *testing.T) {
			var hits atomic.Int32
			server, cfg := newLeaderboardServer(t, func(w http.ResponseWriter, r *http.Request) {
				if hits.Add(1) == 1 {
					w.Header().Set("Retry-After", "5")
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = io.WriteString(w, `{"error":{"kind":"rate_limited"}}`)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{}`)
			})
			resp, _ := request(t, server.Client(), http.MethodGet, server.URL+path, cfg.APIKey, nil)
			if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "5" {
				t.Fatalf("status=%d retry=%s", resp.StatusCode, resp.Header.Get("Retry-After"))
			}
			resp, _ = request(t, server.Client(), http.MethodGet, server.URL+path, cfg.APIKey, nil)
			if resp.StatusCode != http.StatusOK || hits.Load() != 2 {
				t.Fatalf("recovery status=%d upstream calls=%d", resp.StatusCode, hits.Load())
			}
		})
	}
}

func TestMusicLeaderboardDoesNotShareCacheBetweenSongs(t *testing.T) {
	var hits atomic.Int32
	server, cfg := newLeaderboardServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"players":[]}`)
	})
	for _, id := range []string{"42", "43", "42"} {
		resp, raw := request(t, server.Client(), http.MethodGet, server.URL+"/v1/music/tw/"+id+"/ranking", cfg.APIKey, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("different songs should have different cache keys, calls=%d", hits.Load())
	}
}

func TestCircleSearchEscapesNameAndSharesTrimmedCache(t *testing.T) {
	var escaped atomic.Value
	var hits atomic.Int32
	server, cfg := newLeaderboardServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		escaped.Store(r.URL.EscapedPath())
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"circles":[]}`)
	})
	for _, path := range []string{
		"/v1/circles/tw/search?name=My%20Circle",
		"/v1/circles/tw/search?name=%20My%20Circle%20",
	} {
		resp, raw := request(t, server.Client(), http.MethodGet, server.URL+path, cfg.APIKey, nil)
		if resp.StatusCode != http.StatusOK || string(raw) != `{"circles":[]}` {
			t.Fatalf("path=%s status=%d body=%s", path, resp.StatusCode, raw)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("trimmed name should share cache, upstream calls=%d", hits.Load())
	}
	if got := escaped.Load(); got != "/v1/tw/circles/search/My%20Circle" {
		t.Fatalf("escaped upstream path=%v", got)
	}
}

func TestCircleEndpointsKeepIDsInCacheKey(t *testing.T) {
	var hits atomic.Int32
	server, cfg := newLeaderboardServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{}`)
	})
	for _, path := range []string{
		"/v1/circle/tw/1", "/v1/circle/tw/2", "/v1/circle/tw/1",
		"/v1/circles/tw/search?name=Alpha", "/v1/circles/tw/search?name=Beta", "/v1/circles/tw/search?name=Alpha",
	} {
		resp, raw := request(t, server.Client(), http.MethodGet, server.URL+path, cfg.APIKey, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("path=%s status=%d body=%s", path, resp.StatusCode, raw)
		}
	}
	if hits.Load() != 4 {
		t.Fatalf("distinct circle ids/names should not share cache, calls=%d", hits.Load())
	}
}
