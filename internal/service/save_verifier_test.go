package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestHTTPSaveOwnerVerifierProtocolAndCircuitBreaker(t *testing.T) {
	subject := model.SaveOwnerSubject{
		AppID: "app_1", Platform: fixtureBot, Sender: "u1", Region: "tw", ProfileID: "21111111111",
	}

	var mode atomic.Int32 // 0=ok, 1=verified:false, 2=403, 3=500, 4=slow, 5=malformed save version
	var calls atomic.Int32
	var gotHeader, gotReqID string
	var gotReq verifyOwnerRequest
	saveVersion := strings.Repeat("ab", 32)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		gotHeader = r.Header.Get("X-Verifier-Key")
		gotReqID = r.Header.Get("X-Request-Id")
		_ = json.NewDecoder(r.Body).Decode(&gotReq)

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
	if gotHeader != "secret-token" || gotReqID != "req-trace-123" || gotReq.ProfileID != subject.ProfileID {
		t.Fatalf("unexpected upstream request: header=%q reqID=%q body=%+v", gotHeader, gotReqID, gotReq)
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
