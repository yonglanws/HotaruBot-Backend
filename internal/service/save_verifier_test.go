package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/model"
)

func TestSaveOwnerVerifierDisabledAndMockModes(t *testing.T) {
	subject := model.SaveOwnerSubject{
		AppID: "app_1", Platform: fixtureBot, Sender: "u1", Region: "tw", ProfileID: "21111111111",
	}

	// Default mode is disabled (fail-closed with ErrOwnerVerifierUnavailable).
	v, err := NewSaveOwnerVerifier(config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.VerifySaveOwner(t.Context(), subject); !errors.Is(err, ErrOwnerVerifierUnavailable) {
		t.Fatalf("disabled mode returned %v, want ErrOwnerVerifierUnavailable", err)
	}

	// Mock mode verified=true.
	mockAllow, err := NewSaveOwnerVerifier(config.Config{
		OwnerVerifierMode:             "mock",
		OwnerVerifierMockVerified:     true,
		OwnerVerifierMockAccountID:    "acc-99",
		OwnerVerifierMockProofVersion: "mock-v2",
	})
	if err != nil {
		t.Fatal(err)
	}
	grant, err := mockAllow.VerifySaveOwner(t.Context(), subject)
	if err != nil || grant.DownloadAccountID != "acc-99" || grant.ProofVersion != "mock-v2" {
		t.Fatalf("mock allow returned grant=%+v err=%v", grant, err)
	}

	// Mock mode verified=false -> ErrProofRequired.
	mockDeny, err := NewSaveOwnerVerifier(config.Config{
		OwnerVerifierMode:         "mock",
		OwnerVerifierMockVerified: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mockDeny.VerifySaveOwner(t.Context(), subject); !errors.Is(err, ErrProofRequired) {
		t.Fatalf("mock deny returned %v, want ErrProofRequired", err)
	}
}

func TestMockVerifierWorksWithoutOpenPlatformClientID(t *testing.T) {
	cfg := testConfig(t)
	cfg.OpenPlatformClientID = ""
	cfg.OwnerVerifierMode = "mock"
	cfg.OwnerVerifierMockVerified = true
	verifier, err := NewSaveOwnerVerifier(cfg)
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeProvider{saveGzip: gzipJSON(t, map[string]any{
		"_player": map[string]any{"_profileId": 20000000001, "_name": "Local Mock", "_memberCards": []any{}},
	})}
	svc := newFixtureService(t, cfg, fake, verifier)
	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "20000000001")
	if err != nil {
		t.Fatal(err)
	}
	summary, err := svc.ImportSave(ctx, binding.ID)
	if err != nil {
		t.Fatalf("mock import without OPEN_PLATFORM_CLIENT_ID: %v", err)
	}
	if summary.AccountID != "20000000001" || summary.Name != "Local Mock" {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if _, err := svc.Inventory(ctx, binding.ID); err != nil {
		t.Fatalf("mock inventory: %v", err)
	}
	// The mock verifier itself also identifies mock mode when a test builds a
	// Service directly without populating cfg.OwnerVerifierMode.
	svc.cfg.OwnerVerifierMode = ""
	if got := svc.saveOwnerAppID(); got != mockSaveOwnerAppID {
		t.Fatalf("mock verifier AppID = %q, want %q", got, mockSaveOwnerAppID)
	}
}

func TestHTTPSaveOwnerVerifierProtocolAndCircuitBreaker(t *testing.T) {
	subject := model.SaveOwnerSubject{
		AppID: "app_1", Platform: fixtureBot, Sender: "u1", Region: "tw", ProfileID: "21111111111",
	}

	var mode atomic.Int32 // 0=ok, 1=verified:false, 2=403, 3=500, 4=slow, 5=malformed save version
	var calls atomic.Int32
	var reqMu sync.Mutex
	var gotHeader, gotReqID string
	var gotReq verifyOwnerRequest
	saveVersion := strings.Repeat("ab", 32)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body verifyOwnerRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		// Slow handlers from timeout tests may finish after the client timed
		// out and overlapped later requests; serialize capture writes.
		reqMu.Lock()
		gotHeader = r.Header.Get("X-Verifier-Key")
		gotReqID = r.Header.Get("X-Request-Id")
		gotReq = body
		reqMu.Unlock()

		switch mode.Load() {
		case 0:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"verified":          true,
				"downloadAccountId": "dl-55",
				"proofVersion":      "pv-7",
				"saveVersion":       saveVersion,
				"uploadedAt":        1800000000000,
			})
		case 1:
			_ = json.NewEncoder(w).Encode(map[string]any{"verified": false})
		case 2:
			w.WriteHeader(http.StatusForbidden)
		case 3:
			w.WriteHeader(http.StatusInternalServerError)
		case 4:
			time.Sleep(120 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		case 5:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"verified":          true,
				"downloadAccountId": "dl-55",
				"proofVersion":      "pv-7",
				"saveVersion":       strings.Repeat("A", 64),
				"uploadedAt":        1,
			})
		}
	}))
	defer srv.Close()

	cfg := config.Config{
		OwnerVerifierMode:       "http",
		OwnerVerifierBase:       srv.URL,
		OwnerVerifierPath:       "/verify/{region}",
		OwnerVerifierAuthHeader: "X-Verifier-Key",
		OwnerVerifierToken:      "secret-token",
		OwnerVerifierTimeout:    40 * time.Millisecond,
	}
	v, err := NewSaveOwnerVerifier(cfg)
	if err != nil {
		t.Fatal(err)
	}

	ctx := WithRequestID(t.Context(), "req-trace-123")
	grant, err := v.VerifySaveOwner(ctx, subject)
	if err != nil {
		t.Fatalf("verify ok: %v", err)
	}
	if grant.DownloadAccountID != "dl-55" || grant.ProofVersion != "pv-7" ||
		grant.SaveVersion != saveVersion || grant.UploadedAt != 1800000000000 {
		t.Fatalf("unexpected grant: %+v", grant)
	}
	reqMu.Lock()
	snapHeader, snapReqID, snapReq := gotHeader, gotReqID, gotReq
	reqMu.Unlock()
	if snapHeader != "secret-token" || snapReqID != "req-trace-123" || snapReq.ProfileID != subject.ProfileID {
		t.Fatalf("unexpected upstream request: header=%q reqID=%q body=%+v", snapHeader, snapReqID, snapReq)
	}

	// verified=false and 403 map to ErrProofRequired and must NOT open circuit.
	for _, m := range []int32{1, 2, 1, 2, 5} {
		mode.Store(m)
		if _, err := v.VerifySaveOwner(ctx, subject); !errors.Is(err, ErrProofRequired) {
			t.Fatalf("mode %d returned %v, want ErrProofRequired", m, err)
		}
	}

	// Timeout returns ErrOwnerVerifierUnavailable.
	mode.Store(4)
	if _, err := v.VerifySaveOwner(ctx, subject); !errors.Is(err, ErrOwnerVerifierUnavailable) {
		t.Fatalf("timeout returned %v, want ErrOwnerVerifierUnavailable", err)
	}

	// 2 more 500s reach threshold (3) and trip circuit breaker.
	mode.Store(3)
	for i := 0; i < 2; i++ {
		if _, err := v.VerifySaveOwner(ctx, subject); !errors.Is(err, ErrOwnerVerifierUnavailable) {
			t.Fatalf("500 #%d returned %v, want ErrOwnerVerifierUnavailable", i, err)
		}
	}
	beforeOpen := calls.Load()
	if _, err := v.VerifySaveOwner(ctx, subject); !errors.Is(err, ErrOwnerVerifierUnavailable) {
		t.Fatalf("open circuit returned %v, want ErrOwnerVerifierUnavailable", err)
	}
	if calls.Load() != beforeOpen {
		t.Fatalf("circuit open should skip HTTP call: calls=%d before=%d", calls.Load(), beforeOpen)
	}
}

