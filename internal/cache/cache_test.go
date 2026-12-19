package cache

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type fakeBackend struct {
	mu      sync.Mutex
	entries map[string]fakeItem
	gets    int
	sets    int
}

type fakeItem struct {
	payload     []byte
	contentType string
	expiresAt   time.Time
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{entries: make(map[string]fakeItem)}
}

func (f *fakeBackend) CacheGet(_ context.Context, key string) ([]byte, string, time.Time, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	item, ok := f.entries[key]
	if !ok || !time.Now().Before(item.expiresAt) {
		return nil, "", time.Time{}, false, nil
	}
	return item.payload, item.contentType, item.expiresAt, true, nil
}

func (f *fakeBackend) CacheSet(_ context.Context, key string, payload []byte, contentType string, ttl time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets++
	f.entries[key] = fakeItem{payload: payload, contentType: contentType, expiresAt: time.Now().Add(ttl)}
	return nil
}

func (f *fakeBackend) CacheDeletePrefix(_ context.Context, prefix string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for k := range f.entries {
		if strings.HasPrefix(k, prefix) {
			delete(f.entries, k)
			n++
		}
	}
	return n, nil
}

func (f *fakeBackend) CachePurgeExpired(_ context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	now := time.Now()
	for k, v := range f.entries {
		if !now.Before(v.expiresAt) {
			delete(f.entries, k)
			n++
		}
	}
	return n, nil
}

func (f *fakeBackend) CacheCount(_ context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.entries), nil
}

func TestCacheMemoryHitAndPurgePrefix(t *testing.T) {
	ctx := context.Background()
	backend := newFakeBackend()
	c := New(backend)

	loads := 0
	loader := func(context.Context) ([]byte, error) {
		loads++
		return []byte(`{"ok":true}`), nil
	}

	got1, err := c.FetchJSON(ctx, "ranking:tw:1:default", time.Minute, loader)
	if err != nil || string(got1) != `{"ok":true}` {
		t.Fatalf("first fetch failed: %v %s", err, got1)
	}
	got2, err := c.FetchJSON(ctx, "ranking:tw:1:default", time.Minute, loader)
	if err != nil || string(got2) != `{"ok":true}` {
		t.Fatalf("second fetch failed: %v %s", err, got2)
	}
	if loads != 1 {
		t.Fatalf("loads = %d, want 1", loads)
	}
	if backend.gets != 1 {
		t.Fatalf("backend gets = %d, want 1 (second call must hit L1 memory cache)", backend.gets)
	}
	stats := c.Stats()
	if stats.MemoryHits != 1 || stats.Misses != 1 || stats.MemoryEntries != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}

	deleted, err := c.PurgePrefix(ctx, "ranking:")
	if err != nil || deleted != 1 {
		t.Fatalf("purge prefix = %d, err=%v", deleted, err)
	}
	if _, err := c.FetchJSON(ctx, "ranking:tw:1:default", time.Minute, loader); err != nil {
		t.Fatal(err)
	}
	if loads != 2 {
		t.Fatalf("loads after purge = %d, want 2", loads)
	}
}

func TestCacheStoreHitKeepsRemainingTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := newFakeBackend()
		const key = "card:tw:1:1"
		expires := time.Now().Add(5 * time.Second)
		backend.entries[key] = fakeItem{payload: []byte("l2 object"), contentType: "image/webp", expiresAt: expires}
		c := New(backend)
		loads := 0
		loader := func(context.Context) ([]byte, error) {
			loads++
			return []byte("fresh object"), nil
		}

		if payload, contentType, err := c.FetchBytes(t.Context(), key, time.Hour, "image/png", loader); err != nil || string(payload) != "l2 object" || contentType != "image/webp" {
			t.Fatalf("L2 fetch = %q, %q, %v", payload, contentType, err)
		}
		if loads != 0 {
			t.Fatalf("loader ran %d times on an L2 hit", loads)
		}
		if elem := c.items[key]; elem == nil || !elem.Value.(*memEntry).expiresAt.Equal(expires) {
			t.Fatal("L1 did not keep the L2 expiration")
		}
		time.Sleep(time.Until(expires))
		if payload, contentType, err := c.FetchBytes(t.Context(), key, time.Hour, "image/png", loader); err != nil || string(payload) != "fresh object" || contentType != "image/png" || loads != 1 {
			t.Errorf("fetch at expiration = %q, %q, %v; loads=%d", payload, contentType, err, loads)
		}
	})
}

