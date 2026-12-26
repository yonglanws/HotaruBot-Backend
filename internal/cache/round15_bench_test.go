package cache

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/store"
)

func BenchmarkRound15CacheL1Hit(b *testing.B) {
	st, err := store.Open(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	c := New(st)
	ctx := context.Background()
	loader := func(context.Context) ([]byte, error) {
		return []byte(`{"v":1}`), nil
	}
	if _, _, err := c.FetchBytes(ctx, "bench:k", time.Minute, "application/json", loader); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		v, _, err := c.FetchBytes(ctx, "bench:k", time.Minute, "application/json", loader)
		if err != nil || len(v) == 0 {
			b.Fatal("cache miss during L1 benchmark")
		}
	}
}
