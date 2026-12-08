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
	ctx := context.Background()
	backend := newFakeBackend()
	expires := time.Now().Add(5 * time.Second)
	backend.entries["profile:tw:1"] = fakeItem{
		payload:     []byte(`{"ok":true}`),
		contentType: "application/json",
		expiresAt:   expires,
	}
	c := New(backend)

	loads := 0
	if _, err := c.FetchJSON(ctx, "profile:tw:1", time.Hour, func(context.Context) ([]byte, error) {
		loads++
		return []byte(`{"ok":true}`), nil
	}); err != nil {
		t.Fatal(err)
	}
	if loads != 0 {
		t.Fatalf("loader ran %d times on an L2 hit", loads)
	}
	c.mu.Lock()
	elem := c.items["profile:tw:1"]
	c.mu.Unlock()
	if elem == nil {
		t.Fatal("expected the L2 hit to populate L1")
	}
	entry := elem.Value.(*memEntry)
	if entry.expiresAt.After(time.Now().Add(10 * time.Second)) {
		t.Fatalf("L1 TTL was extended to %v instead of preserving %v", entry.expiresAt, expires)
	}
}

func TestCacheMemoryByteBudget(t *testing.T) {
	c := New(newFakeBackend())
	c.maxBytes = 10

	c.memSet("a", []byte("12345"), "text/plain", time.Minute)
	c.memSet("b", []byte("67890"), "text/plain", time.Minute)
	c.memSet("c", []byte("abcde"), "text/plain", time.Minute)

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

	c.memSet("big", make([]byte, 11), "text/plain", time.Minute)
	if _, ok := c.items["big"]; ok {
		t.Fatal("an item larger than the total budget must not be cached")
	}
}
