package cache

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrCacheClosed is returned for fetches started after shutdown.
var ErrCacheClosed = errors.New("cache is closed")

// ErrCacheOverloaded is returned when too many distinct background loads are
// already in flight and a brand-new cache key cannot admit another flight.
// Joining an existing flight and L1 hits are never rejected by this limit.
var ErrCacheOverloaded = errors.New("cache load capacity exhausted")

const (
	defaultMaxMemoryEntries = 512
	defaultMaxMemoryItem    = 2 << 20  // 2 MiB
	defaultMaxMemoryBytes   = 64 << 20 // 64 MiB total
	// Definitive misses live in their own map so they can never evict a
	// positive payload from the LRU.
	defaultMaxNegativeEntries = 1024
	// Backstop for the whole fill, including local waits and L2. The worker
	// catalog's own 3m HTTP timeout (and shorter upstream defaults) still applies.
	maxSharedLoadTime = 4 * time.Minute
	// Maximum number of distinct coalescing loads in flight at once. Callers
	// that abandon requests cannot accumulate unbounded detached loader
	// goroutines blocked on upstream semaphores or rate limiters.
	defaultMaxFlights = 256
	// Bounded context budget for L2 maintenance deletes/expiry purges so a
	// client disconnect cannot abort cleanup halfway and leave stale entries.
	maxPurgeMaintenanceTime = 30 * time.Second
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
// with per-key request coalescing and independent waiter cancellation.
type Cache struct {
	store Backend

	flightMu   sync.Mutex
	flights    map[string]*cacheFlight
	maxFlights int
	closed     bool
	flightWG   sync.WaitGroup
	purgeWG    sync.WaitGroup
	// purges blocks new loads whose keys match an in-progress purge until the
	// prefix has been removed from both cache levels.
	purges []*prefixPurge
	// purgeEpoch increments on every purge registration; a negative miss
	// started before a purge must not be reinserted after that purge.
	purgeEpoch uint64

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

	negMu    sync.Mutex
	negative map[string]negativeEntry
}

type memEntry struct {
	key         string
	payload     []byte
	contentType string
	expiresAt   time.Time
	size        int
}

// negativeEntry is a definitive, non-positive answer kept in memory only. It
// is never written to L2 and never counted in Stats.
type negativeEntry struct {
	err       error
	expiresAt time.Time
}

type cacheResult struct {
	payload     []byte
	contentType string
}

type loadWaiter struct{ ctx context.Context }

type prefixPurge struct {
	prefix string
	done   chan struct{}
}

type cacheFlight struct {
	ctx    context.Context
	cancel context.CancelFunc

	// Guarded by Cache.flightMu. Once a fill is accepted, it keeps ownership
	// of the key through publication, even if its last waiter leaves.
	waiters     map[*loadWaiter]struct{}
	publishing  bool
	invalidated bool

	// Closing done publishes the outcome to all remaining waiters.
	done       chan struct{}
	result     cacheResult
	err        error
	panicked   bool
	panicValue any
}

func New(backend Backend) *Cache {
	return &Cache{
		store:      backend,
		flights:    make(map[string]*cacheFlight),
		maxFlights: defaultMaxFlights,
		lru:        list.New(),
		items:      make(map[string]*list.Element),
		maxEntries: defaultMaxMemoryEntries,
		maxItem:    defaultMaxMemoryItem,
		maxBytes:   defaultMaxMemoryBytes,
		negative:   make(map[string]negativeEntry),
	}
}

func Key(parts ...string) string {
	return strings.Join(parts, ":")
}

// FetchJSON returns a cached JSON payload or calls loader once for concurrent
// misses. Only successful, non-empty results are cached.
func (c *Cache) FetchJSON(ctx context.Context, key string, ttl time.Duration, loader func(context.Context) ([]byte, error)) ([]byte, error) {
	payload, _, err := c.fetch(ctx, key, ttl, "application/json", nil, loader)
	return payload, err
}

// FetchJSONWithTTL is FetchJSON with a per-result TTL decision. ttlFor is
// called once per freshly loaded payload; returning a non-positive duration
// serves the payload without writing L1 or L2 (degraded upstream results).
func (c *Cache) FetchJSONWithTTL(ctx context.Context, key string, ttl time.Duration, ttlFor func([]byte) time.Duration, loader func(context.Context) ([]byte, error)) ([]byte, error) {
	payload, _, err := c.fetch(ctx, key, ttl, "application/json", ttlFor, loader)
	return payload, err
}

// FetchBytes is FetchJSON for images and other non-JSON payloads.
func (c *Cache) FetchBytes(ctx context.Context, key string, ttl time.Duration, contentType string, loader func(context.Context) ([]byte, error)) ([]byte, string, error) {
	return c.fetch(ctx, key, ttl, contentType, nil, loader)
}

// FetchJSONWithNegative is FetchJSON plus a short-lived memory of definitive
// misses. When loader fails with an error accepted by isNegative, the error is
// remembered for negativeTTL and replayed to later callers without touching
// L2 or upstream. A success clears any remembered miss. Transient failures are
// not remembered; isNegative decides, so callers keep control over which
// errors are definitive. Negative hits are not counted as misses because no
// load was attempted.
func (c *Cache) FetchJSONWithNegative(ctx context.Context, key string, ttl, negativeTTL time.Duration, loader func(context.Context) ([]byte, error), isNegative func(error) bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.flightMu.Lock()
	if c.closed {
		c.flightMu.Unlock()
		return nil, ErrCacheClosed
	}
	// A purge registered after the negative entry was stored clears memory
	// after releasing flightMu. Treat an active purge for this key as a miss so
	// a concurrent caller cannot replay pre-purge negative state.
	if c.purgeGateLocked(key) == nil {
		if err, ok := c.negativeResult(key); ok {
			c.flightMu.Unlock()
			return nil, err
		}
	}
	epoch := c.purgeEpoch
	c.flightMu.Unlock()
	payload, err := c.FetchJSON(ctx, key, ttl, loader)
	if err == nil {
		c.dropNegative(key)
		return payload, nil
	}
	if isNegative != nil && negativeTTL > 0 && isNegative(err) {
		c.rememberNegativeIfCurrent(key, err, negativeTTL, epoch)
	}
	return nil, err
}

// negativeResult returns a live remembered miss and lazily drops expired ones.
func (c *Cache) negativeResult(key string) (error, bool) {
	now := time.Now()
	c.negMu.Lock()
	defer c.negMu.Unlock()
	entry, ok := c.negative[key]
	if !ok {
		return nil, false
	}
	if !now.Before(entry.expiresAt) {
		delete(c.negative, key)
		return nil, false
	}
	return entry.err, true
}

// rememberNegative stores a definitive miss without growing past the fixed
// bound. When the map is full it first drops expired entries; if it is still
// full the miss is simply not remembered (fail open) so lookups keep reaching
// upstream instead of pinning arbitrary errors.
// rememberNegativeIfCurrent stores a negative result only when no purge has
// started since the caller began its fetch and no purge for this key is active.
// Holding flightMu across the check and insertion orders it with PurgePrefix's
// gate registration and memory clearing, so a pre-purge miss cannot reappear
// after a completed purge.
func (c *Cache) rememberNegativeIfCurrent(key string, err error, ttl time.Duration, epoch uint64) {
	c.flightMu.Lock()
	defer c.flightMu.Unlock()
	if c.purgeEpoch != epoch || c.purgeGateLocked(key) != nil {
		return
	}
	c.rememberNegative(key, err, ttl)
}

func (c *Cache) rememberNegative(key string, err error, ttl time.Duration) {
	expiresAt := time.Now().Add(ttl)
	if !time.Now().Before(expiresAt) {
		return
	}
	c.negMu.Lock()
	defer c.negMu.Unlock()
	if _, exists := c.negative[key]; !exists && len(c.negative) >= defaultMaxNegativeEntries {
		now := time.Now()
		for k, entry := range c.negative {
			if !now.Before(entry.expiresAt) {
				delete(c.negative, k)
			}
		}
		if len(c.negative) >= defaultMaxNegativeEntries {
			return
		}
	}
	c.negative[key] = negativeEntry{err: err, expiresAt: expiresAt}
}

func (c *Cache) dropNegative(key string) {
	c.negMu.Lock()
	delete(c.negative, key)
	c.negMu.Unlock()
}

func (c *Cache) purgeGateLocked(key string) *prefixPurge {
	for _, gate := range c.purges {
		if strings.HasPrefix(key, gate.prefix) {
			return gate
		}
	}
	return nil
}

func (c *Cache) purgeActive(key string) bool {
	c.flightMu.Lock()
	active := c.purgeGateLocked(key) != nil
	c.flightMu.Unlock()
	return active
}

func (c *Cache) fetch(ctx context.Context, key string, ttl time.Duration, defaultContentType string, ttlFor func([]byte) time.Duration, loader func(context.Context) ([]byte, error)) ([]byte, string, error) {
	// Iterate instead of recursing on purge invalidation so a purge storm
	// cannot grow the goroutine stack linearly and each attempt's deferred
	// leaveFlight runs before the next attempt begins.
	for {
		payload, contentType, retry, err := c.fetchOnce(ctx, key, ttl, defaultContentType, ttlFor, loader)
		if !retry {
			return payload, contentType, err
		}
	}
}

// fetchOnce performs one coalesced fetch attempt. The retry return reports
// that the flight was invalidated by a purge and the caller should retry.
func (c *Cache) fetchOnce(ctx context.Context, key string, ttl time.Duration, defaultContentType string, ttlFor func([]byte) time.Duration, loader func(context.Context) ([]byte, error)) ([]byte, string, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", false, err
	}
	c.flightMu.Lock()
	closed := c.closed
	c.flightMu.Unlock()
	if closed {
		return nil, "", false, ErrCacheClosed
	}
	// While a purge is pending, bypass both cache levels and load fresh data.
	// Existing publishing flights are waited for and cleared by the purge; a
	// new flight must not read or warm the pre-purge L2 entry in the meantime.
	if !c.purgeActive(key) {
		if res, ok := c.memoryResult(key, defaultContentType); ok {
			return res.payload, res.contentType, false, nil
		}
	}

	waiter := &loadWaiter{ctx: ctx}
	c.flightMu.Lock()
	if err := ctx.Err(); err != nil {
		c.flightMu.Unlock()
		return nil, "", false, err
	}
	if c.closed {
		c.flightMu.Unlock()
		return nil, "", false, ErrCacheClosed
	}
	f := c.flights[key]
	if f == nil || c.abandonInactiveLocked(key, f) {
		maxFlights := c.maxFlights
		if maxFlights <= 0 {
			maxFlights = defaultMaxFlights
		}
		if len(c.flights) >= maxFlights {
			// Reject only new distinct-key flights; joining an existing flight
			// and cache hits never reach this branch.
			c.flightMu.Unlock()
			return nil, "", false, ErrCacheOverloaded
		}
		// Shared data is keyed, not scoped to the initiating request. Do not
		// inherit a waiter's cancellation, deadline, or request-local values.
		loadCtx, cancel := context.WithTimeout(context.Background(), maxSharedLoadTime)
		f = &cacheFlight{ctx: loadCtx, cancel: cancel, done: make(chan struct{}), waiters: make(map[*loadWaiter]struct{})}
		c.flights[key] = f
		c.flightWG.Add(1)
		go func() {
			defer c.flightWG.Done()
			c.runFlight(key, f, ttl, defaultContentType, ttlFor, loader)
		}()
	}
	if !f.publishing {
		f.waiters[waiter] = struct{}{}
	}
	c.flightMu.Unlock()
	defer c.leaveFlight(key, f, waiter)

	select {
	case <-ctx.Done():
	case <-f.ctx.Done():
	case <-f.done:
	}
	if err := ctx.Err(); err != nil {
		return nil, "", false, err
	}
	if c.flightInvalidated(f) {
		return nil, "", true, nil
	}
	select {
	case <-f.done:
		// Keep panics in the caller's recovery path, not a background goroutine.
		if f.panicked {
			panic(f.panicValue)
		}
		return f.result.payload, f.result.contentType, false, f.err
	default:
		return nil, "", false, f.ctx.Err()
	}
}

