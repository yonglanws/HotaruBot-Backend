package service

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

type stubSaveLinkProvider struct {
	proof     upstream.SaveOwnerProof
	err       error
	clientID  string
	subject   string
	region    string
	profileID string
}

func (s *stubSaveLinkProvider) StartSaveLink(context.Context, string, string) (upstream.SaveLinkStart, error) {
	return upstream.SaveLinkStart{}, errors.New("not used")
}

func (s *stubSaveLinkProvider) SaveLinkStatus(context.Context, string, string, string) (upstream.SaveLinkStatus, error) {
	return upstream.SaveLinkStatus{}, errors.New("not used")
}

func (s *stubSaveLinkProvider) VerifySaveOwner(_ context.Context, clientID, subject, region, profileID string) (upstream.SaveOwnerProof, error) {
	s.clientID, s.subject, s.region, s.profileID = clientID, subject, region, profileID
	return s.proof, s.err
}

func TestStarMoeVerifierUsesOpaqueActorSubject(t *testing.T) {
	saveVersion := strings.Repeat("ab", 32)
	provider := &stubSaveLinkProvider{proof: upstream.SaveOwnerProof{
		Verified: true, DownloadAccountID: "20000000001", ProofVersion: "v1",
		SaveVersion: saveVersion, UploadedAt: 1800000000000,
	}}
	cfg := config.Config{OwnerVerifierMode: "starmoe", OpenPlatformClientID: "app_fixture", OpenPlatformAppKey: "test-only-secret"}
	verifier, err := NewSaveOwnerVerifier(cfg, provider)
	if err != nil {
		t.Fatal(err)
	}
	subject := model.SaveOwnerSubject{AppID: "app_fixture", Platform: fixtureBot, Sender: fixtureSender, Region: "tw", ProfileID: "20000000001"}
	grant, err := verifier.VerifySaveOwner(t.Context(), subject)
	if err != nil || grant.DownloadAccountID != "20000000001" || grant.ProofVersion != "v1" ||
		grant.SaveVersion != saveVersion || grant.UploadedAt != 1800000000000 {
		t.Fatalf("verify returned grant=%+v err=%v", grant, err)
	}
	wantSubject := bindingSubject(cfg.OpenPlatformAppKey, cfg.OpenPlatformClientID, fixtureBot, fixtureSender)
	if provider.clientID != "app_fixture" || provider.region != "tw" || provider.profileID != "20000000001" || provider.subject != wantSubject {
		t.Fatalf("unexpected proof request: %+v", provider)
	}
	if len(provider.subject) != 64 || provider.subject == fixtureSender || provider.subject == fixtureBot {
		t.Fatal("raw chat identity leaked into subject")
	}
	other := subject
	other.Sender = "someone-else"
	_, _ = verifier.VerifySaveOwner(t.Context(), other)
	if provider.subject == wantSubject {
		t.Fatal("different sender reused subject")
	}
}

func TestStarMoeVerifierDistinguishesDeniedFromUnavailable(t *testing.T) {
	cfg := config.Config{OwnerVerifierMode: "starmoe", OpenPlatformClientID: "app_fixture", OpenPlatformAppKey: "test-only-secret"}
	subject := model.SaveOwnerSubject{AppID: "app_fixture", Platform: fixtureBot, Sender: fixtureSender, Region: "tw", ProfileID: "20000000001"}
	for _, tc := range []struct {
		name     string
		provider *stubSaveLinkProvider
		want     error
	}{
		{"revoked", &stubSaveLinkProvider{err: &upstream.Error{Status: http.StatusForbidden}}, ErrProofRequired},
		{"missing", &stubSaveLinkProvider{err: &upstream.Error{Status: http.StatusNotFound}}, ErrProofRequired},
		{"not verified", &stubSaveLinkProvider{proof: upstream.SaveOwnerProof{Verified: false}}, ErrProofRequired},
		{"malformed save version", &stubSaveLinkProvider{proof: upstream.SaveOwnerProof{Verified: true, DownloadAccountID: "20000000001", ProofVersion: "v1", SaveVersion: strings.Repeat("A", 64)}}, ErrProofRequired},
		{"negative upload time", &stubSaveLinkProvider{proof: upstream.SaveOwnerProof{Verified: true, DownloadAccountID: "20000000001", ProofVersion: "v1", UploadedAt: -1}}, ErrProofRequired},
		{"upstream down", &stubSaveLinkProvider{err: &upstream.Error{Status: http.StatusServiceUnavailable}}, ErrOwnerVerifierUnavailable},
		{"missing scope", &stubSaveLinkProvider{err: &upstream.Error{Status: http.StatusForbidden, Code: "insufficient_scope"}}, ErrOwnerVerifierUnavailable},
		{"wrong application", &stubSaveLinkProvider{err: &upstream.Error{Status: http.StatusForbidden, Code: "client_mismatch"}}, ErrOwnerVerifierUnavailable},
		{"invalid api key", &stubSaveLinkProvider{err: &upstream.Error{Status: http.StatusForbidden, Code: "invalid_api_key"}}, ErrOwnerVerifierUnavailable},
		{"caller canceled", &stubSaveLinkProvider{err: context.Canceled}, context.Canceled},
		{"caller deadline", &stubSaveLinkProvider{err: context.DeadlineExceeded}, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verifier, err := NewSaveOwnerVerifier(cfg, tc.provider)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := verifier.VerifySaveOwner(t.Context(), subject); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
	rateLimited, err := NewSaveOwnerVerifier(cfg, &stubSaveLinkProvider{
		err: &upstream.Error{Status: http.StatusTooManyRequests, RetryAfter: 12 * time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	var rateErr *OwnerVerifierRateLimitError
	if _, err := rateLimited.VerifySaveOwner(t.Context(), subject); !errors.As(err, &rateErr) || rateErr.RetryAfter != 12*time.Second {
		t.Fatalf("rate limited returned %v, want OwnerVerifierRateLimitError(12s)", err)
	}
	if _, err := NewSaveOwnerVerifier(config.Config{OwnerVerifierMode: "starmoe"}); err == nil {
		t.Fatal("starmoe mode accepted missing application configuration")
	}
}

func TestAuthorizeSavePropagatesDeadlineExceeded(t *testing.T) {
	fake := &fakeProvider{profileJSON: []byte(`{"playerProfile":{"id":"public-player","profileId":"21111111111","name":"Public"}}`)}
	svc := newFixtureService(t, testConfig(t), fake, fixtureVerifierFunc(func(context.Context, model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		return model.SaveOwnerGrant{}, context.DeadlineExceeded
	}))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	b, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, b.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ImportSave returned %v, want context.DeadlineExceeded", err)
	}
}
