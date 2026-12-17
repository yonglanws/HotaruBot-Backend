package service

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

func TestRebindingRequiresFreshSave(t *testing.T) {
	const first = "21111111111"
	const second = "22222222222"
	fake := &fakeProvider{profileJSON: []byte(`{"playerProfile":{"id":"public-player","name":"Public"}}`)}
	fake.saveGzip = gzipJSON(t, map[string]any{"_player": map[string]any{"_profileId": 51, "_name": "Save", "_memberCards": []any{}}})
	svc, _ := newTestService(t, fake, fixtureGrant(first, "51"), fixtureGrant(second, "52"))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	bind := func(profileID string) model.Binding {
		t.Helper()
		b, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", profileID)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	before := bind(first)
	if _, err := svc.ImportSave(ctx, before.ID); err != nil {
		t.Fatal(err)
	}
	if current, err := svc.GetBinding(ctx, before.ID); err != nil || current.PlayerID != before.PlayerID || current.DisplayName != before.DisplayName {
		t.Error("save import altered public binding metadata")
	}
	if same := bind(first); same.ID != before.ID {
		t.Fatal("metadata refresh replaced the binding")
	} else if _, err := svc.Inventory(ctx, same.ID); err != nil {
		t.Fatalf("same target lost its save: %v", err)
	}

	requireFresh := func(b model.Binding) {
		t.Helper()
		if _, err := svc.Inventory(ctx, b.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("inventory did not require a fresh import: %v", err)
		}
		if _, err := svc.SaveProgression(ctx, b.ID, false, false); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("progression did not require a fresh import: %v", err)
		}
		var validation *ValidationError
		if _, err := svc.CreateDeckJob(ctx, b.ID, 42, 0, "expert", nil); !errors.As(err, &validation) {
			t.Errorf("deck preparation did not require a fresh import: %v", err)
		}
	}
	current := bind(second)
	if current.ID == before.ID || current.SlotOrder != 2 || current.IsPrimary {
		t.Fatalf("expected second account in new slot, got %+v (first=%+v)", current, before)
	}
	// First account save remains intact while second account requires its own import.
	if _, err := svc.Inventory(ctx, before.ID); err != nil {
		t.Fatalf("adding secondary account invalidated primary save: %v", err)
	}
	requireFresh(current)

	// Unbinding first and rebinding it creates a new binding row that requires a fresh import.
	if err := svc.DeleteBinding(ctx, before.ID); err != nil {
		t.Fatal(err)
	}
	reboundFirst := bind(first)
	if reboundFirst.ID == before.ID {
		t.Fatal("rebinding after unbind reused deleted binding ID")
	}
	requireFresh(reboundFirst)

	fake.saveGzip = gzipJSON(t, map[string]any{"_player": map[string]any{"_profileId": 52, "_memberCards": []any{}}})
	if _, err := svc.ImportSave(ctx, current.ID); err != nil {
		t.Fatal(err)
	}
	got, err := svc.SaveProgression(ctx, current.ID, false, false)
	if err != nil || got.ProfileID != second || got.AccountID != "52" {
		t.Errorf("fresh progression must distinguish download target and save account: %v", err)
	}
	if job, err := svc.CreateDeckJob(ctx, current.ID, 42, 0, "expert", nil); err != nil || job.Status != "unavailable" {
		t.Errorf("fresh save was not eligible for deck preparation: %v", err)
	}
}

func TestImportDoesNotGuessSaveAccount(t *testing.T) {
	fake := &fakeProvider{saveGzip: gzipJSON(t, map[string]any{
		"_player": map[string]any{"_memberCards": []any{}},
	})}
	svc, _ := newTestService(t, fake, fixtureGrant("21111111111", "51"))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	b, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.ImportSave(ctx, b.ID)
	if !errors.Is(err, ErrSaveFormat) {
		t.Fatalf("missing account identity must not be derived from the public profile: %v", err)
	}
	if n, err := svc.store.CountSaveImports(t.Context()); err != nil || n != 0 {
		t.Fatalf("an unidentified save was committed: count=%d err=%v", n, err)
	}
}