func TestHTTPSaveOwnerVerifierMaps401And429AndIgnoresCallerDeadline(t *testing.T) {
	subject := model.SaveOwnerSubject{
		AppID: "app_1", Platform: fixtureBot, Sender: "u1", Region: "tw", ProfileID: "21111111111",
	}
	var mode atomic.Int32
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch mode.Load() {
		case 0:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"verified": true, "downloadAccountId": "dl-1", "proofVersion": "pv-1",
				"saveVersion": strings.Repeat("ab", 32), "uploadedAt": 1,
			})
		case 1:
			w.WriteHeader(http.StatusUnauthorized)
		case 2:
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
		case 3:
			time.Sleep(150 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()
	v, err := NewSaveOwnerVerifier(config.Config{
		OwnerVerifierMode: "http", OwnerVerifierBase: srv.URL, OwnerVerifierToken: "token",
		OwnerVerifierTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	mode.Store(1)
	if _, err := v.VerifySaveOwner(t.Context(), subject); !errors.Is(err, ErrOwnerVerifierUnavailable) {
		t.Fatalf("401 returned %v, want ErrOwnerVerifierUnavailable", err)
	}
	mode.Store(2)
	for i := 0; i < 3; i++ {
		_, err := v.VerifySaveOwner(t.Context(), subject)
		var limit *OwnerVerifierRateLimitError
		if !errors.As(err, &limit) || limit.RetryAfter != 7*time.Second {
			t.Fatalf("429 #%d returned %v, want retry-after 7s", i, err)
		}
	}
	// Rate limits and caller deadlines must not open the shared breaker.
	mode.Store(3)
	for i := 0; i < 4; i++ {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		_, err := v.VerifySaveOwner(ctx, subject)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("caller deadline #%d returned %v", i, err)
		}
	}
	mode.Store(0)
	before := calls.Load()
	if _, err := v.VerifySaveOwner(t.Context(), subject); err != nil {
		t.Fatalf("breaker opened after local rate/deadline failures: %v", err)
	}
	if calls.Load() != before+1 {
		t.Fatalf("expected one live call, got %d", calls.Load()-before)
	}
}

func TestHTTPSaveOwnerVerifierIgnoresStaleInFlightResponses(t *testing.T) {
	subject := model.SaveOwnerSubject{
		AppID: "app_1", Platform: fixtureBot, Sender: "u1", Region: "tw", ProfileID: "21111111111",
	}
	var calls atomic.Int32
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseFirst) })
	defer release()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
			_ = json.NewEncoder(w).Encode(map[string]any{
				"verified": true, "downloadAccountId": "dl-55", "proofVersion": "pv-1", "uploadedAt": 1,
			})
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	cfg := config.Config{
		OwnerVerifierMode: "http", OwnerVerifierBase: server.URL,
		OwnerVerifierPath: "/verify", OwnerVerifierToken: "token",
	}
	raw, err := NewSaveOwnerVerifier(cfg)
	if err != nil {
		t.Fatal(err)
	}
	v := raw.(*httpSaveOwnerVerifier)
	v.threshold = 1
	v.cooldown = time.Hour

	firstResult := make(chan error, 1)
	go func() {
		_, err := v.VerifySaveOwner(context.Background(), subject)
		firstResult <- err
	}()
	<-firstStarted
	if _, err := v.VerifySaveOwner(context.Background(), subject); !errors.Is(err, ErrOwnerVerifierUnavailable) {
		t.Fatalf("failure call = %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls after opening failure = %d, want 2", calls.Load())
	}
	if _, err := v.VerifySaveOwner(context.Background(), subject); !errors.Is(err, ErrOwnerVerifierUnavailable) {
		t.Fatalf("open circuit call = %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("open circuit reached upstream: calls=%d", calls.Load())
	}

	release()
	select {
	case err := <-firstResult:
		if err != nil {
			t.Fatalf("in-flight success = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("in-flight request did not finish")
	}
	if _, err := v.VerifySaveOwner(context.Background(), subject); !errors.Is(err, ErrOwnerVerifierUnavailable) {
		t.Fatalf("post-stale call = %v, want open circuit", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("stale in-flight success reset the cooldown: calls=%d, want 2", calls.Load())
	}
}

func TestParseVerifierRetryAfterClampsAbsurdValues(t *testing.T) {
	for _, raw := range []string{"99999999999999999999", "999999999"} {
		if got := parseVerifierRetryAfter(raw); got != 24*time.Hour {
			t.Fatalf("parseVerifierRetryAfter(%q)=%v, want 24h", raw, got)
		}
	}
	if got := parseVerifierRetryAfter("7"); got != 7*time.Second {
		t.Fatalf("parseVerifierRetryAfter(7)=%v", got)
	}
	if got := parseVerifierRetryAfter("-7"); got != 0 {
		t.Fatalf("parseVerifierRetryAfter(-7)=%v, want 0", got)
	}
}
