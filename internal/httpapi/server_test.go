package httpapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/secret"
	"hotarubot-backend/ournotes-cloud/internal/service"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

type stubProvider struct {
	profile  []byte
	save     []byte
	saveHits atomic.Int32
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
func (s *stubProvider) MusicRanking(context.Context, string, int64) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (s *stubProvider) ChallengeRanking(context.Context, string, int64) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (s *stubProvider) ChallengeTotalRanking(context.Context, string, int64) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (s *stubProvider) ArenaRanking(context.Context, string, int64, int64, int64, *int64) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (s *stubProvider) EventDeck(context.Context, string, int64, string) (json.RawMessage, error) {
	return json.RawMessage(`{"deck":{}}`), nil
}
func (s *stubProvider) ArenaDeckTrend(context.Context, string, int64, int64) (json.RawMessage, error) {
	return json.RawMessage(`{"trend":[]}`), nil
}
func (s *stubProvider) Circle(context.Context, string, string) (json.RawMessage, error) {
	return json.RawMessage(`{"circle":{}}`), nil
}
func (s *stubProvider) CircleSearch(context.Context, string, string) (json.RawMessage, error) {
	return json.RawMessage(`{"circles":[]}`), nil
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
	s.saveHits.Add(1)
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
	return newTestServerWithVerifier(t, provider, nil, mutate...)
}

func newTestServerWithVerifier(t *testing.T, provider *stubProvider, verifier service.SaveOwnerVerifier, mutate ...func(*config.Config)) (*httptest.Server, config.Config) {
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
	svc := service.NewWithSaveOwnerVerifier(cfg, st, cache.New(st), box, provider, verifier)
	t.Cleanup(svc.Close)
	server := httptest.NewServer(New(cfg, svc).Handler())
	t.Cleanup(server.Close)
	return server, cfg
}

func request(t *testing.T, client *http.Client, method, url, token string, body any, headers ...http.Header) (*http.Response, []byte) {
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
	for _, values := range headers {
		for name, entries := range values {
			for _, entry := range entries {
				req.Header.Add(name, entry)
			}
		}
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
	if data["invite"] != "https://bdon.moe/account?invite=app_test" {
		t.Fatalf("unexpected invite: %s", body)
	}
}

func TestRawContextErrorsUseFixedResponses(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{context.DeadlineExceeded, 504, "request_timeout"},
		{context.Canceled, 499, "request_canceled"},
	} {
		w := httptest.NewRecorder()
		writeError(w, httptest.NewRequest("GET", "/v1/status", nil), tc.err)
		var body errorBody
		if err := json.NewDecoder(w.Body).Decode(&body); err != nil || w.Code != tc.status || body.Error.Code != tc.code {
			t.Errorf("got HTTP %d %+v, want %d %s", w.Code, body.Error, tc.status, tc.code)
		}
	}
}

func TestPrivateBindingErrorsHideUpstreamMessage(t *testing.T) {
	for _, path := range []string{"/v1/binding-links", "/v1/bindings/1/save-access", "/v1/saves/import", "/v1/inventory/1", "/v1/deck/jobs"} {
		w := httptest.NewRecorder()
		writeError(w, httptest.NewRequest(http.MethodPost, path, nil), &upstream.Error{
			Status: http.StatusBadGateway, Code: "upstream_failure",
			Message: "do-not-leak upstream diagnostic", Upstream: "gateway",
		})
		body := w.Body.Bytes()
		if w.Code != http.StatusBadGateway || !bytes.Contains(body, []byte("upstream_failure")) ||
			bytes.Contains(body, []byte("do-not-leak")) {
			t.Errorf("%s: HTTP %d body=%s", path, w.Code, body)
		}
	}
}

func TestAPIKeyRequired(t *testing.T) {
	server, _ := newTestServer(t, &stubProvider{})
	resp, _ := request(t, server.Client(), http.MethodGet, server.URL+"/v1/status", "", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}
}

const testBot = "bot:0123456789abcdef0123456789ab"
const otherBot = "bot:0123456789abcdef0123456789ac"

type testSaveVerifier func(context.Context, model.SaveOwnerSubject) (model.SaveOwnerGrant, error)

func (f testSaveVerifier) VerifySaveOwner(ctx context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
	return f(ctx, subject)
}

func fixedSaveGrant(subject model.SaveOwnerSubject, account string) service.SaveOwnerVerifier {
	return testSaveVerifier(func(_ context.Context, got model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		if got != subject {
			return model.SaveOwnerGrant{}, service.ErrProofRequired
		}
		return model.SaveOwnerGrant{Subject: subject, DownloadAccountID: account, ProofVersion: "fixture-1"}, nil
	})
}

func TestSaveAccessAndJobRequireTheCurrentProofAndSnapshot(t *testing.T) {
	const profileID = "20000000001"
	subject := model.SaveOwnerSubject{AppID: "app_test", Platform: testBot, Sender: "sender", Region: "tw", ProfileID: profileID}
	var revision atomic.Pointer[string]
	initial, next := "fixture-1", "fixture-2"
	revision.Store(&initial)
	verifier := testSaveVerifier(func(_ context.Context, got model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		version := revision.Load()
		if got != subject || version == nil {
			return model.SaveOwnerGrant{}, service.ErrProofRequired
		}
		return model.SaveOwnerGrant{Subject: subject, DownloadAccountID: "55", ProofVersion: *version}, nil
	})
	provider := &stubProvider{
		profile: []byte(`{"playerProfile":{"id":"public-player"}}`),
		save:    gzipJSON(t, map[string]any{"_player": map[string]any{"_profileId": 55, "_characters": []any{}}}),
	}
	server, cfg := newTestServerWithVerifier(t, provider, verifier)
	actor := actorHeaders(testBot, "sender", "tw", "private")
	call := func(method, path string, body any, headers http.Header) (*http.Response, []byte) {
		return request(t, server.Client(), method, server.URL+path, cfg.APIKey, body, headers)
	}
	resp, raw := call("POST", "/v1/bindings", map[string]string{
		"platform": testBot, "platformUserId": "sender", "region": "tw", "profileId": profileID,
	}, actor)
	var binding struct{ ID int64 }
	if err := json.Unmarshal(raw, &binding); err != nil || resp.StatusCode != 201 {
		t.Fatalf("could not bind public metadata: HTTP %d", resp.StatusCode)
	}
	accessPath := fmt.Sprintf("/v1/bindings/%d/save-access", binding.ID)
	inventoryPath := fmt.Sprintf("/v1/inventory/%d", binding.ID)
	progressPath := fmt.Sprintf("/v1/saves/progression/%d", binding.ID)
	checkAccess := func(version int64, proof string) {
		t.Helper()
		resp, raw := call("GET", accessPath, nil, actor)
		var got model.SaveAccess
		want := model.SaveAccess{BindingID: binding.ID, Region: "tw", ProfileID: profileID,
			SaveRevision: model.SaveRevision{Generation: 1, SnapshotVersion: version, ProofVersion: proof}}
		if err := json.Unmarshal(raw, &got); err != nil || resp.StatusCode != 200 || got != want || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("wrong access metadata: HTTP %d %s", resp.StatusCode, raw)
		}
	}
	checkAccess(0, initial)
	group := actorHeaders(testBot, "sender", "tw", "group")
	resp, raw = call("GET", accessPath, nil, group)
	var groupAccess model.SaveAccess
	if err := json.Unmarshal(raw, &groupAccess); err != nil || resp.StatusCode != 200 ||
		groupAccess.BindingID != binding.ID || groupAccess.Region != "tw" || groupAccess.ProfileID != profileID ||
		groupAccess.Generation != 1 || groupAccess.SnapshotVersion != 0 || groupAccess.ProofVersion != initial {
		t.Fatalf("group save-access metadata rejected: HTTP %d %s", resp.StatusCode, raw)
	}
	for _, deny := range []http.Header{
		actorHeaders(otherBot, "sender", "tw", "private"), actorHeaders(testBot, "other", "tw", "private"),
		actorHeaders(testBot, "sender", "jp", "private"), actorHeaders(testBot, "sender", "", "private"),
		actorHeaders(testBot, "sender", "tw", "public"), nil,
	} {
		resp, raw = call("GET", accessPath, nil, deny)
		assertProofRequired(t, resp, raw)
	}
	duplicate := actor.Clone()
	duplicate.Add("X-BDON-Sender", "sender")
	resp, raw = call("GET", accessPath, nil, duplicate)
	assertProofRequired(t, resp, raw)

	checkStamped := func(resp *http.Response, raw []byte, status int, version int64, proof string, deck bool) {
		t.Helper()
		var got model.SaveAccess
		if err := json.Unmarshal(raw, &got); err != nil || resp.StatusCode != status || got.BindingID != binding.ID || got.Region != "tw" ||
			got.Generation != 1 || got.SnapshotVersion != version || got.ProofVersion != proof || !deck && got.ProfileID != profileID {
			t.Fatalf("missing payload stamps: HTTP %d %s", resp.StatusCode, raw)
		}
	}
	post := map[string]any{"bindingId": binding.ID}
	resp, raw = call("POST", "/v1/saves/import", post, actor)
	checkStamped(resp, raw, 200, 1, initial, false)
	for _, path := range []string{inventoryPath, progressPath} {
		resp, raw = call("GET", path, nil, actor)
		checkStamped(resp, raw, 200, 1, initial, false)
	}
	resp, raw = call("POST", "/v1/deck/jobs", post, actor)
	checkStamped(resp, raw, 202, 1, initial, true)
	var job model.DeckJob
	if err := json.Unmarshal(raw, &job); err != nil || job.Status != "unavailable" || job.ID == "" {
		t.Fatalf("unexpected deck job: HTTP %d %s", resp.StatusCode, raw)
	}
	jobPath := "/v1/deck/jobs/" + job.ID
	noRegion := actorHeaders(testBot, "sender", "", "private")
	resp, raw = call("GET", jobPath, nil, noRegion)
	checkStamped(resp, raw, 200, 1, initial, true)
	for _, deny := range []http.Header{
		actorHeaders(testBot, "sender", "jp", "private"), actorHeaders(otherBot, "sender", "", "private"),
		actorHeaders(testBot, "other", "", "private"), actorHeaders(testBot, "sender", "tw", "public"), nil,
	} {
		resp, raw = call("GET", jobPath, nil, deny)
		assertProofRequired(t, resp, raw)
	}
	// Group scope may create and read the sender's own deck job, but cannot
	// import or read private save summaries.
	resp, raw = call("POST", "/v1/deck/jobs", post, group)
	checkStamped(resp, raw, 202, 1, initial, true)
	var groupJob model.DeckJob
	if err := json.Unmarshal(raw, &groupJob); err != nil || groupJob.Status != "unavailable" || groupJob.ID == "" {
		t.Fatalf("unexpected group deck job: HTTP %d %s", resp.StatusCode, raw)
	}
	resp, raw = call("GET", "/v1/deck/jobs/"+groupJob.ID, nil, actorHeaders(testBot, "sender", "", "group"))
	checkStamped(resp, raw, 200, 1, initial, true)
	resp, raw = call("POST", "/v1/saves/import", post, group)
	assertProofRequired(t, resp, raw)
	resp, raw = call("GET", inventoryPath, nil, group)
	assertProofRequired(t, resp, raw)
	resp, raw = call("GET", progressPath, nil, group)
	checkStamped(resp, raw, 200, 1, initial, false)
	resp, raw = call("GET", progressPath+"?refresh=1", nil, actor)
	checkStamped(resp, raw, 200, 2, initial, false)
	resp, raw = call("GET", jobPath, nil, noRegion)
	assertProofRequired(t, resp, raw)

	revision.Store(nil)
	resp, raw = call("GET", accessPath, nil, actor)
	assertProofRequired(t, resp, raw)
	revision.Store(&next)
	checkAccess(0, next)
	resp, raw = call("GET", inventoryPath, nil, actor)
	if resp.StatusCode != 404 || !bytes.Contains(raw, []byte(`"not_found"`)) {
		t.Fatalf("new proof reused the previous proof's snapshot: HTTP %d %s", resp.StatusCode, raw)
	}
	resp, raw = call("POST", "/v1/saves/import", post, actor)
	checkStamped(resp, raw, 200, 3, next, false)
	checkAccess(3, next)
}

