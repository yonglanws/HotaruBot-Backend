package store

import (
	"bytes"
	"testing"
	"time"
)

func TestCacheStoreEnforcesPayloadRowAndByteBounds(t *testing.T) {
	oldPayload, oldRows, oldBytes := cacheMaxPayloadBytes, cacheMaxRows, cacheMaxTotalBytes
	t.Cleanup(func() {
		cacheMaxPayloadBytes, cacheMaxRows, cacheMaxTotalBytes = oldPayload, oldRows, oldBytes
	})
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()

	cacheMaxPayloadBytes = 16
	if err := st.CacheSet(ctx, "too-big", bytes.Repeat([]byte("x"), 17), "application/json", time.Minute); err != nil {
		t.Fatal(err)
	}
	if n, err := st.CacheCount(ctx); err != nil || n != 0 {
		t.Fatalf("oversized payload stored: count=%d err=%v", n, err)
	}

	cacheMaxPayloadBytes = 1 << 20
	cacheMaxRows = 3
	cacheMaxTotalBytes = 1 << 20
	for i := 0; i < 5; i++ {
		key := "row-" + string(rune('a'+i))
		if err := st.CacheSet(ctx, key, []byte("value"), "application/json", time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := st.CacheCount(ctx); err != nil || n != 3 {
		t.Fatalf("row bound: count=%d err=%v, want 3", n, err)
	}
	if _, _, _, ok, err := st.CacheGet(ctx, "row-e"); err != nil || !ok {
		t.Fatalf("newest row was evicted: ok=%v err=%v", ok, err)
	}

	cacheMaxRows = 100
	cacheMaxTotalBytes = 20
	for i := 0; i < 4; i++ {
		key := "byte-" + string(rune('a'+i))
		if err := st.CacheSet(ctx, key, bytes.Repeat([]byte("x"), 8), "application/json", time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	var total int64
	if err := st.readDB.QueryRowContext(ctx, `SELECT COALESCE(SUM(length(payload)),0) FROM cache`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total > cacheMaxTotalBytes {
		t.Fatalf("total cache bytes %d exceed bound %d", total, cacheMaxTotalBytes)
	}
}
