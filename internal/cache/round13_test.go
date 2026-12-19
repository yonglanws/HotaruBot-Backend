package cache

import (
	"context"
	"errors"
	"testing"
	"time"
)

type blockingPurgeBackend struct {
	*fakeBackend
	deleteStarted  chan struct{}
	deleteRelease  chan struct{}
	expiredStarted chan struct{}
	expiredRelease chan struct{}
}

func (b *blockingPurgeBackend) CacheDeletePrefix(ctx context.Context, prefix string) (int64, error) {
	if b.deleteStarted != nil {
		close(b.deleteStarted)
		<-b.deleteRelease
	}
	return b.fakeBackend.CacheDeletePrefix(ctx, prefix)
}

func (b *blockingPurgeBackend) CachePurgeExpired(ctx context.Context) (int64, error) {
	if b.expiredStarted != nil {
		close(b.expiredStarted)
		<-b.expiredRelease
	}
	return b.fakeBackend.CachePurgeExpired(ctx)
}

func TestCacheCloseWaitsForBlockedPurgePrefix(t *testing.T) {
	backend := &blockingPurgeBackend{
		fakeBackend:   newFakeBackend(),
		deleteStarted: make(chan struct{}),
		deleteRelease: make(chan struct{}),
	}
	c := New(backend)
	purgeDone := make(chan error, 1)
	go func() {
		_, err := c.PurgePrefix(context.Background(), "profile:")
		purgeDone <- err
	}()
	<-backend.deleteStarted

	closed := make(chan struct{})
	go func() {
		c.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("Cache.Close returned while PurgePrefix still held the backend")
	case <-time.After(30 * time.Millisecond):
	}

	close(backend.deleteRelease)
	select {
	case err := <-purgeDone:
		if err != nil {
			t.Fatalf("PurgePrefix error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PurgePrefix did not finish")
	}
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Cache.Close did not finish after purge completed")
	}
	if _, err := c.PurgePrefix(context.Background(), "profile:"); !errors.Is(err, ErrCacheClosed) {
		t.Fatalf("PurgePrefix after Close = %v, want ErrCacheClosed", err)
	}
	if _, err := c.PurgeExpired(context.Background()); !errors.Is(err, ErrCacheClosed) {
		t.Fatalf("PurgeExpired after Close = %v, want ErrCacheClosed", err)
	}
}

func TestCacheCloseWaitsForBlockedPurgeExpired(t *testing.T) {
	backend := &blockingPurgeBackend{
		fakeBackend:    newFakeBackend(),
		expiredStarted: make(chan struct{}),
		expiredRelease: make(chan struct{}),
	}
	c := New(backend)
	purgeDone := make(chan error, 1)
	go func() {
		_, err := c.PurgeExpired(context.Background())
		purgeDone <- err
	}()
	<-backend.expiredStarted

	closed := make(chan struct{})
	go func() {
		c.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("Cache.Close returned while PurgeExpired still held the backend")
	case <-time.After(30 * time.Millisecond):
	}
	close(backend.expiredRelease)
	select {
	case err := <-purgeDone:
		if err != nil {
			t.Fatalf("PurgeExpired error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PurgeExpired did not finish")
	}
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Cache.Close did not finish after purge completed")
	}
}

func TestFetchJSONWithNegativeRejectsClosedCacheBeforeNegativeHit(t *testing.T) {
	c := New(newFakeBackend())
	notFound := errors.New("not found")
	loader := func(context.Context) ([]byte, error) { return nil, notFound }
	isNegative := func(err error) bool { return errors.Is(err, notFound) }
	key := "profile:tw:21111111111"
	for i := 0; i < 2; i++ {
		if _, err := c.FetchJSONWithNegative(context.Background(), key, time.Minute, time.Minute, loader, isNegative); !errors.Is(err, notFound) {
			t.Fatalf("call %d error = %v, want notFound", i, err)
		}
	}
	calls := 0
	loader = func(context.Context) ([]byte, error) {
		calls++
		return []byte(`{}`), nil
	}
	c.Close()
	if _, err := c.FetchJSONWithNegative(context.Background(), key, time.Minute, time.Minute, loader, isNegative); !errors.Is(err, ErrCacheClosed) {
		t.Fatalf("FetchJSONWithNegative after Close = %v, want ErrCacheClosed", err)
	}
	if calls != 0 {
		t.Fatalf("closed cache invoked loader %d times", calls)
	}
}

func TestFetchJSONWithTTLSkipsCachingDegradedResult(t *testing.T) {
	backend := newFakeBackend()
	c := New(backend)
	calls := 0
	ttlFor := func(payload []byte) time.Duration {
		if string(payload) == `{"metadataReady":false}` {
			return 0
		}
		return time.Minute
	}
	loader := func(context.Context) ([]byte, error) {
		calls++
		if calls == 1 {
			return []byte(`{"metadataReady":false}`), nil
		}
		return []byte(`{"metadataReady":true}`), nil
	}
	first, err := c.FetchJSONWithTTL(context.Background(), "deck-catalog:intl", time.Hour, ttlFor, loader)
	if err != nil || string(first) != `{"metadataReady":false}` {
		t.Fatalf("first = %s, %v", first, err)
	}
	if backend.sets != 0 {
		t.Fatalf("degraded result wrote L2 %d times", backend.sets)
	}
	second, err := c.FetchJSONWithTTL(context.Background(), "deck-catalog:intl", time.Hour, ttlFor, loader)
	if err != nil || string(second) != `{"metadataReady":true}` {
		t.Fatalf("second = %s, %v", second, err)
	}
	if backend.sets != 1 || calls != 2 {
		t.Fatalf("ready result sets=%d calls=%d, want 1/2", backend.sets, calls)
	}
	third, err := c.FetchJSONWithTTL(context.Background(), "deck-catalog:intl", time.Hour, ttlFor, loader)
	if err != nil || string(third) != `{"metadataReady":true}` {
		t.Fatalf("third = %s, %v", third, err)
	}
	if calls != 2 {
		t.Fatalf("ready result was not served from cache, loader calls=%d", calls)
	}
}
