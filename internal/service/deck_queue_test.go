package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"hotarubot/ournotes-cloud/internal/cache"
	"hotarubot/ournotes-cloud/internal/config"
	"hotarubot/ournotes-cloud/internal/secret"
	"hotarubot/ournotes-cloud/internal/store"
	"hotarubot/ournotes-cloud/internal/upstream"
)

func newTestServiceWithConfig(t *testing.T, cfg config.Config, fake *fakeProvider) *Service {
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
	svc := New(cfg, st, cache.New(st), box, fake)
	t.Cleanup(svc.Close)
	return svc
}

func TestDeckWorkerRejectsPreviousBindingGeneration(t *testing.T) {
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"public-player"}}`),
		saveGzip:    gzipJSON(t, map[string]any{"_player": map[string]any{"_profileId": 51, "_memberCards": []any{}}}),
	}
	svc, _ := newTestService(t, fake)
	ctx := t.Context()
	first, err := svc.CreateBinding(ctx, "test", "sender", "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	job, err := svc.CreateDeckJob(ctx, first.ID, 42, 7, "expert", nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.CreateBinding(ctx, "test", "sender", "tw", "22222222222")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	svc.runDeckJob(deckTask{jobID: job.ID, binding: first, eventID: 42, songID: 7, difficulty: "expert"})
	stored, err := svc.DeckJob(ctx, job.ID)
	if err != nil || stored.Status != "failed" || stored.Error != "cannot read inventory: not found" {
		t.Fatalf("worker consumed a snapshot for the replacement binding: %v", err)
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

	svc := newTestServiceWithConfig(t, cfg, fake)
	ctx := context.Background()
	binding, err := svc.CreateBinding(ctx, "qq", "user-1", "tw", "21111111111")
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
}