// Close cancels in-flight background fills and waits for them to leave the
// cache before callers close the persistent backend.
func (c *Cache) Close() {
	c.flightMu.Lock()
	c.closed = true
	for _, f := range c.flights {
		if f.cancel != nil {
			f.cancel()
		}
	}
	c.flightMu.Unlock()
	c.flightWG.Wait()
	c.purgeWG.Wait()
}

func (c *Cache) flightInvalidated(f *cacheFlight) bool {
	c.flightMu.Lock()
	defer c.flightMu.Unlock()
	return f.invalidated
}

func (c *Cache) leaveFlight(key string, f *cacheFlight, waiter *loadWaiter) {
	c.flightMu.Lock()
	defer c.flightMu.Unlock()
	if c.flights[key] == f && !f.publishing {
		delete(f.waiters, waiter)
		c.abandonInactiveLocked(key, f)
	}
}

// abandonInactiveLocked evicts a load that has not started publication and has
// expired or lost every waiter. Inspect contexts too: a canceled waiter may
// not have reached leaveFlight yet. The caller must hold flightMu and own key.
func (c *Cache) abandonInactiveLocked(key string, f *cacheFlight) bool {
	if f.publishing {
		return false
	}
	if f.ctx.Err() == nil {
		for waiter := range f.waiters {
			if waiter.ctx.Err() == nil {
				return false
			}
		}
	}
	delete(c.flights, key)
	f.cancel()
	return true
}

