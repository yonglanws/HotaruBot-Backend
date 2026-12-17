package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/secret"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

const fixtureApp = "fixture-app"
const fixtureBot = "bot:0123456789abcdef0123456789ab"
const fixtureSender = "sender"

var fixtureScope = model.RequestScope{Platform: fixtureBot, Sender: fixtureSender, Region: "tw", Audience: "private"}

func fixtureGrant(profile, account string) model.SaveOwnerGrant {
	return model.SaveOwnerGrant{Subject: model.SaveOwnerSubject{AppID: fixtureApp, Platform: fixtureBot,
		Sender: fixtureSender, Region: "tw", ProfileID: profile}, DownloadAccountID: account, ProofVersion: "fixture-1"}
}

type fixtureVerifierFunc func(context.Context, model.SaveOwnerSubject) (model.SaveOwnerGrant, error)

func (f fixtureVerifierFunc) VerifySaveOwner(ctx context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
	return f(ctx, subject)
}

func newTestServiceWithConfig(t *testing.T, cfg config.Config, fake *fakeProvider, grants ...model.SaveOwnerGrant) *Service {
	t.Helper()
	var verifier SaveOwnerVerifier
	if len(grants) > 0 {
		verifier = fixtureVerifierFunc(func(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
			for _, grant := range grants {
				if grant.Subject == subject {
					return grant, nil
				}
			}
			return model.SaveOwnerGrant{}, ErrProofRequired
		})
	}
	return newFixtureService(t, cfg, fake, verifier)
}

func newFixtureService(t *testing.T, cfg config.Config, fake *fakeProvider, verifier SaveOwnerVerifier) *Service {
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
	svc := NewWithSaveOwnerVerifier(cfg, st, cache.New(st), box, fake, verifier)
	t.Cleanup(svc.Close)
	return svc
}

type observedBlobStore struct {
	Store
	reads atomic.Int64
}

func (s *observedBlobStore) GetSaveImport(ctx context.Context, snapshot model.SaveSnapshot) ([]byte, model.InventorySummary, error) {
	s.reads.Add(1)
	return s.Store.GetSaveImport(ctx, snapshot)
}