func TestCacheMemoryByteBudget(t *testing.T) {
	c := New(newFakeBackend())
	c.maxBytes = 10

	expires := time.Now().Add(time.Minute)
	c.memSet("a", []byte("12345"), "text/plain", expires)
	c.memSet("b", []byte("67890"), "text/plain", expires)
	c.memSet("c", []byte("abcde"), "text/plain", expires)

	if _, ok := c.items["a"]; ok {
		t.Fatal("oldest entry should be evicted when the byte budget is exceeded")
	}
	if _, ok := c.items["b"]; !ok {
		t.Fatal("second entry should remain")
	}
	if _, ok := c.items["c"]; !ok {
		t.Fatal("newest entry should remain")
	}
	if got := c.Stats().MemoryBytes; got != 10 {
		t.Fatalf("memory bytes = %d, want 10", got)
	}

	c.memSet("big", make([]byte, 11), "text/plain", expires)
	if _, ok := c.items["big"]; ok {
		t.Fatal("an item larger than the total budget must not be cached")
	}
}

func TestCacheConcurrentWaitersCancelIndependently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := New(newFakeBackend())
		lead, cancelLead := context.WithTimeout(t.Context(), time.Second)
		defer cancelLead()
		follower, cancelFollower := context.WithCancel(t.Context())
		defer cancelFollower()
		release := make(chan struct{})
		finishLoad := sync.OnceFunc(func() { close(release) })
		defer finishLoad()
		var loads atomic.Int32
		loader := func(ctx context.Context) ([]byte, error) {
			loads.Add(1)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				return []byte(`{"shared":true}`), nil
			}
		}

		const key = "ranking:line:tw:1"
		leadResult := startFetch(c, lead, key, loader)
		synctest.Wait()
		followerResult := startFetch(c, follower, key, loader)
		liveResult := startFetch(c, t.Context(), key, loader)
		synctest.Wait()
		cancelFollower()
		synctest.Wait()
		assertCanceledFetch(t, followerResult, context.Canceled)

		time.Sleep(time.Second) // only the lead waiter's own deadline expires
		synctest.Wait()
		assertCanceledFetch(t, leadResult, context.DeadlineExceeded)
		if len(liveResult) != 0 {
			t.Error("the live waiter completed before the shared load was released")
		}
		finishLoad()
		if got := <-liveResult; got.err != nil || got.payload != `{"shared":true}` {
			t.Errorf("live waiter got %+v, want the shared result", got)
		}
		if got := loads.Load(); got != 1 {
			t.Errorf("ran %d loads for the one active key, want 1", got)
		}
	})
}

