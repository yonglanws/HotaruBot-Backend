package service

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/config"
	cloudstore "hotarubot-backend/ournotes-cloud/internal/store"
)

func arenaStalePayloadFor(id string) []byte {
	return []byte(`{"region":"tw","seasonId":2,"bandId":1,"profileId":"` + id + `","rank":1,"point":100,"ranking":[]}`)
}

func assertArenaStaleIndexConsistent(t *testing.T, s *Service) {
	t.Helper()
	s.arenaStaleMu.Lock()
	defer s.arenaStaleMu.Unlock()
	if len(s.arenaStaleOrder) != len(s.arenaStale) {
		t.Fatalf("arenaStale map/order size mismatch: map=%d order=%d", len(s.arenaStale), len(s.arenaStaleOrder))
	}
	seen := make(map[string]bool, len(s.arenaStaleOrder))
	for _, k := range s.arenaStaleOrder {
		if seen[k] {
			t.Fatalf("duplicate key %q in arenaStaleOrder", k)
		}
		seen[k] = true
		if _, ok := s.arenaStale[k]; !ok {
			t.Fatalf("ghost key %q in arenaStaleOrder missing from map", k)
		}
	}
}

func TestRound15ArenaStaleKeepsOrderMapInvariantAcrossExpiry(t *testing.T) {
	svc := &Service{}
	base := time.Now()

	for round := 0; round < 3; round++ {
		k := cache.Key("arena-player", "tw", "2", "1", "20000000001", "5")
		svc.storeArenaStale(k, arenaStalePayloadFor("20000000001"), base)
		if _, ok := svc.loadArenaStale(k, "arena_lookup_timeout", base.Add(arenaStaleTTL+time.Second)); ok {
			t.Fatal("expired stale entry was returned")
		}
		assertArenaStaleIndexConsistent(t, svc)
		// Re-storing after expiry must not duplicate the key in order.
		svc.storeArenaStale(k, arenaStalePayloadFor("20000000001"), base)
		assertArenaStaleIndexConsistent(t, svc)
	}

	// Fill to capacity with distinct keys, cycle an expired victim through
	// load + re-store, and ensure only the true FIFO head is evicted by new keys.
	for i := 0; i < arenaStaleMaxEntries-1; i++ {
		// band=2 ensures none of these keys collide with `k` (band=1, window=5).
		k := cache.Key("arena-player", "tw", "2", "2", "20000000001", strconv.Itoa(i+1))
		svc.storeArenaStale(k, arenaStalePayloadFor("20000000001"), base.Add(time.Duration(i)*time.Millisecond))
	}
	assertArenaStaleIndexConsistent(t, svc)
	svc.arenaStaleMu.Lock()
	head := svc.arenaStaleOrder[0]
	svc.arenaStaleMu.Unlock()
	svc.storeArenaStale(cache.Key("arena-player", "tw", "9", "9", "20000000001", "1"), arenaStalePayloadFor("20000000001"), base)
	assertArenaStaleIndexConsistent(t, svc)
	svc.arenaStaleMu.Lock()
	_, headStillThere := svc.arenaStale[head]
	svc.arenaStaleMu.Unlock()
	if headStillThere {
		t.Fatal("FIFO eviction did not remove the head key from map")
	}
}

func TestRound15PurgePrefixClearsArenaStaleFallback(t *testing.T) {
	st, err := cloudstore.Open(filepath.Join(t.TempDir(), "arena-stale.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := cache.New(st)
	defer c.Close()

	svc := &Service{
		cache: c,
		cfg:   config.Config{CacheTTLEvent: time.Minute},
	}
	key2 := cache.Key("arena-player", "tw", "2", "1", "20000000001", "5")
	key3 := cache.Key("arena-player", "tw", "3", "1", "20000000001", "5")
	otherRegion := cache.Key("arena-player", "jp", "2", "1", "123456789", "5")
	svc.storeArenaStale(key2, arenaStalePayloadFor("20000000001"), time.Now())
	svc.storeArenaStale(key3, arenaStalePayloadFor("20000000001"), time.Now())
	svc.storeArenaStale(otherRegion, arenaStalePayloadFor("123456789"), time.Now())

	if _, err := svc.PurgePrefix(context.Background(), "arena-player:tw:2:"); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.loadArenaStale(key2, "arena_lookup_unavailable", time.Now()); ok {
		t.Fatal("purged arena-player:tw:2: snapshot still served from arenaStale")
	}
	if _, ok := svc.loadArenaStale(key3, "arena_lookup_unavailable", time.Now()); !ok {
		t.Fatal("unrelated season snapshot wrongly evicted by prefix purge")
	}
	if _, ok := svc.loadArenaStale(otherRegion, "arena_lookup_unavailable", time.Now()); !ok {
		t.Fatal("unrelated region snapshot wrongly evicted by prefix purge")
	}
	assertArenaStaleIndexConsistent(t, svc)

	// Full-prefix purge must clear remaining arena snapshots too.
	if _, err := svc.PurgePrefix(context.Background(), "arena-player:"); err != nil {
		t.Fatal(err)
	}
	svc.arenaStaleMu.Lock()
	remaining := len(svc.arenaStale)
	svc.arenaStaleMu.Unlock()
	if remaining != 0 {
		t.Fatalf("full arena-player: purge left %d arenaStale entries", remaining)
	}
}
