package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestAcquireSaveOpWaitsAndHonorsCancellation(t *testing.T) {
	svc := &Service{saveOps: make(chan struct{}, 1)}
	release, err := svc.acquireSaveOp(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := svc.acquireSaveOp(waitCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second acquisition error=%v, want deadline exceeded", err)
	}
	release()
	release2, err := svc.acquireSaveOp(context.Background())
	if err != nil {
		t.Fatalf("slot was not released: %v", err)
	}
	release2()
}

func TestImportSaveUsesGlobalSaveOperationLimiter(t *testing.T) {
	archive, _ := saveArchive(t, "Limited", 101)
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"public-player","name":"Public"}}`),
		saveGzip:    archive,
	}
	fake.saveHook = func(ctx context.Context, _, _ string) ([]byte, error) {
		if calls.Add(1) == 1 {
			close(firstStarted)
			select {
			case <-releaseFirst:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return archive, nil
	}
	g1 := fixtureGrant("21111111111", "51")
	g2 := fixtureGrant("21111111112", "51")
	svc, _ := newTestService(t, fake, g1, g2)
	svc.saveOps = make(chan struct{}, 1)
	ctx := WithRequestScope(t.Context(), fixtureScope)
	b1, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111112")
	if err != nil {
		t.Fatal(err)
	}

	firstDone := make(chan error, 1)
	go func() {
		_, err := svc.ImportSave(ctx, b1.ID)
		firstDone <- err
	}()
	<-firstStarted

	secondCtx, cancelSecond := context.WithTimeout(ctx, 5*time.Second)
	defer cancelSecond()
	secondDone := make(chan error, 1)
	go func() {
		_, err := svc.ImportSave(secondCtx, b2.ID)
		secondDone <- err
	}()
	select {
	case err := <-secondDone:
		t.Fatalf("second import bypassed the save limiter: err=%v providerCalls=%d", err, calls.Load())
	case <-time.After(100 * time.Millisecond):
	}
	if calls.Load() != 1 {
		t.Fatalf("second import reached the provider while the slot was held: calls=%d", calls.Load())
	}
	cancelSecond()
	if err := <-secondDone; !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled waiter error=%v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("canceled waiter reached the provider: calls=%d", calls.Load())
	}

	close(releaseFirst)
	if err := <-firstDone; err != nil {
		t.Fatalf("first import failed: %v", err)
	}
	summary, err := svc.ImportSave(ctx, b2.ID)
	if err != nil || summary.BindingID != b2.ID {
		t.Fatalf("post-release import: summary=%+v err=%v", summary, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("provider calls=%d, want 2", calls.Load())
	}
}
