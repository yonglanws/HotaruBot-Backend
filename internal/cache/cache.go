package cache

import (
	"context"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"hotarubot/ournotes-cloud/internal/store"
)

// Cache is a SQLite-backed TTL cache with per-key request coalescing.
type Cache struct {
	store *store.Store
	group singleflight.Group
}

func New(st *store.Store) *Cache {
	return &Cache{store: st}
}

func Key(parts ...string) string {
	return strings.Join(parts, ":")
}

// FetchJSON returns a cached JSON payload or calls loader once for concurrent
// misses. Only successful, non-empty results are cached.
func (c *Cache) FetchJSON(ctx context.Context, key string, ttl time.Duration, loader func(context.Context) ([]byte, error)) ([]byte, error) {
	if payload, _, ok, err := c.store.CacheGet(ctx, key); err == nil && ok {
		return payload, nil
	}
	v, err, _ := c.group.Do(key, func() (any, error) {
		if payload, _, ok, err := c.store.CacheGet(ctx, key); err == nil && ok {
			return payload, nil
		}
		payload, err := loader(ctx)
		if err != nil {
			return nil, err
		}
		if len(payload) > 0 {
			_ = c.store.CacheSet(ctx, key, payload, "application/json", ttl)
		}
		return payload, nil
	})
	if err != nil {
		return nil, err
	}
	return v.([]byte), nil
}

// FetchBytes is FetchJSON for images and other non-JSON payloads.
func (c *Cache) FetchBytes(ctx context.Context, key string, ttl time.Duration, contentType string, loader func(context.Context) ([]byte, error)) ([]byte, string, error) {
	if payload, ct, ok, err := c.store.CacheGet(ctx, key); err == nil && ok {
		if ct == "" {
			ct = contentType
		}
		return payload, ct, nil
	}
	v, err, _ := c.group.Do(key, func() (any, error) {
		if payload, ct, ok, err := c.store.CacheGet(ctx, key); err == nil && ok {
			if ct == "" {
				ct = contentType
			}
			return payload, nil
		}
		payload, err := loader(ctx)
		if err != nil {
			return nil, err
		}
		if len(payload) > 0 {
			_ = c.store.CacheSet(ctx, key, payload, contentType, ttl)
		}
		return payload, nil
	})
	if err != nil {
		return nil, "", err
	}
	return v.([]byte), contentType, nil
}

func (c *Cache) PurgePrefix(ctx context.Context, prefix string) (int64, error) {
	return c.store.CacheDeletePrefix(ctx, prefix)
}

func (c *Cache) PurgeExpired(ctx context.Context) (int64, error) {
	return c.store.CachePurgeExpired(ctx)
}

func (c *Cache) Count(ctx context.Context) (int, error) {
	return c.store.CacheCount(ctx)
}
