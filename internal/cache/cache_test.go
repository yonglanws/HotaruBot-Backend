package cache

import (
	"context"
	"strings"
	"sync"
	"testing"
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

func (f *fakeBackend) CacheGet(_ context.Context, key string) ([]byte, string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	item, ok := f.entries[key]
	if !ok || !time.Now().Before(item.expiresAt) {
		return nil, "", false, nil
	}
	return item.payload, item.contentType, true, nil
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