func (c *Cache) checkFlight(key string, f *cacheFlight, publish bool) error {
	c.flightMu.Lock()
	defer c.flightMu.Unlock()
	if c.flights[key] != f || c.abandonInactiveLocked(key, f) {
		return f.ctx.Err()
	}
	if publish {
		// Reserve publication while a waiter still needs this result. Keeping
		// the flight registered through the L2 write prevents it from writing
		// after a replacement, without holding flightMu during store I/O.
		f.publishing = true
		f.waiters = nil
	}
	return nil
}

func (c *Cache) runFlight(key string, f *cacheFlight, ttl time.Duration, defaultContentType string, ttlFor func([]byte) time.Duration, loader func(context.Context) ([]byte, error)) {
	returned := false
	defer func() {
		if !returned {
			f.panicked, f.panicValue = true, recover()
		}
		c.flightMu.Lock()
		defer c.flightMu.Unlock()
		if c.flights[key] == f {
			delete(c.flights, key)
		}
		close(f.done)
		f.cancel()
	}()
	f.result, f.err = c.load(key, f, ttl, defaultContentType, ttlFor, loader)
	returned = true
}

func (c *Cache) load(key string, f *cacheFlight, ttl time.Duration, defaultContentType string, ttlFor func([]byte) time.Duration, loader func(context.Context) ([]byte, error)) (cacheResult, error) {
	if err := c.checkFlight(key, f, false); err != nil {
		return cacheResult{}, err
	}
	// A purge registered after this flight started invalidates it above, so
	// only read cache state when no purge for the key is active.
	if !c.purgeActive(key) {
		// A prior flight may have filled L1 between the first lookup and joining.
		if res, ok := c.memoryResult(key, defaultContentType); ok {
			return res, nil
		}
		if payload, ct, expiresAt, ok, err := c.store.CacheGet(f.ctx, key); err == nil && ok && time.Now().Before(expiresAt) {
			if err := c.checkFlight(key, f, true); err != nil {
				return cacheResult{}, err
			}
			c.storeHits.Add(1)
			if ct == "" {
				ct = defaultContentType
			}
			// Preserve the precise L2 expiration when warming L1.
			c.memSet(key, payload, ct, expiresAt)
			return cacheResult{payload: payload, contentType: ct}, nil
		}
	}
	if err := c.checkFlight(key, f, false); err != nil {
		return cacheResult{}, err
	}
	c.misses.Add(1)
	payload, err := loader(f.ctx)
	if err != nil {
		return cacheResult{}, err
	}
	effectiveTTL := ttl
	if ttlFor != nil {
		effectiveTTL = ttlFor(payload)
	}
	cacheable := len(payload) > 0 && effectiveTTL > 0
	if err := c.checkFlight(key, f, cacheable); err != nil {
		return cacheResult{}, err
	}
	if cacheable {
		// L2 is best-effort. Even if it fails, publish the accepted result to L1.
		expiresAt := time.Now().Add(effectiveTTL)
		_ = c.store.CacheSet(f.ctx, key, payload, defaultContentType, effectiveTTL)
		c.memSet(key, payload, defaultContentType, expiresAt)
	}
	return cacheResult{payload: payload, contentType: defaultContentType}, nil
}

