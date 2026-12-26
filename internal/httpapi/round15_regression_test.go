package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// round15StarMoeStub emulates the exact wire contract of StarMoe's Open Platform
// and moenotes-api gateway: error bodies use {"error":{"kind":...}}, profile
// business misses are HTTP 502 kind "upstream_business", and verify-owner does
// not include saveVersion/uploadedAt.
type round15StarMoeStub struct {
	profileStatus map[string]int
	profileKind   map[string]string
	archive       []byte
	starts        atomic.Int32
	polls         atomic.Int32
	verifies      atomic.Int32
	profileCalls  atomic.Int32
	downloads     atomic.Int32
	approved      atomic.Bool
}

func (s *round15StarMoeStub) handler(t *testing.T, ticket, code string) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/save-links/start":
			s.starts.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ticket": ticket, "code": code, "expiresIn": 300})
		case r.Method == http.MethodPost && r.URL.Path == "/save-links/status":
			s.polls.Add(1)
			if !s.approved.Load() {
				_, _ = w.Write([]byte(`{"state":"pending"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": "approved",
				"accounts": []map[string]string{
					{"saveServer": "intl", "accountID": "20000000001"},
					{"saveServer": "intl", "accountID": "20000000002"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/saves/verify-owner":
			s.verifies.Add(1)
			raw, _ := io.ReadAll(r.Body)
			var in map[string]string
			_ = json.Unmarshal(raw, &in)
			id := in["profileId"]
			_ = json.NewEncoder(w).Encode(map[string]any{
				"verified": true, "downloadAccountId": id, "proofVersion": "proof-" + id,
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/saves/intl/"):
			s.downloads.Add(1)
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(s.archive)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/moenotes/"):
			s.profileCalls.Add(1)
			id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			status := http.StatusOK
			if st, ok := s.profileStatus[id]; ok {
				status = st
			}
			if status != http.StatusOK {
				kind := "upstream_business"
				if k, ok := s.profileKind[id]; ok {
					kind = k
				}
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"kind": kind}})
				return
			}
			_, _ = w.Write([]byte(`{"playerProfile":{"id":"public-player"}}`))
		default:
			t.Errorf("unexpected upstream request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func TestRound15PairingStarMoeBusinessProfileMissIsPerAccount(t *testing.T) {
	ticket := strings.Repeat("A", 43)
	code := "004281"
	stub := &round15StarMoeStub{
		profileStatus: map[string]int{"20000000002": http.StatusBadGateway},
		profileKind:   map[string]string{"20000000002": "upstream_business"},
		archive:       gzipJSON(t, map[string]any{"_profileId": "20000000001", "_memberCards": []any{}}),
	}
	upSrv := httptest.NewServer(stub.handler(t, ticket, code))
	defer upSrv.Close()

	dir := t.TempDir()
	cfg := config.Config{
		DataDir: dir, DBPath: filepath.Join(dir, "cloud.db"),
		APIKey: "fixture-key", AdminKey: "admin-key",
		UpstreamMode: "openplatform", OpenPlatformBase: upSrv.URL,
		OpenPlatformAppKey: "fixture-app-key", OpenPlatformClientID: "app_fixture",
		OwnerVerifierMode: "starmoe", MaxBindingsPerRegion: 5,
		CacheTTLProfile: time.Minute, UpstreamTimeout: 5 * time.Second, UpstreamMaxConcurrency: 4,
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
	router := upstream.NewRouter("openplatform", nil, upstream.NewOpenPlatform(upSrv.URL, cfg.OpenPlatformAppKey, 5, 4, 0))
	verifier, err := service.NewSaveOwnerVerifier(cfg, router)
	if err != nil {
		t.Fatal(err)
	}
	svc := service.NewWithSaveOwnerVerifier(cfg, st, cache.New(st), box, router, verifier)
	defer svc.Close()
	srv := httptest.NewServer(New(cfg, svc).Handler())
	defer srv.Close()

	private := actorHeaders(testBot, "sender-r15", "", "private")
	resp, startRaw := request(t, srv.Client(), http.MethodPost, srv.URL+"/v1/binding-links", cfg.APIKey, map[string]any{}, private)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("start binding link status=%d body=%s", resp.StatusCode, string(startRaw))
	}
	stub.approved.Store(true)

	poll := func() (int, []byte) {
		resp, raw := request(t, srv.Client(), http.MethodPost, srv.URL+"/v1/binding-links/status", cfg.APIKey, map[string]string{"ticket": ticket}, private)
		return resp.StatusCode, raw
	}

	// Baseline: for the StarMoe-verified unpublished profile (502 upstream_business),
	// the batch must still complete with profile_not_found on only that account.
	status1, body1 := poll()
	if status1 != http.StatusOK {
		t.Fatalf("pairing batch aborted with status=%d body=%s; expected per-account profile_not_found", status1, string(body1))
	}
	var got struct {
		State   string `json:"state"`
		Results []struct {
			Region    string `json:"region"`
			ProfileID string `json:"profileId"`
			Status    string `json:"status"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body1, &got); err != nil || got.State != "completed" || len(got.Results) != 2 {
		t.Fatalf("unexpected completion JSON: err=%v body=%s", err, string(body1))
	}
	if got.Results[1].Status != "profile_not_found" || got.Results[1].ProfileID != "20000000002" {
		t.Fatalf("second account status=%+v, want profile_not_found for 20000000002", got.Results[1])
	}
	if got.Results[0].Status != "imported" && got.Results[0].Status != "bound" {
		t.Fatalf("first verified account status=%q, want imported/bound", got.Results[0].Status)
	}
	rows, err := st.ListBindings(context.Background(), testBot, "sender-r15")
	if err != nil || len(rows) != 1 || rows[0].ProfileID != "20000000001" {
		t.Fatalf("expected 1 persisted binding for valid account, got rows=%+v err=%v", rows, err)
	}

	verifiesAfterFirst := stub.verifies.Load()
	downloadsAfterFirst := stub.downloads.Load()
	status2, body2 := poll()
	if status2 != http.StatusOK || !bytes.Equal(body1, body2) {
		t.Fatalf("second poll receipt changed: status=%d body=%s", status2, string(body2))
	}
	if stub.verifies.Load() != verifiesAfterFirst || stub.downloads.Load() != downloadsAfterFirst {
		t.Fatalf("repeat poll re-verified/re-downloaded: verifies %d->%d downloads %d->%d",
			verifiesAfterFirst, stub.verifies.Load(), downloadsAfterFirst, stub.downloads.Load())
	}
	if strings.Contains(string(body1), ticket) || strings.Contains(string(body1), "proof-") {
		t.Fatal("completion receipt leaked ticket or proof token")
	}
}

func TestRound15PairingTransientProfileFailureStillAtomicAndRetryable(t *testing.T) {
	ticket := strings.Repeat("B", 43)
	code := "005192"
	stub := &round15StarMoeStub{
		profileStatus: map[string]int{"20000000002": http.StatusBadGateway},
		profileKind:   map[string]string{"20000000002": "upstream_transport"},
		archive:       gzipJSON(t, map[string]any{"_profileId": "20000000001", "_memberCards": []any{}}),
	}
	upSrv := httptest.NewServer(stub.handler(t, ticket, code))
	defer upSrv.Close()

	dir := t.TempDir()
	cfg := config.Config{
		DataDir: dir, DBPath: filepath.Join(dir, "cloud.db"),
		APIKey: "fixture-key", AdminKey: "admin-key",
		UpstreamMode: "openplatform", OpenPlatformBase: upSrv.URL,
		OpenPlatformAppKey: "fixture-app-key", OpenPlatformClientID: "app_fixture",
		OwnerVerifierMode: "starmoe", MaxBindingsPerRegion: 5,
		CacheTTLProfile: time.Minute, UpstreamTimeout: 5 * time.Second, UpstreamMaxConcurrency: 4,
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
	router := upstream.NewRouter("openplatform", nil, upstream.NewOpenPlatform(upSrv.URL, cfg.OpenPlatformAppKey, 5, 4, 0))
	verifier, err := service.NewSaveOwnerVerifier(cfg, router)
	if err != nil {
		t.Fatal(err)
	}
	svc := service.NewWithSaveOwnerVerifier(cfg, st, cache.New(st), box, router, verifier)
	defer svc.Close()
	srv := httptest.NewServer(New(cfg, svc).Handler())
	defer srv.Close()

	private := actorHeaders(testBot, "sender-r15-t", "", "private")
	resp, raw := request(t, srv.Client(), http.MethodPost, srv.URL+"/v1/binding-links", cfg.APIKey, map[string]any{}, private)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("start failed: %d %s", resp.StatusCode, string(raw))
	}
	stub.approved.Store(true)
	payload := map[string]string{"ticket": ticket}

	// Transient transport failure must fail closed without partial binding.
	resp, raw = request(t, srv.Client(), http.MethodPost, srv.URL+"/v1/binding-links/status", cfg.APIKey, payload, private)
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("transient transport error produced HTTP 200: %s", string(raw))
	}
	rows, err := st.ListBindings(context.Background(), testBot, "sender-r15-t")
	if err != nil || len(rows) != 0 {
		t.Fatalf("transient failure committed partial bindings: %+v err=%v", rows, err)
	}

	// Once transport recovers (account 2 becomes a real 502 business miss), the same ticket succeeds.
	stub.profileStatus["20000000002"] = http.StatusBadGateway
	stub.profileKind["20000000002"] = "upstream_business"
	resp, raw = request(t, srv.Client(), http.MethodPost, srv.URL+"/v1/binding-links/status", cfg.APIKey, payload, private)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"state":"completed"`)) {
		t.Fatalf("retry after transport recovery failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	rows, err = st.ListBindings(context.Background(), testBot, "sender-r15-t")
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected 1 binding after recovered retry, got %+v err=%v", rows, err)
	}
}

func TestRound15SimScopeHeadersStrictValidation(t *testing.T) {
	srv, cfg := newTestServer(t, &stubProvider{}, func(c *config.Config) {
		c.HaneokaWorkerURL = ""
	})
	goodBody := map[string]any{"region": "tw", "eventId": 1, "songId": 0, "difficulty": "expert", "goal": map[string]any{}}
	endpoint := srv.URL + "/v1/deck/simulate"

	rawPost := func(headers http.Header) (int, []byte) {
		payload, _ := json.Marshal(goodBody)
		req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
		for k, vals := range headers {
			for _, v := range vals {
				req.Header.Add(k, v)
			}
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}

	badHeaders := []http.Header{
		{"X-BDON-Platform": {"qq"}, "X-BDON-Sender": {"u1", "u2"}},
		{"X-BDON-Platform": {"qq"}, "X-BDON-Sender": {"u1,u2"}},
		{"X-BDON-Platform": {"invalid platform!!"}, "X-BDON-Sender": {"u1"}},
		{"X-BDON-Platform": {"qq"}}, // partial scope: platform without sender
		{"X-BDON-Sender": {"u1"}},   // partial scope: sender without platform
	}
	for i, h := range badHeaders {
		status, body := rawPost(h)
		if status != http.StatusForbidden || !bytes.Contains(body, []byte(`"proof_required"`)) {
			t.Fatalf("bad scope headers case %d got status=%d body=%s, want 403 proof_required", i, status, string(body))
		}
	}

	// Documented headerless API-key-only calls and valid scope headers still work.
	status, body := rawPost(nil)
	if status != http.StatusAccepted {
		t.Fatalf("headerless valid sim request got status=%d body=%s, want 202", status, string(body))
	}
	valid := actorHeaders("qq", "sim-user-a", "tw", "private")
	status, body = rawPost(valid)
	if status != http.StatusAccepted {
		t.Fatalf("valid scoped sim request got status=%d body=%s, want 202", status, string(body))
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
		t.Fatalf("invalid created sim job: %v %s", err, string(body))
	}
	jobURL := srv.URL + "/v1/deck/simulate/" + url.PathEscape(created.ID)
	resp, raw := request(t, srv.Client(), http.MethodGet, jobURL, cfg.APIKey, nil, actorHeaders("qq", "sim-user-a", "tw", "private"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner sim lookup status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, _ = request(t, srv.Client(), http.MethodGet, jobURL, cfg.APIKey, nil, actorHeaders("qq", "sim-user-b", "tw", "private"))
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("other-sender sim lookup status=%d, want 404", resp.StatusCode)
	}
}