func TestDeckWorkerRejectsOldAuthorization(t *testing.T) {
	for _, change := range []string{"rebind", "refresh", "revoke", "unbind", "stale job metadata"} {
		t.Run(change, func(t *testing.T) {
			first, second := fixtureGrant("21111111111", "51"), fixtureGrant("22222222222", "51")
			fake := &fakeProvider{profileJSON: []byte(`{"playerProfile":{"id":"public-player"}}`),
				saveGzip: gzipJSON(t, map[string]any{"_player": map[string]any{"_profileId": 51, "_memberCards": []any{}}})}
			var revoked atomic.Bool
			verifier := fixtureVerifierFunc(func(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
				for _, grant := range []model.SaveOwnerGrant{first, second} {
					if !revoked.Load() && subject == grant.Subject {
						return grant, nil
					}
				}
				return model.SaveOwnerGrant{}, ErrProofRequired
			})
			var workerCalls atomic.Int64
			entered, release := make(chan struct{}), make(chan struct{})
			worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if workerCalls.Add(1) == 1 {
					close(entered)
				}
				select {
				case <-release:
					_, _ = io.WriteString(w, `{"status":"ok","result":{"teams":[{"power":123}]}}`)
				case <-r.Context().Done():
				}
			}))
			defer worker.Close()
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			cfg := testConfig(t)
			cfg.HaneokaWorkerURL = worker.URL
			svc := newFixtureService(t, cfg, fake, verifier)
			st := svc.store.(*store.Store)
			observed := &observedBlobStore{Store: st}
			svc.store = observed
			ctx, cancel := context.WithTimeout(WithRequestScope(t.Context(), fixtureScope), 5*time.Second)
			defer cancel()
			binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", first.Subject.ProfileID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.ImportSave(ctx, binding.ID); err != nil {
				t.Fatal(err)
			}
			running, err := svc.CreateDeckJob(ctx, binding.ID, 42, 7, "expert", nil)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("worker did not receive the current snapshot")
			}
			queued, err := svc.CreateDeckJob(ctx, binding.ID, 42, 7, "expert", nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := observed.reads.Load(); got != 1 {
				t.Fatalf("queue entry read a save BLOB: got %d total reads, want one worker read", got)
			}
			switch change {
			case "rebind":
				if _, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", second.Subject.ProfileID); err != nil {
					t.Fatal(err)
				}
				fallthrough
			case "refresh":
				if _, err := svc.ImportSave(ctx, binding.ID); err != nil {
					t.Fatal(err)
				}
			case "revoke":
				revoked.Store(true)
			case "unbind":
				if err := svc.DeleteBinding(ctx, binding.ID); err != nil {
					t.Fatal(err)
				}
			case "stale job metadata":
				// The save still authorizes the actor. A stale persisted job pin
				// alone must prevent the queued task from consuming that save.
				if _, err := st.DB().ExecContext(ctx, `UPDATE deck_jobs SET snapshot_version=0 WHERE id IN (?,?)`, running.ID, queued.ID); err != nil {
					t.Fatal(err)
				}
			}
			for _, job := range []model.DeckJob{running, queued} {
				if _, err := svc.DeckJob(ctx, job.ID); !errors.Is(err, ErrProofRequired) {
					t.Fatalf("stale job lookup did not fail closed: %v", err)
				}
			}
			close(release)
			for svc.deckRuns.Load() != 2 {
				select {
				case <-ctx.Done():
					t.Fatal("worker did not finish both tasks")
				case <-time.After(5 * time.Millisecond):
				}
			}
			if observed.reads.Load() != 1 || workerCalls.Load() != 1 {
				t.Fatalf("stale queued task loaded or sent private data")
			}
			for _, job := range []model.DeckJob{running, queued} {
				var count int
				if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM deck_jobs WHERE id=?`, job.ID).Scan(&count); err != nil {
					t.Fatalf("count stale job: %v", err)
				}
				if count == 0 {
					// Unbinding deletes the job row outright; no worker output
					// could have been persisted.
					continue
				}
				var status, result string
				if err := st.DB().QueryRowContext(ctx, `SELECT status,result_json FROM deck_jobs WHERE id=?`, job.ID).Scan(&status, &result); err != nil || status != "failed" || result != "" {
					t.Fatalf("stale worker output was not discarded: status=%q err=%v", status, err)
				}
			}
		})
	}
}

func TestDeckQueueFullReturns429(t *testing.T) {
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111111","name":"Test"}}`),
		saveGzip: gzipJSON(t, map[string]any{
			"_player": map[string]any{"_profileId": 21111111111, "_memberCards": []any{map[string]any{"_masterId": 1}}},
		}),
	}
	cfg := testConfig(t)
	cfg.DeckMaxConcurrent = 1
	cfg.DeckQueueSize = 1

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	defer worker.Close()
	defer close(release)
	cfg.HaneokaWorkerURL = worker.URL

	svc := newTestServiceWithConfig(t, cfg, fake, fixtureGrant("21111111111", "21111111111"))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, binding.ID); err != nil {
		t.Fatal(err)
	}

	// Job 1 is picked up by the only worker and blocks inside the fake worker.
	if _, err := svc.CreateDeckJob(ctx, binding.ID, 42, 7, "expert", nil); err != nil {
		t.Fatalf("first job: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("deck worker never called the fake worker")
	}

	// Job 2 fills the single queue slot.
	if _, err := svc.CreateDeckJob(ctx, binding.ID, 42, 7, "expert", nil); err != nil {
		t.Fatalf("second job: %v", err)
	}
	status, err := svc.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.DeckQueueCap != 1 || status.DeckQueueDepth != 1 || status.DeckActive != 1 {
		t.Fatalf("unexpected deck status: %+v", status)
	}

	// Job 3 finds the queue full and must be rejected with 429.
	_, err = svc.CreateDeckJob(ctx, binding.ID, 42, 7, "expert", nil)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("expected upstream.Error, got %v", err)
	}
	if upstreamErr.Status != http.StatusTooManyRequests || upstreamErr.Code != "deck_queue_full" {
		t.Fatalf("unexpected error: %+v", upstreamErr)
	}
	if upstreamErr.RetryAfter <= 0 {
		t.Fatalf("expected RetryAfter, got %v", upstreamErr.RetryAfter)
	}
	svc.Close()
}

