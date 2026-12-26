package cache

import (
	"context"
	"sync"
	"testing"
	"time"
)

type r15CancelPurgeBackend struct {
	*fakeBackend
	cancelCaller func()
}

func (b *r15CancelPurgeBackend) CacheDeletePrefix(ctx context.Context, prefix string) (int64, error) {
	// Simulate admin client disconnecting right before the SQLite L2 delete runs.
	b.cancelCaller()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return b.fakeBackend.CacheDeletePrefix(ctx, prefix)
}

func TestRound15PurgePrefixSurvivesCallerDisconnect(t *testing.T) {
	fb := newFakeBackend()
	ctx, cancel := context.WithCancel(context.Background())
	b := &r15CancelPurgeBackend{fakeBackend: fb, cancelCaller: cancel}
	c := New(b)
	defer c.Close()

	loaderCalls := 0
	loader := func(context.Context) ([]byte, error) {
		loaderCalls++
		return []byte(`{"v":` + string(rune('0'+loaderCalls)) + `}`), nil
	}
	if _, err := c.FetchJSON(context.Background(), "profile:tw:1", time.Minute, loader); err != nil {
		t.Fatal(err)
	}
	if loaderCalls != 1 {
		t.Fatalf("expected initial loader call, got %d", loaderCalls)
	}

	if _, err := c.PurgePrefix(ctx, "profile:"); err != nil {
		t.Fatalf("PurgePrefix failed when caller disconnected mid-delete: %v", err)
	}

	// After purge, L2 must not serve the pre-purge row even with a fresh caller.
	got, err := c.FetchJSON(context.Background(), "profile:tw:1", time.Minute, loader)
	if err != nil {
		t.Fatal(err)
	}
	if loaderCalls != 2 || string(got) != `{"v":2}` {
		t.Fatalf("stale L2 survived purge: loaderCalls=%d got=%s", loaderCalls, string(got))
	}
}

func TestRound15DistinctFlightStormBounded(t *testing.T) {
	// Default flight admission bound is 256 concurrent distinct new-key fills.
	const limit = 256
	c := New(newFakeBackend())
	defer c.Close()

	startedCh := make(chan string, 1024)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseFn()

	loader := func(key string) func(context.Context) ([]byte, error) {
		return func(ctx context.Context) ([]byte, error) {
			startedCh <- key
			select {
			case <-release:
				return []byte(`{"k":"` + key + `"}`), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}

	resCh := make(chan error, limit)
	for i := 0; i < limit; i++ {
		key := "storm-key-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		go func(k string) {
			_, err := c.FetchJSON(context.Background(), k, time.Minute, loader(k))
			resCh <- err
		}(key)
	}
	for i := 0; i < limit; i++ {
		select {
		case <-startedCh:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d/%d flights started", i, limit)
		}
	}

	// While all slots are occupied, a second waiter joining an existing flight
	// must still be coalesced rather than rejected or given a new loader run.
	joinKey := "storm-key-aa"
	joinDone := make(chan error, 1)
	joinPayload := make(chan string, 1)
	go func() {
		p, err := c.FetchJSON(context.Background(), joinKey, time.Minute, func(context.Context) ([]byte, error) {
			return []byte(`{"unexpected":true}`), nil
		})
		joinPayload <- string(p)
		joinDone <- err
	}()
	select {
	case err := <-joinDone:
		t.Fatalf("coalesced waiter completed before release (err=%v)", err)
	case <-time.After(50 * time.Millisecond):
	}

	// A brand-new distinct key above the flight bound must be shed with an error
	// instead of spawning yet another detached flight goroutine.
	overCtx, overCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer overCancel()
	overDone := make(chan error, 1)
	go func() {
		_, err := c.FetchJSON(overCtx, "storm-key-overflow-new", time.Minute, loader("storm-key-overflow-new"))
		overDone <- err
	}()

	select {
	case extraKey := <-startedCh:
		t.Fatalf("distinct flight storm exceeded bound %d: new flight started for %q", limit, extraKey)
	case err := <-overDone:
		if err == nil {
			t.Fatal("expected overload error above flight bound, got nil")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for flight overload decision")
	}

	releaseFn()
	select {
	case err := <-joinDone:
		if err != nil || <-joinPayload != `{"k":"storm-key-aa"}` {
			t.Fatalf("coalesced waiter got wrong result: err=%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("coalesced waiter did not finish after release")
	}
	for i := 0; i < limit; i++ {
		select {
		case err := <-resCh:
			if err != nil {
				t.Fatalf("initial flight failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("initial flight did not finish after release")
		}
	}
}