func TestFailedImportPreservesCurrentSnapshot(t *testing.T) {
	fake := &fakeProvider{saveGzip: gzipJSON(t, map[string]any{
		"_player": map[string]any{"_profileId": 51, "_memberCards": []any{}},
	})}
	svc, _ := newTestService(t, fake, fixtureGrant("21111111111", "51"))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	b, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	first, err := svc.ImportSave(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range [][]byte{
		[]byte("invalid gzip"),
		gzipJSON(t, map[string]any{"_player": map[string]any{"_profileId": 52, "_memberCards": []any{}}}),
	} {
		fake.saveGzip = invalid
		if _, err := svc.ImportSave(ctx, b.ID); !errors.Is(err, ErrSaveFormat) {
			t.Fatalf("expected import to fail: %v", err)
		}
		current, err := svc.Inventory(ctx, b.ID)
		if err != nil || current.SHA256 != first.SHA256 || current.SaveRevision != first.SaveRevision {
			t.Errorf("failed import replaced the eligible snapshot: %v", err)
		}
	}
}

func TestPrivateDownloadErrorsAreDistinctAndRedacted(t *testing.T) {
	grant := fixtureGrant("21111111111", "51")
	fake := &fakeProvider{profileJSON: []byte(`{"playerProfile":{"id":"synthetic"}}`)}
	svc, _ := newTestService(t, fake, grant)
	ctx := WithRequestScope(t.Context(), fixtureScope)
	b, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", grant.Subject.ProfileID)
	if err != nil {
		t.Fatal(err)
	}
	const internal = "synthetic-upstream-diagnostic"
	for _, tc := range []struct {
		input  error
		status int
		code   string
		after  time.Duration
	}{
		{&upstream.Error{Status: 429, Message: internal, RetryAfter: 7 * time.Second}, 429, "save_rate_limited", 7 * time.Second},
		{&upstream.Error{Code: "timeout", Message: internal}, 504, "save_timeout", 0},
		{&upstream.Error{Status: 404, Message: internal}, 404, "save_unavailable", 0},
		{errors.New(internal), 502, "save_unavailable", 0},
	} {
		fake.err = tc.input
		_, err := svc.ImportSave(ctx, b.ID)
		var got *upstream.Error
		if !errors.As(err, &got) || got.Status != tc.status || got.Code != tc.code || got.RetryAfter != tc.after || strings.Contains(got.Message, internal) {
			t.Errorf("unexpected private failure; want %d %s", tc.status, tc.code)
		}
	}
}

type pausedSaveProvider struct {
	upstream.Provider
	started chan struct{}
	release chan struct{}
}

func (p pausedSaveProvider) Save(ctx context.Context, server, profileID string) ([]byte, error) {
	close(p.started)
	select {
	case <-p.release:
		return p.Provider.Save(ctx, server, profileID)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestInFlightImportRequiresCurrentBinding(t *testing.T) {
	for _, change := range []string{"unbind", "rebind", "revoke"} {
		t.Run(change, func(t *testing.T) {
			fake := &fakeProvider{
				profileJSON: []byte(`{"playerProfile":{"id":"public-player","name":"Public"}}`),
				saveGzip:    gzipJSON(t, map[string]any{"_player": map[string]any{"_profileId": 51, "_memberCards": []any{}}}),
			}
			first, second := fixtureGrant("21111111111", "51"), fixtureGrant("22222222222", "52")
			var revoked atomic.Bool
			verifier := fixtureVerifierFunc(func(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
				if !revoked.Load() && subject == first.Subject {
					return first, nil
				}
				if subject == second.Subject {
					return second, nil
				}
				return model.SaveOwnerGrant{}, ErrProofRequired
			})
			svc := newFixtureService(t, testConfig(t), fake, verifier)
			ctx, cancel := context.WithTimeout(WithRequestScope(t.Context(), fixtureScope), 5*time.Second)
			defer cancel()
			b, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", first.Subject.ProfileID)
			if err != nil {
				t.Fatal(err)
			}
			p := pausedSaveProvider{fake, make(chan struct{}), make(chan struct{})}
			svc.upstream = p
			done := make(chan error, 1)
			go func() { _, err := svc.ImportSave(ctx, b.ID); done <- err }()
			select {
			case <-p.started:
			case <-ctx.Done():
				t.Fatal("save request did not start")
			}
			var wantProfile string
			switch change {
			case "unbind":
				err = svc.DeleteBinding(ctx, b.ID)
			case "rebind":
				// Simulate deleting the in-flight binding and binding a new profile.
				wantProfile = second.Subject.ProfileID
				if err = svc.DeleteBinding(ctx, b.ID); err == nil {
					_, err = svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", wantProfile)
				}
			case "revoke":
				wantProfile = first.Subject.ProfileID
				revoked.Store(true)
			}
			close(p.release)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if !errors.Is(err, ErrProofRequired) {
					t.Errorf("stale import did not fail closed: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("save request did not return")
			}
			if wantProfile == "" {
				if _, err := svc.GetBinding(ctx, b.ID); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("unbind did not persist: %v", err)
				}
			} else if change == "rebind" {
				if _, err := svc.GetBinding(ctx, b.ID); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("old binding %d still exists after rebind replacement: %v", b.ID, err)
				}
			} else if current, err := svc.GetBinding(ctx, b.ID); err != nil || current.ProfileID != wantProfile {
				t.Errorf("rebind did not persist: %v", err)
			}
			if n, err := svc.store.CountSaveImports(ctx); err != nil || n != 0 {
				t.Errorf("a stale request committed a snapshot: count=%d, err=%v", n, err)
			}
		})
	}
}

func TestCanonicalQQBindingUsesLegacyProofPlatform(t *testing.T) {
	const profile = "21111111118"
	const legacyPlatform = "bot:df317a28b36e35c7d75a79d881f0"
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"public-player","name":"Public"}}`),
		saveGzip: gzipJSON(t, map[string]any{"_player": map[string]any{
			"_profileId": 21111111118, "_name": "Save", "_memberCards": []any{},
		}}),
	}
	grant := model.SaveOwnerGrant{
		Subject: model.SaveOwnerSubject{AppID: fixtureApp, Platform: legacyPlatform,
			Sender: "1000000001", Region: "tw", ProfileID: profile},
		DownloadAccountID: profile, ProofVersion: "legacy-proof",
	}
	svc, _ := newTestService(t, fake, grant)
	ctx := WithRequestScope(t.Context(), model.RequestScope{
		Platform: model.CanonicalQQPlatform, Sender: "1000000001", Region: "tw", Audience: "private",
	})
	binding, err := svc.CreateBinding(ctx, model.CanonicalQQPlatform, "1000000001", "tw", profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.store.SetBindingProofPlatform(ctx, binding.ID, legacyPlatform); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, binding.ID); err != nil {
		t.Fatalf("canonical binding with legacy proof platform failed: %v", err)
	}
	if _, err := svc.SaveProgression(ctx, binding.ID, false, false); err != nil {
		t.Fatalf("progression with legacy proof platform failed: %v", err)
	}
}