func TestCacheLastWaiterCancelsAndDiscardsAbandonedResult(t *testing.T) {
	for _, timing := range []string{"during replacement load", "after replacement cached"} {
		t.Run(timing, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend := newFakeBackend()
				c := New(backend)
				caller, cancel := context.WithCancel(t.Context())
				defer cancel()
				const key = "profile:tw:1"
				oldContext := make(chan context.Context, 1)
				releaseOld := make(chan struct{})
				finishOld := sync.OnceFunc(func() { close(releaseOld) })
				defer finishOld()
				old := startFetch(c, caller, key, func(ctx context.Context) ([]byte, error) {
					oldContext <- ctx
					<-releaseOld // late success even after cancellation
					return []byte(`{"value":"old"}`), nil
				})
				loadCtx := <-oldContext
				cancel()
				synctest.Wait()
				assertCanceledFetch(t, old, context.Canceled)
				if !errors.Is(loadCtx.Err(), context.Canceled) {
					t.Errorf("abandoned loader context error = %v, want canceled", loadCtx.Err())
				}

				releaseFresh := make(chan struct{})
				finishFresh := sync.OnceFunc(func() { close(releaseFresh) })
				defer finishFresh()
				fresh := startFetch(c, t.Context(), key, func(context.Context) ([]byte, error) {
					<-releaseFresh
					return []byte(`{"value":"fresh"}`), nil
				})
				synctest.Wait()
				if timing == "during replacement load" {
					finishOld()
					synctest.Wait()
				}
				var extraLoads atomic.Int32
				late := startFetch(c, t.Context(), key, func(context.Context) ([]byte, error) {
					extraLoads.Add(1)
					return nil, errors.New("replacement should supply the result")
				})
				synctest.Wait()
				finishFresh()
				synctest.Wait()
				if len(fresh) == 0 || len(late) == 0 {
					t.Fatal("replacement callers still blocked on an abandoned load")
				}
				for _, result := range []<-chan fetchOutcome{fresh, late} {
					if got := <-result; got.err != nil || got.payload != `{"value":"fresh"}` {
						t.Errorf("replacement caller got %+v, want fresh result", got)
					}
				}
				finishOld()
				synctest.Wait()
				if extraLoads.Load() != 0 || backend.sets != 1 || string(backend.entries[key].payload) != `{"value":"fresh"}` {
					t.Errorf("abandoned load disturbed replacement: extra loads=%d, L2 writes=%d, cached=%q", extraLoads.Load(), backend.sets, backend.entries[key].payload)
				}
				if got, _, ok := c.memGet(key); !ok || string(got) != `{"value":"fresh"}` {
					t.Errorf("L1 = %q, want fresh result", got)
				}
			})
		})
	}
}

func TestCacheAcceptedFillSurvivesLastWaiterCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := &blockedCacheWrite{fakeBackend: newFakeBackend(), started: make(chan context.Context, 1), release: make(chan struct{})}
		c := New(backend)
		caller, cancel := context.WithCancel(t.Context())
		defer cancel()
		finishWrite := sync.OnceFunc(func() { close(backend.release) })
		defer finishWrite()
		const key = "profile:tw:1"
		first := startFetch(c, caller, key, func(context.Context) ([]byte, error) {
			return []byte(`{"accepted":true}`), nil
		})
		writeCtx := <-backend.started
		cancel()
		synctest.Wait()
		assertCanceledFetch(t, first, context.Canceled)
		if err := writeCtx.Err(); err != nil {
			t.Errorf("accepted cache write was canceled: %v", err)
		}
		next := startFetch(c, t.Context(), key, func(context.Context) ([]byte, error) {
			return nil, errors.New("started a new load during accepted cache fill")
		})
		synctest.Wait()
		finishWrite()
		if got := <-next; got.err != nil || got.payload != `{"accepted":true}` {
			t.Errorf("next waiter got %+v, want accepted result", got)
		}
		if backend.sets != 1 || string(backend.entries[key].payload) != `{"accepted":true}` {
			t.Errorf("accepted cache fill did not complete: L2 writes=%d, cached=%q", backend.sets, backend.entries[key].payload)
		}
	})
}

func TestCacheSharedLoadHasBoundedDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := New(newFakeBackend())
		released := make(chan struct{})
		defer close(released)
		deadline := make(chan time.Time, 1)
		const key = "deck-catalog:intl"
		start := time.Now()
		old := startFetch(c, t.Context(), key, func(ctx context.Context) ([]byte, error) {
			when, _ := ctx.Deadline()
			deadline <- when
			<-released // a non-cooperative loader must not indefinitely hold waiters
			return []byte(`{"late":true}`), nil
		})
		when := <-deadline
		if budget := when.Sub(start); budget <= 3*time.Minute || budget > 5*time.Minute {
			t.Errorf("load budget = %v, want a cap with headroom for the worker's 3m client timeout", budget)
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		assertCanceledFetch(t, old, context.DeadlineExceeded)
		fresh := startFetch(c, t.Context(), key, func(context.Context) ([]byte, error) {
			return []byte(`{"fresh":true}`), nil
		})
		synctest.Wait()
		select {
		case got := <-fresh:
			if got.err != nil || got.payload != `{"fresh":true}` {
				t.Errorf("replacement after cap got %+v, want a fresh load", got)
			}
		default:
			t.Error("expired load still owns the key")
		}
	})
}

func TestCacheCanceledCallDoesNotStartMiss(t *testing.T) {
	backend := newFakeBackend()
	c := New(backend)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := c.FetchJSON(ctx, "key", time.Minute, func(context.Context) ([]byte, error) {
		return nil, errors.New("unexpected loader invocation")
	})
	if !errors.Is(err, context.Canceled) || backend.gets != 0 {
		t.Fatalf("pre-canceled fetch = %v; L2 reads = %d, want canceled without L2 work", err, backend.gets)
	}
}

func TestCacheLoaderPanicRemainsRecoverableByCaller(t *testing.T) {
	c := New(newFakeBackend())
	func() {
		defer func() {
			if recover() == nil {
				t.Error("caller did not see loader panic")
			}
		}()
		_, _ = c.FetchJSON(t.Context(), "key", time.Minute, func(context.Context) ([]byte, error) {
			panic("synthetic loader panic")
		})
	}()
	if _, err := c.FetchJSON(t.Context(), "key", time.Minute, func(context.Context) ([]byte, error) {
		return []byte(`{}`), nil
	}); err != nil {
		t.Fatalf("fetch after loader panic: %v", err)
	}
}

type fetchOutcome struct {
	payload string
	err     error
}

func startFetch(c *Cache, ctx context.Context, key string, loader func(context.Context) ([]byte, error)) <-chan fetchOutcome {
	result := make(chan fetchOutcome, 1)
	go func() {
		payload, err := c.FetchJSON(ctx, key, time.Minute, loader)
		result <- fetchOutcome{string(payload), err}
	}()
	return result
}

func assertCanceledFetch(t *testing.T, result <-chan fetchOutcome, want error) {
	t.Helper()
	select {
	case got := <-result:
		if !errors.Is(got.err, want) || got.payload != "" {
			t.Errorf("fetch returned %+v, want %v and no data", got, want)
		}
	default:
		t.Errorf("fetch is still waiting after %v", want)
	}
}

type blockedCacheWrite struct {
	*fakeBackend
	started chan context.Context
	release chan struct{}
}

func (b *blockedCacheWrite) CacheSet(ctx context.Context, key string, payload []byte, contentType string, ttl time.Duration) error {
	b.started <- ctx
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.release:
		return b.fakeBackend.CacheSet(ctx, key, payload, contentType, ttl)
	}
}

type blockingSetBackend struct {
	*fakeBackend
	first   sync.Once
	started chan struct{}
	release chan struct{}
}

func (b *blockingSetBackend) CacheSet(ctx context.Context, key string, payload []byte, contentType string, ttl time.Duration) error {
	block := false
	b.first.Do(func() {
		block = true
		close(b.started)
	})
	if block {
		<-b.release
	}
	return b.fakeBackend.CacheSet(ctx, key, payload, contentType, ttl)
}