func actorHeaders(platform, sender, region, audience string) http.Header {
	h := make(http.Header)
	for name, value := range map[string]string{
		"X-BDON-Platform": platform, "X-BDON-Sender": sender,
		"X-BDON-Region": region, "X-BDON-Audience": audience,
	} {
		if value != "" {
			h.Set(name, value)
		}
	}
	return h
}

func assertProofRequired(t *testing.T, resp *http.Response, body []byte) {
	t.Helper()
	var envelope errorBody
	if err := json.Unmarshal(body, &envelope); err != nil || resp.StatusCode != http.StatusForbidden || envelope.Error.Code != "proof_required" {
		t.Fatalf("wanted uniform proof denial, got HTTP %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("proof response must not be cached")
	}
}

func TestPrivateRoutesFailClosedWithoutVerifier(t *testing.T) {
	provider := &stubProvider{
		profile: []byte(`{"playerProfile":{"id":"public-player"}}`),
		save:    gzipJSON(t, map[string]any{"_player": map[string]any{"_profileId": 55, "_memberCards": []any{}}}),
	}
	server, cfg := newTestServer(t, provider)
	actor := actorHeaders(testBot, "sender", "tw", "private")
	resp, raw := request(t, server.Client(), http.MethodPost, server.URL+"/v1/bindings", cfg.APIKey,
		map[string]string{"platform": testBot, "platformUserId": "sender", "region": "tw", "profileId": "20000000001"}, actor)
	var binding struct{ ID int64 }
	if err := json.Unmarshal(raw, &binding); err != nil || resp.StatusCode != 201 || binding.ID <= 0 {
		t.Fatalf("public metadata was blocked: HTTP %d %s", resp.StatusCode, raw)
	}
	var denied []byte
	for _, id := range []int64{binding.ID, 999} {
		for _, tc := range []struct {
			method string
			path   string
			body   any
		}{
			{"GET", fmt.Sprintf("/v1/bindings/%d/save-access", id), nil},
			{"GET", fmt.Sprintf("/v1/inventory/%d", id), nil},
			{"GET", fmt.Sprintf("/v1/saves/progression/%d?autoImport=1&refresh=1", id), nil},
			{"POST", "/v1/saves/import", map[string]any{"bindingId": id}},
			{"POST", "/v1/deck/jobs", map[string]any{"bindingId": id, "eventId": 42}},
			{"GET", "/v1/deck/jobs/nonexistent", nil},
		} {
			for _, headers := range []http.Header{actor, nil, actorHeaders(testBot, "sender", "tw", "group")} {
				resp, raw = request(t, server.Client(), tc.method, server.URL+tc.path, cfg.APIKey, tc.body, headers)
				assertProofRequired(t, resp, raw)
				if denied != nil && !bytes.Equal(raw, denied) {
					t.Fatal("private denial depends on record or scope")
				}
				denied = raw
			}
		}
	}
	resp, _ = request(t, server.Client(), http.MethodGet, server.URL+"/v1/profile/tw/20000000001", cfg.APIKey, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("public profile was blocked: HTTP %d", resp.StatusCode)
	}
	if provider.saveHits.Load() != 0 {
		t.Fatalf("unauthorized request downloaded a save")
	}
}

func TestBindingMetadataRespectsActorAndExplicitRegion(t *testing.T) {
	server, cfg := newTestServer(t, &stubProvider{profile: []byte(`{"playerProfile":{"id":"public-player"}}`)})
	call := func(method, path string, body any, headers http.Header) (*http.Response, []byte) {
		return request(t, server.Client(), method, server.URL+path, cfg.APIKey, body, headers)
	}
	body := func(platform, sender, region, profile string) map[string]string {
		return map[string]string{"platform": platform, "platformUserId": sender, "region": region, "profileId": profile}
	}
	tw := actorHeaders(testBot, "sender", "tw", "group") // Group may see public binding metadata only.
	jp := actorHeaders(testBot, "sender", "jp", "private")
	for _, wrong := range []map[string]string{
		body(otherBot, "sender", "tw", "20000000001"), body(testBot, "someone-else", "tw", "20000000001"),
		body(testBot, "sender", "jp", "99"),
	} {
		resp, raw := call("POST", "/v1/bindings", wrong, tw)
		assertProofRequired(t, resp, raw)
	}
	resp, raw := call("POST", "/v1/bindings", body(testBot, "sender", "tw", "20000000001"), nil)
	assertProofRequired(t, resp, raw)
	partial := actorHeaders("", "sender", "tw", "")
	resp, raw = call("POST", "/v1/bindings", body("qq", "sender", "tw", "20000000001"), partial)
	assertProofRequired(t, resp, raw)

	resp, raw = call("POST", "/v1/bindings", body(testBot, "sender", "tw", "20000000001"), tw)
	var binding struct{ ID int64 }
	if err := json.Unmarshal(raw, &binding); err != nil || resp.StatusCode != 201 || binding.ID <= 0 {
		t.Fatalf("scoped metadata rejected: HTTP %d %s", resp.StatusCode, raw)
	}
	resp, raw = call("POST", "/v1/bindings", body(testBot, "sender", "jp", "99"), jp)
	if resp.StatusCode != 201 {
		t.Fatalf("independent region binding rejected: HTTP %d %s", resp.StatusCode, raw)
	}
	resp, raw = call("GET", "/v1/bindings/"+testBot+"/sender", nil, tw)
	var list struct{ Bindings []struct{ ID int64 } }
	if err := json.Unmarshal(raw, &list); err != nil || resp.StatusCode != 200 || len(list.Bindings) != 1 || list.Bindings[0].ID != binding.ID {
		t.Fatalf("unexpected scoped list: HTTP %d %s", resp.StatusCode, raw)
	}
	resp, raw = call("GET", "/v1/bindings/"+testBot+"/sender", nil, nil)
	assertProofRequired(t, resp, raw)
	resp, raw = call("GET", "/v1/bindings/"+testBot+"/someone-else", nil, tw)
	assertProofRequired(t, resp, raw)
	path := fmt.Sprintf("/v1/bindings/%d", binding.ID)
	for _, wrong := range []http.Header{jp, actorHeaders(otherBot, "sender", "tw", "private"), actorHeaders(testBot, "sender", "", "private")} {
		resp, raw = call("DELETE", path, nil, wrong)
		assertProofRequired(t, resp, raw)
	}
	resp, raw = call("DELETE", path, nil, nil)
	assertProofRequired(t, resp, raw)
	resp, raw = call("DELETE", path, nil, tw)
	if resp.StatusCode != 200 || !bytes.Contains(raw, []byte(`"deleted":true`)) {
		t.Fatalf("exact scoped delete rejected: HTTP %d %s", resp.StatusCode, raw)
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
	assertProofRequired(t, resp, body)
	resp, body = request(t, client, http.MethodGet, server.URL+"/v1/preferences/qq/user-1", "test-key", nil)
	assertProofRequired(t, resp, body)

	scopedUser := actorHeaders(testBot, "user-1", "tw", "group")
	resp, body = request(t, client, http.MethodPost, server.URL+"/v1/bindings", "test-key", map[string]any{
		"platform": testBot, "platformUserId": "user-1", "region": "tw", "profileId": "21111111111",
	}, scopedUser)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("binding status=%d body=%s", resp.StatusCode, body)
	}
	var binding struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(body, &binding); err != nil {
		t.Fatal(err)
	}

	resp, body = request(t, client, http.MethodPost, server.URL+"/v1/saves/import", "test-key", map[string]any{"bindingId": binding.ID}, scopedUser)
	assertProofRequired(t, resp, body)
	resp, body = request(t, client, http.MethodGet, server.URL+"/v1/bindings/"+testBot+"/user-1", "test-key", nil, scopedUser)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"playerId":"player-1"`)) {
		t.Fatalf("scoped metadata lookup status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = request(t, client, http.MethodDelete, server.URL+"/v1/bindings/"+strconv.FormatInt(binding.ID, 10), "test-key", nil, scopedUser)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"deleted":true`)) {
		t.Fatalf("scoped metadata delete status=%d body=%s", resp.StatusCode, body)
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

func TestJSONNullAndNonObjectRequestsRejected(t *testing.T) {
	server, cfg := newTestServer(t, &stubProvider{})
	actor := actorHeaders(testBot, "user-1", "tw", "private")
	rawCall := func(method, path, body string, headers http.Header, token string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		for name, values := range headers {
			for _, value := range values {
				req.Header.Add(name, value)
			}
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return resp, raw
	}
	checkBad := func(label, method, path, body string, headers http.Header, token string) {
		t.Helper()
		resp, raw := rawCall(method, path, body, headers, token)
		if resp.StatusCode != http.StatusBadRequest || !bytes.Contains(raw, []byte("invalid_body")) {
			t.Fatalf("%s: HTTP %d %s, want 400 invalid_body", label, resp.StatusCode, raw)
		}
	}
	for _, body := range []string{"null", "[]", `"text"`, `{"defaultRegion":null}`} {
		checkBad("preference "+body, http.MethodPut, "/v1/preferences/"+testBot+"/user-1", body, actor, cfg.APIKey)
	}
	checkBad("purge null", http.MethodPost, "/v1/admin/cache/purge", "null", nil, cfg.AdminKey)
	checkBad("purge prefix null", http.MethodPost, "/v1/admin/cache/purge", `{"prefix":null}`, nil, cfg.AdminKey)
	checkBad("import null", http.MethodPost, "/v1/saves/import", "null", actor, cfg.APIKey)
	checkBad("import bindingId null", http.MethodPost, "/v1/saves/import", `{"bindingId":null}`, actor, cfg.APIKey)
	checkBad("deck null", http.MethodPost, "/v1/deck/jobs", "null", actor, cfg.APIKey)
	checkBad("deck goal null", http.MethodPost, "/v1/deck/jobs", `{"bindingId":1,"goal":null}`, actor, cfg.APIKey)

	resp, raw := request(t, server.Client(), http.MethodGet, server.URL+"/v1/preferences/"+testBot+"/user-1", cfg.APIKey, nil, actor)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"defaultRegion":""`)) {
		t.Fatalf("preference changed by rejected null body: HTTP %d %s", resp.StatusCode, raw)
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
	subject := model.SaveOwnerSubject{AppID: "app_test", Platform: testBot, Sender: "u1", Region: "tw", ProfileID: "21111111111"}
	actor := actorHeaders(subject.Platform, subject.Sender, subject.Region, "private")
	server, _ := newTestServerWithVerifier(t, provider, fixedSaveGrant(subject, "21111111111"))

	resp, body := request(t, server.Client(), http.MethodGet, server.URL+"/v1/profiles/tw?accountIds=21111111111", "test-key", nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("players")) {
		t.Fatalf("profiles status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = request(t, server.Client(), http.MethodGet, server.URL+"/v1/player/tw/player-1/favorites", "test-key", nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("totalFavorite")) {
		t.Fatalf("favorites status=%d body=%s", resp.StatusCode, body)
	}

	resp, body = request(t, server.Client(), http.MethodPost, server.URL+"/v1/bindings", "test-key", map[string]any{
		"platform":       subject.Platform,
		"platformUserId": subject.Sender,
		"region":         subject.Region,
		"profileId":      subject.ProfileID,
	}, actor)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create binding status=%d body=%s", resp.StatusCode, body)
	}
	var binding struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(body, &binding); err != nil {
		t.Fatal(err)
	}
	resp, body = request(t, server.Client(), http.MethodGet, server.URL+"/v1/saves/progression/"+strconv.FormatInt(binding.ID, 10)+"?autoImport=1", "test-key", nil, actor)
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

func TestMultiAccountBindingsPrimarySwitchPromotionAndPreferences(t *testing.T) {
	server, cfg := newTestServer(t, &stubProvider{profile: []byte(`{"playerProfile":{"id":"public-player","name":"Tester"}}`)}, func(c *config.Config) {
		c.MaxBindingsPerRegion = 2
	})
	call := func(method, path string, body any, headers http.Header) (*http.Response, []byte) {
		return request(t, server.Client(), method, server.URL+path, cfg.APIKey, body, headers)
	}
	tw := actorHeaders(testBot, "multi-u1", "tw", "group")
	noRegion := actorHeaders(testBot, "multi-u1", "", "group")

	// 1. Bind first account -> 201, slotOrder=1, isPrimary=true, generation=1.
	resp, raw := call("POST", "/v1/bindings", map[string]any{
		"platform": testBot, "platformUserId": "multi-u1", "region": "tw", "profileId": "20000000001",
	}, tw)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("first bind status=%d body=%s", resp.StatusCode, raw)
	}
	var b1 model.Binding
	if err := json.Unmarshal(raw, &b1); err != nil || b1.SlotOrder != 1 || !b1.IsPrimary || b1.Generation != 1 {
		t.Fatalf("unexpected first binding: %+v err=%v", b1, err)
	}

	// 2. Idempotent rebind -> 200, keeps generation=1 and slotOrder=1.
	resp, raw = call("POST", "/v1/bindings", map[string]any{
		"platform": testBot, "platformUserId": "multi-u1", "region": "tw", "profileId": "20000000001",
	}, tw)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("idempotent rebind status=%d body=%s", resp.StatusCode, raw)
	}
	var b1Again model.Binding
	if err := json.Unmarshal(raw, &b1Again); err != nil || b1Again.ID != b1.ID || b1Again.Generation != 1 || !b1Again.IsPrimary {
		t.Fatalf("unexpected idempotent binding: %+v err=%v", b1Again, err)
	}

	// 3. Bind second account -> 201, slotOrder=2, isPrimary=false.
	resp, raw = call("POST", "/v1/bindings", map[string]any{
		"platform": testBot, "platformUserId": "multi-u1", "region": "tw", "profileId": "20000000002",
	}, tw)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("second bind status=%d body=%s", resp.StatusCode, raw)
	}
	var b2 model.Binding
	if err := json.Unmarshal(raw, &b2); err != nil || b2.SlotOrder != 2 || b2.IsPrimary {
		t.Fatalf("unexpected second binding: %+v err=%v", b2, err)
	}

	// 4. Third account exceeds MaxBindingsPerRegion=2 -> 400 binding_limit_exceeded.
	resp, raw = call("POST", "/v1/bindings", map[string]any{
		"platform": testBot, "platformUserId": "multi-u1", "region": "tw", "profileId": "20000000003",
	}, tw)
	if resp.StatusCode != http.StatusBadRequest || !bytes.Contains(raw, []byte("binding_limit_exceeded")) {
		t.Fatalf("expected 400 binding_limit_exceeded, got %d %s", resp.StatusCode, raw)
	}

	// 5. Switch primary via PATCH /v1/bindings/{id}/primary.
	resp, raw = call("PATCH", fmt.Sprintf("/v1/bindings/%d/primary", b2.ID), map[string]any{}, tw)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch primary status=%d body=%s", resp.StatusCode, raw)
	}
	var b2Prim model.Binding
	if err := json.Unmarshal(raw, &b2Prim); err != nil || !b2Prim.IsPrimary || b2Prim.ID != b2.ID {
		t.Fatalf("unexpected primary binding: %+v err=%v", b2Prim, err)
	}

	// 6. Set and read defaultRegion preference + GET /v1/bindings returns both slots and defaultRegion.
	resp, raw = call("PUT", "/v1/preferences/"+testBot+"/multi-u1", map[string]string{"defaultRegion": "jp"}, noRegion)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"defaultRegion":"jp"`)) {
		t.Fatalf("put preferences status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = call("GET", "/v1/bindings/"+testBot+"/multi-u1?region=tw", nil, noRegion)
	var listResp struct {
		Bindings      []model.Binding `json:"bindings"`
		DefaultRegion string          `json:"defaultRegion"`
	}
	if err := json.Unmarshal(raw, &listResp); err != nil || resp.StatusCode != http.StatusOK ||
		len(listResp.Bindings) != 2 || listResp.DefaultRegion != "jp" || !listResp.Bindings[1].IsPrimary {
		t.Fatalf("unexpected list response: HTTP %d %s", resp.StatusCode, raw)
	}

	// 7. Delete primary (b2) -> promotes b1 and returns promotedBindingId.
	resp, raw = call("DELETE", fmt.Sprintf("/v1/bindings/%d", b2.ID), nil, tw)
	var delResp model.DeleteBindingResult
	if err := json.Unmarshal(raw, &delResp); err != nil || resp.StatusCode != http.StatusOK || !delResp.Deleted || delResp.PromotedBindingID != b1.ID {
		t.Fatalf("delete primary response: HTTP %d %s (want promoted=%d)", resp.StatusCode, raw, b1.ID)
	}
}

func TestHTTPDistinguishes403ProofRequiredAnd503VerifierUnavailable(t *testing.T) {
	provider := &stubProvider{
		profile: []byte(`{"playerProfile":{"id":"public-player"}}`),
		save:    gzipJSON(t, map[string]any{"_player": map[string]any{"_profileId": 55, "_memberCards": []any{}}}),
	}
	actor := actorHeaders(testBot, "sender", "tw", "private")

	// Case A: disabled verifier (production default when OWNER_VERIFIER_MODE=disabled) -> 503 owner_verifier_unavailable.
	disabledVerifier, err := service.NewSaveOwnerVerifier(config.Config{OwnerVerifierMode: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	srvDisabled, cfgDisabled := newTestServerWithVerifier(t, provider, disabledVerifier)
	resp, raw := request(t, srvDisabled.Client(), http.MethodPost, srvDisabled.URL+"/v1/bindings", cfgDisabled.APIKey, map[string]string{
		"platform": testBot, "platformUserId": "sender", "region": "tw", "profileId": "20000000001",
	}, actor)
	var binding struct{ ID int64 }
	if err := json.Unmarshal(raw, &binding); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("bind failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = request(t, srvDisabled.Client(), http.MethodGet, fmt.Sprintf("%s/v1/bindings/%d/save-access", srvDisabled.URL, binding.ID), cfgDisabled.APIKey, nil, actor)
	if resp.StatusCode != http.StatusServiceUnavailable || !bytes.Contains(raw, []byte("owner_verifier_unavailable")) {
		t.Fatalf("disabled verifier: want 503 owner_verifier_unavailable, got %d %s", resp.StatusCode, raw)
	}
	// Group scope reaches the deck save-access path and fails closed on the disabled verifier too.
	resp, raw = request(t, srvDisabled.Client(), http.MethodGet, fmt.Sprintf("%s/v1/bindings/%d/save-access", srvDisabled.URL, binding.ID), cfgDisabled.APIKey, nil, actorHeaders(testBot, "sender", "tw", "group"))
	if resp.StatusCode != http.StatusServiceUnavailable || !bytes.Contains(raw, []byte("owner_verifier_unavailable")) {
		t.Fatalf("disabled verifier with group deck scope: want 503 owner_verifier_unavailable, got %d %s", resp.StatusCode, raw)
	}

	// Case B: HTTP verifier returning 403 -> 403 proof_required; returning 500 -> 503 owner_verifier_unavailable.
	var upstreamStatus atomic.Int32
	upstreamStatus.Store(http.StatusForbidden)
	upstreamVerifier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(upstreamStatus.Load()))
	}))
	defer upstreamVerifier.Close()

	httpVerifier, err := service.NewSaveOwnerVerifier(config.Config{
		OwnerVerifierMode:    "http",
		OwnerVerifierBase:    upstreamVerifier.URL,
		OwnerVerifierToken:   "tok",
		OwnerVerifierTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvHTTP, cfgHTTP := newTestServerWithVerifier(t, provider, httpVerifier)
	resp, raw = request(t, srvHTTP.Client(), http.MethodPost, srvHTTP.URL+"/v1/bindings", cfgHTTP.APIKey, map[string]string{
		"platform": testBot, "platformUserId": "sender", "region": "tw", "profileId": "20000000001",
	}, actor)
	if err := json.Unmarshal(raw, &binding); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("bind failed: %d %s", resp.StatusCode, raw)
	}

	resp, raw = request(t, srvHTTP.Client(), http.MethodGet, fmt.Sprintf("%s/v1/bindings/%d/save-access", srvHTTP.URL, binding.ID), cfgHTTP.APIKey, nil, actor)
	assertProofRequired(t, resp, raw)

	upstreamStatus.Store(http.StatusInternalServerError)
	resp, raw = request(t, srvHTTP.Client(), http.MethodGet, fmt.Sprintf("%s/v1/bindings/%d/save-access", srvHTTP.URL, binding.ID), cfgHTTP.APIKey, nil, actor)
	if resp.StatusCode != http.StatusServiceUnavailable || !bytes.Contains(raw, []byte("owner_verifier_unavailable")) {
		t.Fatalf("upstream 500: want 503 owner_verifier_unavailable, got %d %s", resp.StatusCode, raw)
	}
}

func TestHTTPMapsVerifierRateLimitTo429(t *testing.T) {
	provider := &stubProvider{
		profile: []byte(`{"playerProfile":{"id":"public-player"}}`),
	}
	verifier := testSaveVerifier(func(context.Context, model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		return model.SaveOwnerGrant{}, &service.OwnerVerifierRateLimitError{RetryAfter: 7 * time.Second}
	})
	server, cfg := newTestServerWithVerifier(t, provider, verifier)
	actor := actorHeaders(testBot, "sender", "tw", "private")
	resp, raw := request(t, server.Client(), http.MethodPost, server.URL+"/v1/bindings", cfg.APIKey, map[string]string{
		"platform": testBot, "platformUserId": "sender", "region": "tw", "profileId": "20000000001",
	}, actor)
	var binding struct{ ID int64 }
	if err := json.Unmarshal(raw, &binding); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("bind failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = request(t, server.Client(), http.MethodGet, fmt.Sprintf("%s/v1/bindings/%d/save-access", server.URL, binding.ID), cfg.APIKey, nil, actor)
	if resp.StatusCode != http.StatusTooManyRequests || !bytes.Contains(raw, []byte("owner_verifier_rate_limited")) || resp.Header.Get("Retry-After") != "7" {
		t.Fatalf("rate limited verifier: got %d Retry-After=%q body=%s", resp.StatusCode, resp.Header.Get("Retry-After"), raw)
	}
}

func TestWriteErrorMapsUpstreamBadRequestTo400(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/ranking/events/tw/42/history?step=bad", nil)
	writeError(rec, req, &upstream.Error{
		Status:   http.StatusBadRequest,
		Code:     "invalid_request",
		Message:  "bad query parameter",
		Upstream: "ranking",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400, got %d: %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"invalid_request"`)) {
		t.Fatalf("unexpected error body: %s", rec.Body.String())
	}
}

func TestWrappedUpstreamContextErrorsUse499And504(t *testing.T) {
	router := upstream.NewRouter("gateway", upstream.NewGateway("http://127.0.0.1:1", "key", 1, 1, 0), nil)
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		status int
		code   string
	}{
		{"canceled", func() context.Context { ctx, cancel := context.WithCancel(context.Background()); cancel(); return ctx }(), 499, "request_canceled"},
		{"deadline", func() context.Context {
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancel()
			return ctx
		}(), 504, "request_timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := router.Profile(tc.ctx, "tw", "21111111111")
			w := httptest.NewRecorder()
			writeError(w, httptest.NewRequest("GET", "/v1/profile/tw/21111111111", nil), err)
			var body errorBody
			if err := json.NewDecoder(w.Body).Decode(&body); err != nil || w.Code != tc.status || body.Error.Code != tc.code {
				t.Fatalf("got HTTP %d %+v (err %v), want %d %s", w.Code, body.Error, err, tc.status, tc.code)
			}
		})
	}
}

func TestChallengeRankingRoutes(t *testing.T) {
	server, cfg := newTestServer(t, &stubProvider{})
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/v1/challenge/tw/1/ranking", http.StatusOK},
		{"/v1/event/tw/7/challenge-total-ranking", http.StatusOK},
		{"/v1/challenge/tw/0/ranking", http.StatusBadRequest},
		{"/v1/event/tw/0/challenge-total-ranking", http.StatusBadRequest},
		{"/v1/event/bad/7/challenge-total-ranking", http.StatusBadRequest},
	} {
		resp, _ := request(t, server.Client(), http.MethodGet, server.URL+tc.path, cfg.APIKey, nil, nil)
		if resp.StatusCode != tc.status {
			t.Fatalf("%s: got HTTP %d, want %d", tc.path, resp.StatusCode, tc.status)
		}
	}
}

func TestCircleAndArenaDeckTrendRoutes(t *testing.T) {
	server, cfg := newTestServer(t, &stubProvider{})
	for _, tc := range []struct {
		path   string
		status int
		body   string
	}{
		{"/v1/arena/tw/42/music/100/deck-trend", http.StatusOK, `{"trend":[]}`},
		{"/v1/arena/TW/42/music/100/deck-trend", http.StatusOK, `{"trend":[]}`},
		{"/v1/circle/tw/123456789012345678901234", http.StatusOK, `{"circle":{}}`},
		{"/v1/circles/tw/search?name=My%20Circle", http.StatusOK, `{"circles":[]}`},
		{"/v1/arena/tw/0/music/100/deck-trend", http.StatusBadRequest, ""},
		{"/v1/arena/tw/42/music/0/deck-trend", http.StatusBadRequest, ""},
		{"/v1/arena/cn/42/music/100/deck-trend", http.StatusBadRequest, ""},
		{"/v1/circle/tw/abc", http.StatusBadRequest, ""},
		{"/v1/circle/cn/123", http.StatusBadRequest, ""},
		{"/v1/circles/tw/search", http.StatusBadRequest, ""},
		{"/v1/circles/tw/search?name=", http.StatusBadRequest, ""},
		{"/v1/circles/cn/search?name=MyCircle", http.StatusBadRequest, ""},
	} {
		resp, raw := request(t, server.Client(), http.MethodGet, server.URL+tc.path, cfg.APIKey, nil)
		if resp.StatusCode != tc.status {
			t.Fatalf("%s: got HTTP %d, want %d (body=%s)", tc.path, resp.StatusCode, tc.status, raw)
		}
		if tc.body != "" && string(raw) != tc.body {
			t.Fatalf("%s: body=%s, want %s", tc.path, raw, tc.body)
		}
	}
}

func TestScopeRegionHeaderIsCaseInsensitiveAndNormalized(t *testing.T) {
	server, cfg := newTestServer(t, &stubProvider{profile: []byte(`{"playerProfile":{"id":"public-player","name":"Tester"}}`)})
	call := func(method, path string, body any, headers http.Header) (*http.Response, []byte) {
		return request(t, server.Client(), method, server.URL+path, cfg.APIKey, body, headers)
	}
	lower := actorHeaders(testBot, "case-u1", "tw", "group")
	resp, raw := call(http.MethodPost, "/v1/bindings", map[string]any{
		"platform": testBot, "platformUserId": "case-u1", "region": "tw", "profileId": "20000000001",
	}, lower)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create binding: HTTP %d %s", resp.StatusCode, raw)
	}
	var binding model.Binding
	if err := json.Unmarshal(raw, &binding); err != nil || binding.ID <= 0 {
		t.Fatalf("decode binding: %v %s", err, raw)
	}
	upper := actorHeaders(testBot, "case-u1", "TW", "group")
	resp, raw = call(http.MethodPatch, fmt.Sprintf("/v1/bindings/%d/primary", binding.ID), map[string]any{}, upper)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("uppercase region PATCH: HTTP %d %s", resp.StatusCode, raw)
	}
	var switched model.Binding
	if err := json.Unmarshal(raw, &switched); err != nil || !switched.IsPrimary || switched.Region != "tw" {
		t.Fatalf("unexpected uppercase-region response: %+v %s", switched, raw)
	}
}

func TestBindingListPathIsNotShadowedBySaveAccessUserId(t *testing.T) {
	server, cfg := newTestServer(t, &stubProvider{profile: []byte(`{"playerProfile":{"id":"public-player","name":"Tester"}}`)})
	headers := actorHeaders(testBot, "save-access", "tw", "private")
	resp, raw := request(t, server.Client(), http.MethodPost, server.URL+"/v1/bindings", cfg.APIKey, map[string]any{
		"platform": testBot, "platformUserId": "save-access", "region": "tw", "profileId": "20000000001",
	}, headers)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create binding: HTTP %d %s", resp.StatusCode, raw)
	}
	resp, raw = request(t, server.Client(), http.MethodGet, server.URL+"/v1/bindings/"+testBot+"/save-access", cfg.APIKey, nil, headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list bindings for userId save-access: HTTP %d %s", resp.StatusCode, raw)
	}
	var payload struct {
		Bindings []model.Binding `json:"bindings"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || len(payload.Bindings) != 1 || payload.Bindings[0].PlatformUserID != "save-access" {
		t.Fatalf("unexpected list response: %+v %s", payload, raw)
	}
}
