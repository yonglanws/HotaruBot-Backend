package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/secret"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

func TestHTTPVerifierRejectsOversizedResponseButAcceptsLimit(t *testing.T) {
	subject := model.SaveOwnerSubject{
		AppID: "app_1", Platform: fixtureBot, Sender: "u1", Region: "tw", ProfileID: "21111111111",
	}
	prefix := `{"verified":true,"downloadAccountId":"dl-55","proofVersion":"pv-7","saveVersion":"","uploadedAt":1}`
	for _, tc := range []struct {
		name    string
		extra   int
		wantErr bool
	}{
		{name: "exact limit", extra: verifierMaxResponseBytes - len(prefix), wantErr: false},
		{name: "one byte over", extra: verifierMaxResponseBytes - len(prefix) + 1, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := prefix + strings.Repeat(" ", tc.extra)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, payload)
			}))
			defer srv.Close()
			v, err := NewSaveOwnerVerifier(config.Config{
				OwnerVerifierMode: "http", OwnerVerifierBase: srv.URL, OwnerVerifierToken: "token",
			})
			if err != nil {
				t.Fatal(err)
			}
			grant, err := v.VerifySaveOwner(t.Context(), subject)
			if tc.wantErr {
				if !errors.Is(err, ErrOwnerVerifierUnavailable) {
					t.Fatalf("oversized response error = %v, want ErrOwnerVerifierUnavailable", err)
				}
				return
			}
			if err != nil || grant.DownloadAccountID != "dl-55" || grant.ProofVersion != "pv-7" {
				t.Fatalf("boundary response grant=%+v err=%v", grant, err)
			}
		})
	}
}

type blockingLinkProvider struct {
	*fakeProvider
	started chan struct{}
	release chan struct{}
}

func (p *blockingLinkProvider) StartSaveLink(ctx context.Context, _, _ string) (upstream.SaveLinkStart, error) {
	close(p.started)
	select {
	case <-p.release:
		return upstream.SaveLinkStart{Ticket: strings.Repeat("A", 43), Code: "123456", ExpiresIn: 300}, nil
	case <-ctx.Done():
		return upstream.SaveLinkStart{}, ctx.Err()
	}
}

func (p *blockingLinkProvider) SaveLinkStatus(context.Context, string, string, string) (upstream.SaveLinkStatus, error) {
	return upstream.SaveLinkStatus{}, errors.New("unexpected SaveLinkStatus call")
}

func (p *blockingLinkProvider) VerifySaveOwner(context.Context, string, string, string, string) (upstream.SaveOwnerProof, error) {
	return upstream.SaveOwnerProof{}, errors.New("unexpected VerifySaveOwner call")
}

func newBlockingLinkService(t *testing.T, cfg config.Config, provider upstream.Provider) *Service {
	t.Helper()
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	box, err := secret.New("", filepath.Join(cfg.DataDir, "save.key"))
	if err != nil {
		t.Fatal(err)
	}
	svc := NewWithSaveOwnerVerifier(cfg, st, cache.New(st), box, provider, nil)
	t.Cleanup(svc.Close)
	return svc
}

func TestDeleteBindingSerializesWithInFlightBindingLinkStart(t *testing.T) {
	for _, scoped := range []bool{true, false} {
		name := "scoped"
		if !scoped {
			name = "unscoped"
		}
		t.Run(name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.OwnerVerifierMode = "starmoe"
			cfg.OpenPlatformAppKey = "fixture-app-key"
			provider := &blockingLinkProvider{
				fakeProvider: &fakeProvider{},
				started:      make(chan struct{}),
				release:      make(chan struct{}),
			}
			svc := newBlockingLinkService(t, cfg, provider)
			platform, sender := fixtureBot, fixtureSender
			if !scoped {
				// Unscoped deletion intentionally refuses the scoped bot: namespace.
				platform, sender = model.CanonicalQQPlatform, "10001"
			}
			scope := model.RequestScope{Platform: platform, Sender: sender, Region: "tw", Audience: "private"}
			privateCtx := WithRequestScope(t.Context(), scope)
			binding, err := svc.CreateBinding(privateCtx, platform, sender, "tw", "21111111111")
			if err != nil {
				t.Fatal(err)
			}
			linkScope := model.RequestScope{Platform: platform, Sender: sender, Audience: "private"}
			linkCtx := WithRequestScope(t.Context(), linkScope)
			startDone := make(chan error, 1)
			go func() {
				_, err := svc.StartBindingLink(linkCtx)
				startDone <- err
			}()
			select {
			case err := <-startDone:
				t.Fatalf("start returned before reaching upstream: %v", err)
			case <-provider.started:
			case <-time.After(2 * time.Second):
				t.Fatal("start did not reach blocked upstream call")
			}

			deleteDone := make(chan error, 1)
			go func() {
				var err error
				if scoped {
					_, err = svc.DeleteBindingWithPromotion(privateCtx, binding.ID)
				} else {
					_, err = svc.DeleteBindingWithPromotion(context.Background(), binding.ID)
				}
				deleteDone <- err
			}()
			select {
			case err := <-deleteDone:
				t.Fatalf("delete completed while binding-link start held the sender lock: %v", err)
			case <-time.After(80 * time.Millisecond):
			}
			close(provider.release)
			if err := <-startDone; err != nil {
				t.Fatalf("start binding link: %v", err)
			}
			select {
			case err := <-deleteDone:
				if err != nil {
					t.Fatalf("delete after start: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("delete did not proceed after binding-link start completed")
			}
			if _, _, err := svc.store.BindingLinkLast(context.Background(), linkScope); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("binding link survived unbind: err=%v", err)
			}
		})
	}
}