func TestPurgePrefixInvalidatesPublishingFlight(t *testing.T) {
	ctx := context.Background()
	backend := &blockingSetBackend{
		fakeBackend: newFakeBackend(),
		started:     make(chan struct{}),
		release:     make(chan struct{}),
	}
	c := New(backend)
	var loads atomic.Int32
	loader := func(context.Context) ([]byte, error) {
		if loads.Add(1) == 1 {
			return []byte(`{"generation":"old"}`), nil
		}
		return []byte(`{"generation":"new"}`), nil
	}
	firstCh := make(chan string, 1)
	go func() {
		payload, err := c.FetchJSON(ctx, "profile:tw:1", time.Minute, loader)
		if err != nil {
			firstCh <- "err:" + err.Error()
			return
		}
		firstCh <- string(payload)
	}()
	<-backend.started

	purgeDone := make(chan error, 1)
	go func() {
		_, err := c.PurgePrefix(ctx, "profile:")
		purgeDone <- err
	}()
	deadline := time.Now().Add(time.Second)
	for {
		c.flightMu.Lock()
		_, still := c.flights["profile:tw:1"]
		c.flightMu.Unlock()
		if !still {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("purge did not invalidate the publishing flight")
		}
		time.Sleep(time.Millisecond)
	}

	secondCh := make(chan string, 1)
	go func() {
		payload, err := c.FetchJSON(ctx, "profile:tw:1", time.Minute, loader)
		if err != nil {
			secondCh <- "err:" + err.Error()
			return
		}
		secondCh <- string(payload)
	}()
	select {
	case got := <-secondCh:
		if got != `{"generation":"new"}` {
			t.Fatalf("new caller after purge got %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("new caller joined the invalidated publishing flight")
	}

	close(backend.release)
	select {
	case got := <-firstCh:
		if got != `{"generation":"new"}` {
			t.Fatalf("waiter on invalidated flight got %q, want fresh result", got)
		}
	case <-time.After(time.Second):
		t.Fatal("first waiter did not settle")
	}
	select {
	case err := <-purgeDone:
		if err != nil {
			t.Fatalf("purge: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("purge waited forever on publishing flight")
	}
	payload, _, _, ok, _ := backend.CacheGet(ctx, "profile:tw:1")
	if ok && string(payload) == `{"generation":"old"}` {
		t.Fatal("purged flight repopulated stale L2 data")
	}
}

// blockedPurgeBackend holds L2 deletion until the test releases it, so a
// waiter retrying after purge invalidation would see the pre-purge L2 entry if
// new flights were allowed to start during CacheDeletePrefix.
type blockedPurgeBackend struct {
	*fakeBackend
	started chan struct{}
	release chan struct{}
}

func (b *blockedPurgeBackend) CacheDeletePrefix(ctx context.Context, prefix string) (int64, error) {
	close(b.started)
	<-b.release
	return b.fakeBackend.CacheDeletePrefix(ctx, prefix)
}

func TestPurgePrefixDoesNotRewarmStaleL2FromRetriedWaiter(t *testing.T) {
	ctx := context.Background()
	backend := &blockedPurgeBackend{
		fakeBackend: newFakeBackend(),
		started:     make(chan struct{}),
		release:     make(chan struct{}),
	}
	const key = "profile:tw:9"
	c := New(backend)
	firstStarted := make(chan struct{})
	var loads atomic.Int32
	loader := func(ctx context.Context) ([]byte, error) {
		if loads.Add(1) == 1 {
			close(firstStarted)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return []byte(`{"generation":"new"}`), nil
	}

	firstCh := make(chan fetchOutcome, 1)
	go func() {
		payload, err := c.FetchJSON(ctx, key, time.Minute, loader)
		firstCh <- fetchOutcome{string(payload), err}
	}()
	<-firstStarted
	// Seed the stale L2 entry while the first flight is still non-publishing.
	if err := backend.fakeBackend.CacheSet(ctx, key, []byte(`{"generation":"old"}`), "application/json", time.Minute); err != nil {
		t.Fatal(err)
	}

	purgeDone := make(chan error, 1)
	go func() {
		_, err := c.PurgePrefix(ctx, "profile:")
		purgeDone <- err
	}()
	<-backend.started

	// The invalidated first waiter retries through the purge gate: it bypasses
	// stale L2/L1 and may return fresh data while the backend delete is still
	// running, without blocking unrelated cache keys.
	select {
	case got := <-firstCh:
		if got.err != nil || got.payload != `{"generation":"new"}` {
			t.Fatalf("retried waiter = %+v, want fresh load", got)
		}
	case <-time.After(time.Second):
		t.Fatal("retried waiter did not finish while purge was deleting L2")
	}
	close(backend.release)
	if err := <-purgeDone; err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	if elem, ok := c.items[key]; ok {
		if got := string(elem.Value.(*memEntry).payload); got != `{"generation":"new"}` {
			c.mu.Unlock()
			t.Fatalf("stale L1 value survived purge: %q", got)
		}
	}
	c.mu.Unlock()
	if payload, _, _, ok, _ := backend.CacheGet(ctx, key); ok && string(payload) != `{"generation":"new"}` {
		t.Fatalf("stale L2 value survived purge: %q", payload)
	}
	// A later call must return fresh data (cached L1 or a fresh load), never the
	// stale snapshot that predated the purge.
	payload, err := c.FetchJSON(ctx, key, time.Minute, func(context.Context) ([]byte, error) {
		loads.Add(1)
		return []byte(`{"generation":"new"}`), nil
	})
	if err != nil || string(payload) != `{"generation":"new"}` {
		t.Fatalf("fetch after purge = %q, %v; stale value survived", payload, err)
	}
	if got := loads.Load(); got < 2 {
		t.Fatalf("loads = %d, want at least 2 (canceled and fresh)", got)
	}
}

func TestPurgePrefixNewLoadDuringPublishingWaitBypassesStaleL2(t *testing.T) {
	ctx := context.Background()
	backend := &blockingSetBackend{
		fakeBackend: newFakeBackend(),
		started:     make(chan struct{}),
		release:     make(chan struct{}),
	}
	c := New(backend)
	const key = "profile:tw:10"

	firstResult := make(chan fetchOutcome, 1)
	go func() {
		payload, err := c.FetchJSON(ctx, key, time.Minute, func(context.Context) ([]byte, error) {
			return []byte(`{"generation":"first"}`), nil
		})
		firstResult <- fetchOutcome{string(payload), err}
	}()
	<-backend.started
	if err := backend.fakeBackend.CacheSet(ctx, key, []byte(`{"generation":"stale"}`), "application/json", time.Minute); err != nil {
		t.Fatal(err)
	}

	purgeDone := make(chan error, 1)
	go func() {
		_, err := c.PurgePrefix(ctx, "profile:")
		purgeDone <- err
	}()
	deadline := time.Now().Add(time.Second)
	for {
		c.flightMu.Lock()
		_, still := c.flights[key]
		c.flightMu.Unlock()
		if !still {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("purge did not detach the publishing flight")
		}
		time.Sleep(time.Millisecond)
	}

	var loads atomic.Int32
	newResult := make(chan fetchOutcome, 1)
	go func() {
		payload, err := c.FetchJSON(ctx, key, time.Minute, func(context.Context) ([]byte, error) {
			loads.Add(1)
			return []byte(`{"generation":"fresh"}`), nil
		})
		newResult <- fetchOutcome{string(payload), err}
	}()
	select {
	case got := <-newResult:
		if got.err != nil || got.payload != `{"generation":"fresh"}` || loads.Load() != 1 {
			t.Fatalf("new caller during purge = %+v, loads=%d; want a fresh load, not stale L2", got, loads.Load())
		}
	case <-time.After(time.Second):
		t.Fatal("new caller did not make progress while an old publishing flight was draining")
	}

	close(backend.release)
	select {
	case err := <-purgeDone:
		if err != nil {
			t.Fatalf("purge: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("purge did not finish")
	}
	select {
	case <-firstResult:
	case <-time.After(time.Second):
		t.Fatal("first caller did not finish")
	}
}
