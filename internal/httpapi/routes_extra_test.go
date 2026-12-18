package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
)

func TestDeckGachaAnnouncementRoutesAndValidation(t *testing.T) {
	server, cfg := newTestServer(t, &stubProvider{})
	call := func(path string) (*http.Response, []byte) {
		return request(t, server.Client(), http.MethodGet, server.URL+path, cfg.APIKey, nil)
	}
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/v1/event/tw/42/deck/player-1", `{"deck":{}}`},
		{"/v1/gacha/tw/5/rates", `{"rates":[]}`},
		{"/v1/announcements/tw?tab=opening_events", `{"announcements":[]}`},
	} {
		resp, body := call(tc.path)
		if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(tc.want)) {
			t.Fatalf("%s: HTTP %d %s", tc.path, resp.StatusCode, body)
		}
	}
	for _, path := range []string{
		"/v1/event/tw/0/deck/player-1",
		"/v1/event/tw/42/deck/bad!id",
		"/v1/gacha/tw/0/rates",
		"/v1/announcements/tw?tab=bogus",
	} {
		resp, body := call(path)
		if resp.StatusCode != http.StatusBadRequest || !bytes.Contains(body, []byte("invalid_request")) {
			t.Fatalf("%s: HTTP %d %s", path, resp.StatusCode, body)
		}
	}
}

func TestStatusAndAdminPurge(t *testing.T) {
	provider := &stubProvider{profile: []byte(`{"playerProfile":{"id":"p","profileId":"21111111111","name":"P"}}`)}
	server, cfg := newTestServer(t, provider)
	call := func(method, path, token string, body any) (*http.Response, []byte) {
		return request(t, server.Client(), method, server.URL+path, token, body)
	}

	resp, raw := call(http.MethodGet, "/v1/status", "", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", resp.StatusCode)
	}
	resp, raw = call(http.MethodPost, "/v1/admin/cache/purge", cfg.APIKey, map[string]string{"prefix": "profile:"})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("non-admin purge = %d %s", resp.StatusCode, raw)
	}

	// A public query fills L2; /v1/status reports it and prefix purge removes it.
	resp, raw = call(http.MethodGet, "/v1/profile/tw/21111111111", cfg.APIKey, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("profile = %d %s", resp.StatusCode, raw)
	}
	var before struct {
		CacheEntries int `json:"cacheEntries"`
		Cache        struct {
			Misses uint64 `json:"misses"`
		} `json:"cache"`
	}
	resp, raw = call(http.MethodGet, "/v1/status", cfg.APIKey, nil)
	if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &before) != nil || before.CacheEntries != 1 || before.Cache.Misses != 1 {
		t.Fatalf("status before purge = HTTP %d %s", resp.StatusCode, raw)
	}
	resp, raw = call(http.MethodPost, "/v1/admin/cache/purge", cfg.AdminKey, map[string]string{"prefix": "profile:"})
	var purged struct {
		Deleted int64 `json:"deleted"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &purged) != nil || purged.Deleted != 1 {
		t.Fatalf("purge prefix = HTTP %d %s", resp.StatusCode, raw)
	}
	resp, raw = call(http.MethodPost, "/v1/admin/cache/purge", cfg.AdminKey, map[string]string{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("purge expired = HTTP %d %s", resp.StatusCode, raw)
	}
	// Limit is parsed from the query and rejected when not a positive integer.
	resp, raw = call(http.MethodGet, "/v1/ranking/events/tw?limit=0", cfg.APIKey, nil)
	if resp.StatusCode != http.StatusBadRequest || !bytes.Contains(raw, []byte("invalid_request")) {
		t.Fatalf("ranking events limit=0 = HTTP %d %s", resp.StatusCode, raw)
	}
}

func TestPreferencesGetPutScope(t *testing.T) {
	server, cfg := newTestServer(t, &stubProvider{})
	call := func(method, path string, body any, headers http.Header) (*http.Response, []byte) {
		return request(t, server.Client(), method, server.URL+path, cfg.APIKey, body, headers)
	}
	actor := actorHeaders(testBot, "pref-u1", "", "group")
	resp, raw := call(http.MethodPut, "/v1/preferences/"+testBot+"/pref-u1", map[string]string{"defaultRegion": "KR"}, actor)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"defaultRegion":"kr"`)) {
		t.Fatalf("put preference = HTTP %d %s", resp.StatusCode, raw)
	}
	resp, raw = call(http.MethodGet, "/v1/preferences/"+testBot+"/pref-u1", nil, actor)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"defaultRegion":"kr"`)) {
		t.Fatalf("get preference = HTTP %d %s", resp.StatusCode, raw)
	}
	// The path actor must match the scoped headers.
	resp, raw = call(http.MethodGet, "/v1/preferences/"+testBot+"/other-user", nil, actor)
	assertProofRequired(t, resp, raw)
	resp, raw = call(http.MethodGet, "/v1/preferences/"+testBot+"/pref-u1", nil, nil)
	assertProofRequired(t, resp, raw)
}