func (c *Cache) memoryResult(key, defaultContentType string) (cacheResult, bool) {
	payload, ct, ok := c.memGet(key)
	if !ok {
		return cacheResult{}, false
	}
	c.memHits.Add(1)
	if ct == "" {
		ct = defaultContentType
	}
	return cacheResult{payload: payload, contentType: ct}, true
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

func (c *Cache) memSet(key string, payload []byte, contentType string, expiresAt time.Time) {
	if !time.Now().Before(expiresAt) || len(payload) == 0 || len(payload) > c.maxItem || int64(len(payload)) > c.maxBytes {
		return
	}
	copied := bytes.Clone(payload)
	size := int64(len(copied))
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		entry := elem.Value.(*memEntry)
		c.bytes -= int64(entry.size)
		entry.payload = copied
		entry.contentType = contentType
		entry.expiresAt = expiresAt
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
		expiresAt:   expiresAt,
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

func (c *Cache) purgeMemoryPrefix(prefix string) {
	c.mu.Lock()
	for k, elem := range c.items {
		if strings.HasPrefix(k, prefix) {
			c.removeElement(elem)
		}
	}
	c.mu.Unlock()
	c.negMu.Lock()
	for k := range c.negative {
		if strings.HasPrefix(k, prefix) {
			delete(c.negative, k)
		}
	}
	c.negMu.Unlock()
}

func (c *Cache) PurgePrefix(ctx context.Context, prefix string) (int64, error) {
	gate := &prefixPurge{prefix: prefix, done: make(chan struct{})}
	// Register the purge gate and invalidate every in-flight load for this
	// prefix in one flightMu critical section. Publishing flights are removed
	// from the map (so no one joins them), marked invalidated (so waiters retry
	// instead of returning pre-purge data), and waited on before the final
	// clear; new loads for the prefix see the gate, bypass both cache levels
	// and load fresh data while the L2 deletion is pending.
	c.flightMu.Lock()
	if c.closed {
		c.flightMu.Unlock()
		return 0, ErrCacheClosed
	}
	c.purgeWG.Add(1)
	defer c.purgeWG.Done()
	c.purgeEpoch++
	c.purges = append(c.purges, gate)
	defer func() {
		c.flightMu.Lock()
		for i, active := range c.purges {
			if active == gate {
				c.purges = append(c.purges[:i], c.purges[i+1:]...)
				break
			}
		}
		close(gate.done)
		c.flightMu.Unlock()
	}()
	var publishing []chan struct{}
	for k, f := range c.flights {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		f.invalidated = true
		delete(c.flights, k)
		if f.publishing {
			publishing = append(publishing, f.done)
		}
		f.cancel()
	}
	c.flightMu.Unlock()

	// Keep the purge gate active but release the global flight lock during
	// memory clears, publishing drains and backend I/O. Unrelated keys and
	// Cache.Close must not block for the duration of a slow L2 delete. New
	// loads for this prefix see purgeActive and bypass both cache levels; old
	// publishing flights are drained before the final memory clear so their
	// stale writes and L1 fills cannot survive the purge.
	c.purgeMemoryPrefix(prefix)
	for _, done := range publishing {
		<-done
	}
	c.purgeMemoryPrefix(prefix)
	// Decouple L2 deletion from caller cancellation: once L1 and in-flight
	// entries were purged, aborting L2 halfway due to client disconnect would
	// resurrect stale L2 rows on the next miss. Always remove the gate via defer
	// even on panic/error so loads are never blocked indefinitely.
	delCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), maxPurgeMaintenanceTime)
	defer cancel()
	return c.store.CacheDeletePrefix(delCtx, prefix)
}

func (c *Cache) PurgeExpired(ctx context.Context) (int64, error) {
	c.flightMu.Lock()
	if c.closed {
		c.flightMu.Unlock()
		return 0, ErrCacheClosed
	}
	c.purgeWG.Add(1)
	c.flightMu.Unlock()
	defer c.purgeWG.Done()
	now := time.Now()
	c.mu.Lock()
	for _, elem := range c.items {
		if !now.Before(elem.Value.(*memEntry).expiresAt) {
			c.removeElement(elem)
		}
	}
	c.mu.Unlock()
	expCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), maxPurgeMaintenanceTime)
	defer cancel()
	return c.store.CachePurgeExpired(expCtx)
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