func TestDeckPerSenderPendingLimit(t *testing.T) {
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111111","name":"Test"}}`),
		saveGzip: gzipJSON(t, map[string]any{
			"_player": map[string]any{"_profileId": 21111111111, "_memberCards": []any{map[string]any{"_masterId": 1}}},
		}),
	}
	cfg := testConfig(t)
	cfg.DeckMaxConcurrent = 1
	cfg.DeckQueueSize = 4
	cfg.DeckMaxPendingPerUser = 1
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	defer worker.Close()
	defer close(release)
	cfg.HaneokaWorkerURL = worker.URL
	svc := newTestServiceWithConfig(t, cfg, fake, fixtureGrant("21111111111", "21111111111"))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, binding.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateDeckJob(ctx, binding.ID, 42, 7, "expert", nil); err != nil {
		t.Fatalf("first job: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("deck worker never called the fake worker")
	}
	_, err = svc.CreateDeckJob(ctx, binding.ID, 42, 7, "expert", nil)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("expected upstream.Error, got %v", err)
	}
	if upstreamErr.Status != http.StatusTooManyRequests || upstreamErr.Code != "deck_user_limit" || upstreamErr.RetryAfter <= 0 {
		t.Fatalf("unexpected per-sender limit error: %+v", upstreamErr)
	}
	svc.Close()
}

func TestDeckWorkerRunsWithGroupScopeForVerifiedSender(t *testing.T) {
	grant := fixtureGrant("21111111111", "21111111111")
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111111","name":"Test"}}`),
		saveGzip: gzipJSON(t, map[string]any{
			"_player": map[string]any{"_profileId": 21111111111, "_memberCards": []any{map[string]any{"_masterId": 1}}},
		}),
	}
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok","result":{"teams":[{"power":123}]}}`)
	}))
	defer worker.Close()
	cfg := testConfig(t)
	cfg.HaneokaWorkerURL = worker.URL
	svc := newTestServiceWithConfig(t, cfg, fake, grant)

	privateCtx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(privateCtx, fixtureBot, fixtureSender, "tw", grant.Subject.ProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(privateCtx, binding.ID); err != nil {
		t.Fatal(err)
	}

	groupCtx := WithRequestScope(t.Context(), model.RequestScope{
		Platform: fixtureBot, Sender: fixtureSender, Region: "tw", Audience: "group",
	})
	job, err := svc.CreateDeckJob(groupCtx, binding.ID, 42, 7, "expert", nil)
	if err != nil {
		t.Fatalf("group deck job: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		current, err := svc.DeckJob(groupCtx, job.ID)
		if err != nil {
			t.Fatalf("group deck lookup: %v", err)
		}
		if current.Status == "done" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("group deck job did not finish: %+v", current)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := svc.ImportSave(groupCtx, binding.ID); !errors.Is(err, ErrProofRequired) {
		t.Fatalf("group import must stay private-only: %v", err)
	}
	if _, err := svc.Inventory(groupCtx, binding.ID); !errors.Is(err, ErrProofRequired) {
		t.Fatalf("group inventory must stay private-only: %v", err)
	}
	if _, err := svc.SaveProgression(groupCtx, binding.ID, false, false); err != nil {
		t.Fatalf("group progression for own profile card must succeed: %v", err)
	}
}

func TestDeckJobLookupVerifiesOwnerOnce(t *testing.T) {
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"public-player"}}`),
		saveGzip: gzipJSON(t, map[string]any{
			"_player": map[string]any{"_profileId": 51, "_memberCards": []any{}},
		}),
	}
	grant := fixtureGrant("21111111111", "51")
	var calls atomic.Int64
	verifier := fixtureVerifierFunc(func(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		if subject == grant.Subject {
			calls.Add(1)
			return grant, nil
		}
		return model.SaveOwnerGrant{}, ErrProofRequired
	})
	svc := newFixtureService(t, testConfig(t), fake, verifier)
	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, binding.ID); err != nil {
		t.Fatal(err)
	}
	job, err := svc.CreateDeckJob(ctx, binding.ID, 42, 0, "expert", nil)
	if err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	if _, err := svc.DeckJob(ctx, job.ID); err != nil {
		t.Fatalf("deck job lookup: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("deck job poll verified owner %d times, want 1", got)
	}
}
