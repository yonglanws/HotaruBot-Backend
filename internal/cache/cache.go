package cache

import (
	"bytes"
	"container/list"
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	defaultMaxMemoryEntries = 512
	defaultMaxMemoryItem    = 2 << 20  // 2 MiB
	defaultMaxMemoryBytes   = 64 << 20 // 64 MiB total
)

// Backend is the persistent L2 cache interface (implemented by *store.Store).
type Backend interface {
	CacheGet(ctx context.Context, key string) (payload []byte, contentType string, expiresAt time.Time, ok bool, err error)
	CacheSet(ctx context.Context, key string, payload []byte, contentType string, ttl time.Duration) error
	CacheDeletePrefix(ctx context.Context, prefix string) (int64, error)
	CachePurgeExpired(ctx context.Context) (int64, error)
	CacheCount(ctx context.Context) (int, error)
}

// Stats summarizes cache behavior since process start.
type Stats struct {
	MemoryHits    uint64 `json:"memoryHits"`
	StoreHits     uint64 `json:"storeHits"`
	Misses        uint64 `json:"misses"`
	MemoryEntries int    `json:"memoryEntries"`
	MemoryBytes   int64  `json:"memoryBytes"`
}

// Cache is a two-level TTL cache (bounded in-memory LRU + persistent Backend)
// with per-key singleflight request coalescing.
type Cache struct {
	store Backend
	group singleflight.Group

	mu         sync.Mutex
	lru        *list.List
	items      map[string]*list.Element
	maxEntries int
	maxItem    int
	maxBytes   int64
	bytes      int64

	memHits   atomic.Uint64
	storeHits atomic.Uint64
	misses    atomic.Uint64
}

type memEntry struct {
	key         string
	payload     []byte
	contentType string
	expiresAt   time.Time
	size        int
}

type cacheResult struct {
	payload     []byte
	contentType string
}

func New(backend Backend) *Cache {
	return &Cache{
		store:      backend,
		lru:        list.New(),
		items:      make(map[string]*list.Element),
		maxEntries: defaultMaxMemoryEntries,
		maxItem:    defaultMaxMemoryItem,
		maxBytes:   defaultMaxMemoryBytes,
	}
}

func Key(parts ...string) string {
	return strings.Join(parts, ":")
}

// FetchJSON returns a cached JSON payload or calls loader once for concurrent
// misses. Only successful, non-empty results are cached.
func (c *Cache) FetchJSON(ctx context.Context, key string, ttl time.Duration, loader func(context.Context) ([]byte, error)) ([]byte, error) {
	payload, _, err := c.fetch(ctx, key, ttl, "application/json", loader)
	return payload, err
}

// FetchBytes is FetchJSON for images and other non-JSON payloads.
func (c *Cache) FetchBytes(ctx context.Context, key string, ttl time.Duration, contentType string, loader func(context.Context) ([]byte, error)) ([]byte, string, error) {
	return c.fetch(ctx, key, ttl, contentType, loader)
}

func (c *Cache) fetch(ctx context.Context, key string, ttl time.Duration, defaultContentType string, loader func(context.Context) ([]byte, error)) ([]byte, string, error) {
	if payload, ct, ok := c.memGet(key); ok {
		c.memHits.Add(1)
		if ct == "" {
			ct = defaultContentType
		}
		return payload, ct, nil
	}
	v, err, _ := c.group.Do(key, func() (any, error) {
		// Re-check after waiting on a concurrent loader; it may have populated L1.
		if payload, ct, ok := c.memGet(key); ok {
			c.memHits.Add(1)
			if ct == "" {
				ct = defaultContentType
			}
			return cacheResult{payload: payload, contentType: ct}, nil
		}
		if payload, ct, expiresAt, ok, err := c.store.CacheGet(ctx, key); err == nil && ok {
			c.storeHits.Add(1)
			if ct == "" {
				ct = defaultContentType
			}
			// Preserve the L2 entry's remaining lifetime instead of extending it
			// to a full TTL every time a hot key is read from SQLite.
			if remaining := time.Until(expiresAt); remaining > 0 {
				c.memSet(key, payload, ct, remaining)
			}
			return cacheResult{payload: payload, contentType: ct}, nil
		}
		c.misses.Add(1)
		payload, err := loader(ctx)
		if err != nil {
			return nil, err
		}
		if len(payload) > 0 && ttl > 0 {
			_ = c.store.CacheSet(ctx, key, payload, defaultContentType, ttl)
			c.memSet(key, payload, defaultContentType, ttl)
		}
		return cacheResult{payload: payload, contentType: defaultContentType}, nil
	})
	if err != nil {
		return nil, "", err
	}
	res := v.(cacheResult)
	return res.payload, res.contentType, nil
}

