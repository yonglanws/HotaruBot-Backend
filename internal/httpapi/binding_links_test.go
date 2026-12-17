package httpapi

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strconv"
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

func TestBindingLinkStartCooldownPreservesPendingTicket(t *testing.T) {
	ticket1 := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	ticket2 := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	ticket3 := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))
	var starts, polls atomic.Int32
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			t.Error("missing application credential")
		}
		switch r.URL.Path {
		case "/save-links/start":
			ticket := ticket1
			switch starts.Add(1) {
			case 2:
				ticket = ticket2
			case 3:
				ticket = ticket3
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ticket": ticket, "code": "000123", "expiresIn": 300})
		case "/save-links/status":
			polls.Add(1)
			_, _ = w.Write([]byte(`{"state":"pending"}`))
		default:
			t.Errorf("unexpected API call %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer platform.Close()
	dir := t.TempDir()
	cfg := config.Config{
		APIKey: "fixture", DataDir: dir, DBPath: filepath.Join(dir, "cloud.db"),
		OpenPlatformBase: platform.URL, OpenPlatformAppKey: "fixture", OpenPlatformClientID: "app_fixture",
		OwnerVerifierMode: "starmoe", BindingLinkCooldown: 30 * time.Second, CacheTTLProfile: time.Minute,
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, err := secret.New("", filepath.Join(dir, "save.key"))
	if err != nil {
		t.Fatal(err)
	}
	router := upstream.NewRouter("openplatform", nil, upstream.NewOpenPlatform(platform.URL, cfg.OpenPlatformAppKey, 5, 4, 0))
	verifier, err := service.NewSaveOwnerVerifier(cfg, router)
	if err != nil {
		t.Fatal(err)
	}
	svc := service.NewWithSaveOwnerVerifier(cfg, st, cache.New(st), box, router, verifier)
	defer svc.Close()
	srv := httptest.NewServer(New(cfg, svc).Handler())
	defer srv.Close()
	private := actorHeaders(testBot, "sender", "", "private")
	start := func(h http.Header) (*http.Response, []byte) {
		return request(t, srv.Client(), "POST", srv.URL+"/v1/binding-links", cfg.APIKey, map[string]string{}, h)
	}
	resp, raw := start(private)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(ticket1)) || starts.Load() != 1 {
		t.Fatalf("first start: HTTP %d %s starts=%d", resp.StatusCode, raw, starts.Load())
	}
	resp, raw = start(private)
	if resp.StatusCode != http.StatusTooManyRequests || !bytes.Contains(raw, []byte("binding_link_rate_limited")) || bytes.Contains(raw, []byte(ticket1)) {
		t.Fatalf("cooldown response: HTTP %d %s", resp.StatusCode, raw)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("cooldown response must not be cached")
	}
	retryAfter, err := strconv.Atoi(resp.Header.Get("Retry-After"))
	if err != nil || retryAfter < 1 || retryAfter > 30 {
		t.Fatalf("Retry-After=%q err=%v", resp.Header.Get("Retry-After"), err)
	}
	if starts.Load() != 1 {
		t.Fatalf("rejected start reached upstream: starts=%d", starts.Load())
	}
	resp, raw = request(t, srv.Client(), "POST", srv.URL+"/v1/binding-links/status", cfg.APIKey,
		map[string]string{"ticket": ticket1}, private)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"pending"`)) || polls.Load() != 1 {
		t.Fatalf("rejected start replaced pending ticket: HTTP %d %s polls=%d", resp.StatusCode, raw, polls.Load())
	}
	// Simulate the cooldown elapsing, then a new start is allowed and replaces the ticket.
	if _, err := st.DB().ExecContext(t.Context(),
		`UPDATE binding_links SET started_at=started_at-60 WHERE platform=? AND platform_user_id=?`,
		testBot, "sender"); err != nil {
		t.Fatal(err)
	}
	resp, raw = start(private)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(ticket2)) || starts.Load() != 2 {
		t.Fatalf("post-cooldown start: HTTP %d %s starts=%d", resp.StatusCode, raw, starts.Load())
	}
	other := actorHeaders(testBot, "other-sender", "", "private")
	resp, raw = start(other)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(ticket3)) || starts.Load() != 3 {
		t.Fatalf("other sender was rate limited: HTTP %d %s starts=%d", resp.StatusCode, raw, starts.Load())
	}
}

func archiveDigest(t *testing.T, archive []byte) string {
	t.Helper()
	reader, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func TestBindingLinksPrivateOnly(t *testing.T) {
	srv, cfg := newTestServer(t, &stubProvider{})
	for _, path := range []string{"/v1/binding-links", "/v1/binding-links/status"} {
		for _, h := range []http.Header{nil, actorHeaders(testBot, "sender", "", "group"), actorHeaders(testBot, "sender", "jp", "private"), actorHeaders(testBot, "sender", "", "public")} {
			resp, body := request(t, srv.Client(), "POST", srv.URL+path, cfg.APIKey, map[string]string{}, h)
			assertProofRequired(t, resp, body)
		}
	}
	private := actorHeaders(testBot, "sender", "", "private")
	resp, body := request(t, srv.Client(), "POST", srv.URL+"/v1/binding-links", cfg.APIKey, map[string]string{}, private)
	if resp.StatusCode != 503 || !bytes.Contains(body, []byte("binding_links_disabled")) {
		t.Errorf("unconfigured pairing returned %d", resp.StatusCode)
	}
}

func TestBindingLinksFromPrivateInviteThroughImport(t *testing.T) {
	ticket := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	var starts, polls, downloads, verifies atomic.Int32
	var approved, revoked atomic.Bool
	var pseudonym atomic.Value
	archive := gzipJSON(t, map[string]any{"_profileId": "20000000001", "_memberCards": []any{}})
	version := archiveDigest(t, archive)
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			t.Error("missing application credential")
		}
		var input map[string]string
		if r.Method == "POST" {
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input["clientID"] != "app_fixture" || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(input["subject"]) || input["sender"] != "" || input["platform"] != "" {
				t.Error("unexpected pairing payload")
				w.WriteHeader(400)
				return
			}
			if r.URL.Path == "/save-links/start" {
				pseudonym.Store(input["subject"])
			} else if pseudonym.Load() != input["subject"] {
				t.Error("actor subject changed")
			}
		}
		switch r.URL.Path {
		case "/save-links/start":
			starts.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ticket": ticket, "code": "000123", "expiresIn": 300})
		case "/save-links/status":
			polls.Add(1)
			if input["ticket"] != ticket {
				t.Error("wrong ticket")
			}
			if !approved.Load() {
				_, _ = w.Write([]byte(`{"state":"pending"}`))
				return
			}
			_, _ = w.Write([]byte(`{"state":"approved","accounts":[{"saveServer":"intl","accountID":"20000000001"},{"saveServer":"jp","accountID":"77"},{"saveServer":"intl","accountID":"20000000002"},{"saveServer":"intl","accountID":"30000000001"},{"saveServer":"intl","accountID":"40000000001"}]}`))
		case "/saves/verify-owner":
			verifies.Add(1)
			id := input["profileId"]
			if revoked.Load() || id == "77" {
				w.WriteHeader(403)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"verified": true, "downloadAccountId": id, "proofVersion": "v1",
				"saveVersion": version, "uploadedAt": 1800000000000,
			})
		case "/saves/intl/20000000001":
			downloads.Add(1)
			_, _ = w.Write(archive)
		case "/saves/intl/30000000001":
			w.WriteHeader(404)
		default:
			if strings.HasPrefix(r.URL.Path, "/moenotes/") {
				if strings.Contains(r.URL.Path, "/profile/40000000001") {
					w.WriteHeader(404)
					return
				}
				_, _ = w.Write([]byte(`{"playerProfile":{"id":"public-player"}}`))
				return
			}
			t.Error("unexpected API call " + r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer platform.Close()
	cfg := config.Config{APIKey: "fixture", OpenPlatformBase: platform.URL, OpenPlatformAppKey: "fixture", OpenPlatformClientID: "app_fixture", OwnerVerifierMode: "starmoe", MaxBindingsPerRegion: 1, CacheTTLProfile: time.Minute}
	st, err := store.Open(filepath.Join(t.TempDir(), "cloud.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, err := secret.New("", filepath.Join(t.TempDir(), "save.key"))
	if err != nil {
		t.Fatal(err)
	}
	router := upstream.NewRouter("openplatform", nil, upstream.NewOpenPlatform(platform.URL, cfg.OpenPlatformAppKey, 5, 4, 0))
	verifier, err := service.NewSaveOwnerVerifier(cfg, router)
	if err != nil {
		t.Fatal(err)
	}
	svc := service.NewWithSaveOwnerVerifier(cfg, st, cache.New(st), box, router, verifier)
	defer svc.Close()
	srv := httptest.NewServer(New(cfg, svc).Handler())
	defer srv.Close()
	private := actorHeaders(testBot, "sender", "", "private")
	call := func(path string, h http.Header, body map[string]string, want int) []byte {
		resp, raw := request(t, srv.Client(), "POST", srv.URL+"/v1/binding-links"+path, cfg.APIKey, body, h)
		if resp.StatusCode != want || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("pairing %s: status=%d expected %d, no-store=%t", path, resp.StatusCode, want, resp.Header.Get("Cache-Control") == "no-store")
		}
		return raw
	}
	call("", private, map[string]string{"sender": "another"}, 400)
	var start struct {
		Invite, Code, Ticket string
		ExpiresIn            int
	}
	if err := json.Unmarshal(call("", private, map[string]string{}, 200), &start); err != nil || start.Ticket != ticket || start.Code != "000123" || start.Invite != "https://bdon.moe/account?invite=app_fixture#bind="+ticket || start.ExpiresIn != 300 || starts.Load() != 1 {
		t.Fatal("invalid private invite")
	}
	status := map[string]string{"ticket": ticket}
	call("/status", private, map[string]string{"ticket": "bad"}, 400)
	for _, actor := range []http.Header{actorHeaders(otherBot, "sender", "", "private"), actorHeaders(testBot, "other", "", "private")} {
		if !bytes.Contains(call("/status", actor, status, 200), []byte(`"expired"`)) {
			t.Fatal("other actor saw an active ticket")
		}
	}
	if polls.Load() != 0 {
		t.Fatal("wrong actors reached the upstream")
	}
	if !bytes.Contains(call("/status", private, status, 200), []byte(`"pending"`)) {
		t.Fatal("pending status missing")
	}
	approved.Store(true)
	result := call("/status", private, status, 200)
	var got struct {
		State   string
		Results []struct {
			Region, ProfileID, Status string
			SlotOrder                 int
			IsPrimary                 bool
		}
	}
	if err := json.Unmarshal(result, &got); err != nil || got.State != "completed" || len(got.Results) != 5 {
		t.Fatal("invalid completion")
	}
	for i, want := range []string{"imported", "denied", "limit", "bound", "profile_not_found"} {
		if got.Results[i].Status != want {
			t.Errorf("account %d: got %s, want %s", i, got.Results[i].Status, want)
		}
	}
	if got.Results[0].Region != "tw" || got.Results[0].SlotOrder != 1 || !got.Results[0].IsPrimary || got.Results[1].Region != "jp" || got.Results[3].Region != "en" || got.Results[4].Region != "kr" {
		t.Error("wrong account region or primary")
	}
	if got.Results[4].ProfileID != "40000000001" || got.Results[4].SlotOrder != 0 || got.Results[4].IsPrimary {
		t.Error("profile_not_found result should identify the verified target without a binding slot")
	}
	if bytes.Contains(result, []byte(ticket)) || bytes.Contains(result, []byte("_memberCards")) || bytes.Contains(result, []byte("proofVersion")) {
		t.Fatal("private payload in completion")
	}
	// One verify-owner call per selected account; importing the verified save
	// must reuse that fresh grant instead of calling verify-owner again.
	if verifies.Load() != 5 {
		t.Fatalf("verify-owner calls = %d, want 5 (one per selected account)", verifies.Load())
	}
	if !bytes.Equal(result, call("/status", private, status, 200)) || polls.Load() != 2 || downloads.Load() != 1 {
		t.Fatal("repeated poll changed results or reimported")
	}
	if n, _ := st.CountBindings(t.Context()); n != 2 {
		t.Error("unexpected binding count", n)
	}
	if n, _ := st.CountSaveImports(t.Context()); n != 1 {
		t.Error("unexpected import count", n)
	}
	var sourceVersion string
	if err := st.DB().QueryRowContext(t.Context(), `SELECT source_version FROM save_imports WHERE binding_id=1`).Scan(&sourceVersion); err != nil || sourceVersion != version {
		t.Errorf("stored source version=%q want=%q err=%v", sourceVersion, version, err)
	}
	revoked.Store(true)
	tw := actorHeaders(testBot, "sender", "tw", "private")
	resp, raw := request(t, srv.Client(), "GET", srv.URL+"/v1/bindings/1/save-access", cfg.APIKey, nil, tw)
	assertProofRequired(t, resp, raw)
	resp, _ = request(t, srv.Client(), "DELETE", srv.URL+"/v1/bindings/1", cfg.APIKey, nil, tw)
	if resp.StatusCode != 200 || !bytes.Contains(call("/status", private, status, 200), []byte(`"expired"`)) {
		t.Error("unbind must invalidate the receipt")
	}
}
