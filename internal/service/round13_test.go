package service

import (
	"bytes"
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
	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/secret"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

func TestArenaLookupRejectsOversizedRowsAndCardsBeforeMaterializing(t *testing.T) {
	self := arenaRowJSON(50, 950, "21111111111", "self")
	search := `{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","observedAtMs":1000,"row":` + self + `}`

	cases := map[string]string{
		"too many minimal rows": func() string {
			var b []byte
			b = append(b, `{"region":"tw","seasonId":"2","bandId":"1","rows":[`...)
			for i := 0; i < 20000; i++ {
				if i > 0 {
					b = append(b, ',')
				}
				b = append(b, "{}"...)
			}
			b = append(b, `]}`...)
			return string(b)
		}(),
		"window row too many cards": func() string {
			row := `{"rank":50,"profileId":"21111111111","cards":[` + repeatJSON("{}", 17) + `]}`
			return `{"region":"tw","seasonId":"2","bandId":"1","rows":[` + row + `]}`
		}(),
	}
	for name, window := range cases {
		t.Run(name, func(t *testing.T) {
			lookup := &fakeArenaLookup{searchJSON: search, windowJSON: window}
			svc, _ := newTestService(t, &fakeProvider{})
			svc.SetArenaLookup(lookup)
			_, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111", 49)
			var upstreamErr *upstream.Error
			if !errors.As(err, &upstreamErr) || upstreamErr.Code != "arena_lookup_invalid_response" {
				t.Fatalf("error = %#v (%v), want arena_lookup_invalid_response", upstreamErr, err)
			}
		})
	}

	t.Run("search row too many cards", func(t *testing.T) {
		badSelf := `{"rank":50,"profileId":"21111111111","cards":[` + repeatJSON("{}", 17) + `]}`
		lookup := &fakeArenaLookup{
			searchJSON: `{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","observedAtMs":1000,"row":` + badSelf + `}`,
		}
		svc, _ := newTestService(t, &fakeProvider{})
		svc.SetArenaLookup(lookup)
		_, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111", 49)
		var upstreamErr *upstream.Error
		if !errors.As(err, &upstreamErr) || upstreamErr.Code != "arena_lookup_invalid_response" {
			t.Fatalf("error = %#v (%v), want arena_lookup_invalid_response", upstreamErr, err)
		}
	})
}

func repeatJSON(item string, count int) string {
	if count <= 0 {
		return ""
	}
	out := item
	for i := 1; i < count; i++ {
		out += "," + item
	}
	return out
}

func TestDeckCatalogDoesNotCacheDegradedMetadata(t *testing.T) {
	var hits atomic.Int64
	var ready atomic.Bool
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if ready.Load() {
			_, _ = io.WriteString(w, `{"metadataReady":true,"events":[],"musics":[{"id":1}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"metadataReady":false,"events":[],"musics":[{"id":1}]}`)
	}))
	defer worker.Close()
	cfg := testConfig(t)
	cfg.HaneokaWorkerURL = worker.URL
	svc := newTestServiceWithConfig(t, cfg, &fakeProvider{})

	for i := 0; i < 2; i++ {
		body, err := svc.DeckCatalog(context.Background(), "tw")
		if err != nil || !bytes.Contains(body, []byte(`"metadataReady":false`)) {
			t.Fatalf("degraded call %d body=%s err=%v", i, body, err)
		}
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("degraded catalog worker hits = %d, want 2 (must not cache)", got)
	}
	ready.Store(true)
	first, err := svc.DeckCatalog(context.Background(), "tw")
	if err != nil || !bytes.Contains(first, []byte(`"metadataReady":true`)) {
		t.Fatalf("ready call body=%s err=%v", first, err)
	}
	second, err := svc.DeckCatalog(context.Background(), "tw")
	if err != nil || !bytes.Contains(second, []byte(`"metadataReady":true`)) {
		t.Fatalf("cached ready call body=%s err=%v", second, err)
	}
	if got := hits.Load(); got != 3 {
		t.Fatalf("ready catalog worker hits = %d, want 3 (one fetch then cache)", got)
	}
}

type failingGetBindingStore struct {
	Store
	getErr  error
	deletes atomic.Int64
}

func (s *failingGetBindingStore) GetBinding(ctx context.Context, id int64) (model.Binding, error) {
	return model.Binding{}, s.getErr
}

func (s *failingGetBindingStore) DeleteBindingWithPromotion(ctx context.Context, id int64, scope *model.RequestScope) (int64, error) {
	s.deletes.Add(1)
	return 0, nil
}

func TestUnscopedDeleteBindingPropagatesGetBindingErrorWithoutDeleting(t *testing.T) {
	cfg := testConfig(t)
	realStore, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = realStore.Close() })
	box, err := secret.New("", filepath.Join(cfg.DataDir, "save.key"))
	if err != nil {
		t.Fatal(err)
	}
	readErr := errors.New("transient binding read failure")
	fakeStore := &failingGetBindingStore{Store: realStore, getErr: readErr}
	svc := NewWithSaveOwnerVerifier(cfg, fakeStore, cache.New(realStore), box, &fakeProvider{}, nil)
	t.Cleanup(svc.Close)
	if _, err := svc.DeleteBindingWithPromotion(context.Background(), 1); !errors.Is(err, readErr) {
		t.Fatalf("delete error = %v, want %v", err, readErr)
	}
	if fakeStore.deletes.Load() != 0 {
		t.Fatalf("delete mutated store despite GetBinding error")
	}
}

func TestKeyedLockContextCancellationAndDeletePromptReturn(t *testing.T) {
	var locker keyedLocker
	unlock := locker.lock("same")
	ctx, cancel := context.WithCancel(context.Background())
	waitDone := make(chan error, 1)
	go func() {
		_, err := locker.lockContext(ctx, "same")
		waitDone <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-waitDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("lockContext error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("lockContext did not honor context cancellation")
	}
	unlock()

	cfg := testConfig(t)
	cfg.OwnerVerifierMode = "starmoe"
	cfg.OpenPlatformAppKey = "fixture-app-key"
	provider := &blockingLinkProvider{
		fakeProvider: &fakeProvider{},
		started:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	svc := newBlockingLinkService(t, cfg, provider)
	scope := model.RequestScope{Platform: fixtureBot, Sender: fixtureSender, Region: "tw", Audience: "private"}
	privateCtx := WithRequestScope(t.Context(), scope)
	binding, err := svc.CreateBinding(privateCtx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	linkScope := model.RequestScope{Platform: fixtureBot, Sender: fixtureSender, Audience: "private"}
	linkCtx := WithRequestScope(t.Context(), linkScope)
	startDone := make(chan error, 1)
	go func() {
		_, err := svc.StartBindingLink(linkCtx)
		startDone <- err
	}()
	<-provider.started

	deleteCtx, cancelDelete := context.WithCancel(privateCtx)
	deleteDone := make(chan error, 1)
	go func() {
		_, err := svc.DeleteBindingWithPromotion(deleteCtx, binding.ID)
		deleteDone <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancelDelete()
	select {
	case err := <-deleteDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("delete error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("delete did not return promptly when its context was canceled")
	}
	if _, err := svc.GetBinding(context.Background(), binding.ID); err != nil {
		t.Fatalf("canceled delete removed the binding: %v", err)
	}
	close(provider.release)
	if err := <-startDone; err != nil {
		t.Fatalf("start after release: %v", err)
	}
}