func (c *Cache) memGet(key string) ([]byte, string, bool) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.items[key]
	if !ok {
		return nil, "", false
	}
	entry := elem.Value.(*memEntry)
	if !now.Before(entry.expiresAt) {
		c.removeElement(elem)
		return nil, "", false
	}
	c.lru.MoveToFront(elem)
	return entry.payload, entry.contentType, true
}

func (c *Cache) memSet(key string, payload []byte, contentType string, ttl time.Duration) {
	if ttl <= 0 || len(payload) == 0 || len(payload) > c.maxItem || int64(len(payload)) > c.maxBytes {
		return
	}
	copied := bytes.Clone(payload)
	expires := time.Now().Add(ttl)
	size := int64(len(copied))
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		entry := elem.Value.(*memEntry)
		c.bytes -= int64(entry.size)
		entry.payload = copied
		entry.contentType = contentType
		entry.expiresAt = expires
		entry.size = int(size)
		c.bytes += size
		c.lru.MoveToFront(elem)
		c.evictLocked()
		return
	}
	elem := c.lru.PushFront(&memEntry{
		key:         key,
		payload:     copied,
		contentType: contentType,
		expiresAt:   expires,
		size:        int(size),
	})
	c.items[key] = elem
	c.bytes += size
	c.evictLocked()
}

// evictLocked drops least-recently-used entries until both the entry count and
// the total byte budget fit. Callers must hold c.mu.
func (c *Cache) evictLocked() {
	for c.lru.Len() > c.maxEntries || c.bytes > c.maxBytes {
		oldest := c.lru.Back()
		if oldest == nil {
			return
		}
		c.removeElement(oldest)
	}
}

func (c *Cache) removeElement(elem *list.Element) {
	entry := elem.Value.(*memEntry)
	c.bytes -= int64(entry.size)
	delete(c.items, entry.key)
	c.lru.Remove(elem)
}

func (c *Cache) PurgePrefix(ctx context.Context, prefix string) (int64, error) {
	c.mu.Lock()
	for k, elem := range c.items {
		if strings.HasPrefix(k, prefix) {
			c.removeElement(elem)
		}
	}
	c.mu.Unlock()
	return c.store.CacheDeletePrefix(ctx, prefix)
}

func (c *Cache) PurgeExpired(ctx context.Context) (int64, error) {
	now := time.Now()
	c.mu.Lock()
	for _, elem := range c.items {
		if !now.Before(elem.Value.(*memEntry).expiresAt) {
			c.removeElement(elem)
		}
	}
	c.mu.Unlock()
	return c.store.CachePurgeExpired(ctx)
}

func (c *Cache) Count(ctx context.Context) (int, error) {
	return c.store.CacheCount(ctx)
}

func (c *Cache) Stats() Stats {
	c.mu.Lock()
	entries := c.lru.Len()
	bytes := c.bytes
	c.mu.Unlock()
	return Stats{
		MemoryHits:    c.memHits.Load(),
		StoreHits:     c.storeHits.Load(),
		Misses:        c.misses.Load(),
		MemoryEntries: entries,
		MemoryBytes:   bytes,
	}
}
