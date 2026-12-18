package cache

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

func TestFetchJSONWithNegativeReplaysDefinitiveMiss(t *testing.T) {
	c := New(newFakeBackend())
	miss := errors.New("profile not found")
	loads := 0
	loader := func(context.Context) ([]byte, error) {
		loads++
		return nil, miss
	}
	isNegative := func(err error) bool { return errors.Is(err, miss) }

	for i := 0; i < 2; i++ {
		payload, err := c.FetchJSONWithNegative(context.Background(), "profile:tw:1", time.Minute, 20*time.Second, loader, isNegative)
		if !errors.Is(err, miss) || len(payload) != 0 {
			t.Fatalf("call %d = %q, %v; want the remembered miss", i+1, payload, err)
		}
	}
	if loads != 1 {
		t.Fatalf("loads = %d, want 1", loads)
	}
	// A negative hit is not a miss: it never reached the loader.
	if stats := c.Stats(); stats.Misses != 1 || stats.MemoryHits != 0 || stats.StoreHits != 0 {
		t.Fatalf("negative hit changed stats: %+v", stats)
	}
}

func TestFetchJSONWithNegativeIgnoresNonNegativeErrors(t *testing.T) {
	c := New(newFakeBackend())
	transient := errors.New("temporary failure")
	loads := 0
	loader := func(context.Context) ([]byte, error) {
		loads++
		return nil, transient
	}
	isNegative := func(error) bool { return false }

	for i := 0; i < 2; i++ {
		if _, err := c.FetchJSONWithNegative(context.Background(), "profile:tw:2", time.Minute, 20*time.Second, loader, isNegative); !errors.Is(err, transient) {
			t.Fatalf("call %d err = %v", i+1, err)
		}
	}
	if loads != 2 {
		t.Fatalf("loads = %d, want 2 (a rejected error must not be remembered)", loads)
	}
	if _, ok := c.negativeResult("profile:tw:2"); ok {
		t.Fatal("rejected error was remembered")
	}
}

func TestFetchJSONWithNegativeChecksContextBeforeHit(t *testing.T) {
	c := New(newFakeBackend())
	miss := errors.New("gone")
	loader := func(context.Context) ([]byte, error) { return nil, miss }
	isNegative := func(error) bool { return true }
	const key = "profile:tw:3"
	if _, err := c.FetchJSONWithNegative(context.Background(), key, time.Minute, time.Minute, loader, isNegative); !errors.Is(err, miss) {
		t.Fatalf("seed fetch = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.FetchJSONWithNegative(ctx, key, time.Minute, time.Minute, loader, isNegative); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled call = %v, want context.Canceled before the negative hit", err)
	}
}

func TestFetchJSONWithNegativeExpiresAndClearsOnSuccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := New(newFakeBackend())
		miss := errors.New("gone")
		loads := 0
		fail := true
		loader := func(context.Context) ([]byte, error) {
			loads++
			if fail {
				return nil, miss
			}
			return []byte(`{"id":"1"}`), nil
		}
		isNegative := func(err error) bool { return errors.Is(err, miss) }
		const key = "profile:tw:4"

		if _, err := c.FetchJSONWithNegative(t.Context(), key, time.Minute, 20*time.Second, loader, isNegative); !errors.Is(err, miss) {
			t.Fatalf("first fetch = %v", err)
		}
		fail = false
		time.Sleep(20 * time.Second)
		synctest.Wait()
		payload, err := c.FetchJSONWithNegative(t.Context(), key, time.Minute, 20*time.Second, loader, isNegative)
		if err != nil || string(payload) != `{"id":"1"}` || loads != 2 {
			t.Fatalf("fetch after negative expiry = %q, %v, loads=%d", payload, err, loads)
		}
		if _, ok := c.negativeResult(key); ok {
			t.Fatal("negative entry survived a successful load")
		}
	})
}

func TestFetchJSONWithNegativeStaysBoundedAndFailsOpen(t *testing.T) {
	c := New(newFakeBackend())
	miss := errors.New("gone")
	loader := func(context.Context) ([]byte, error) { return nil, miss }
	isNegative := func(error) bool { return true }
	for i := 0; i <= defaultMaxNegativeEntries; i++ {
		key := Key("profile", "tw", strconv.Itoa(i))
		if _, err := c.FetchJSONWithNegative(context.Background(), key, time.Minute, time.Minute, loader, isNegative); !errors.Is(err, miss) {
			t.Fatalf("key %d = %v", i, err)
		}
	}
	if got := len(c.negative); got != defaultMaxNegativeEntries {
		t.Fatalf("negative entries = %d, want the %d cap", got, defaultMaxNegativeEntries)
	}
	// The overflow key is still answered from upstream on the next call.
	loads := 0
	overflow := Key("profile", "tw", strconv.Itoa(defaultMaxNegativeEntries))
	if _, err := c.FetchJSONWithNegative(context.Background(), overflow, time.Minute, time.Minute, func(context.Context) ([]byte, error) {
		loads++
		return nil, miss
	}, isNegative); !errors.Is(err, miss) || loads != 1 {
		t.Fatalf("overflow key = %v, loads=%d; want one fresh load", err, loads)
	}
}

func TestPurgePrefixClearsNegativeEntries(t *testing.T) {
	c := New(newFakeBackend())
	miss := errors.New("gone")
	loads := 0
	loader := func(context.Context) ([]byte, error) {
		loads++
		return nil, miss
	}
	isNegative := func(error) bool { return true }
	ctx := context.Background()
	const key = "profile:tw:5"
	if _, err := c.FetchJSONWithNegative(ctx, key, time.Minute, time.Minute, loader, isNegative); !errors.Is(err, miss) {
		t.Fatalf("first fetch = %v", err)
	}
	if _, err := c.PurgePrefix(ctx, "profile:"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.FetchJSONWithNegative(ctx, key, time.Minute, time.Minute, loader, isNegative); !errors.Is(err, miss) {
		t.Fatalf("fetch after purge = %v", err)
	}
	if loads != 2 {
		t.Fatalf("loads = %d, want 2 (purge must drop the negative entry)", loads)
	}
}

func TestPurgePrefixPreventsNegativeResurrection(t *testing.T) {
	c := New(newFakeBackend())
	miss := errors.New("gone")
	const key = "profile:tw:6"
	entered := make(chan struct{})
	release := make(chan struct{})
	first := make(chan error, 1)
	inNegativeCheck := func(error) bool {
		close(entered)
		<-release
		return true
	}
	go func() {
		_, err := c.FetchJSONWithNegative(context.Background(), key, time.Minute, time.Minute,
			func(context.Context) ([]byte, error) { return nil, miss }, inNegativeCheck)
		first <- err
	}()
	<-entered
	if _, err := c.PurgePrefix(context.Background(), "profile:"); err != nil {
		t.Fatalf("purge: %v", err)
	}
	close(release)
	if err := <-first; !errors.Is(err, miss) {
		t.Fatalf("first fetch = %v, want miss", err)
	}
	loads := 0
	_, err := c.FetchJSONWithNegative(context.Background(), key, time.Minute, time.Minute,
		func(context.Context) ([]byte, error) {
			loads++
			return nil, miss
		}, func(error) bool { return true })
	if !errors.Is(err, miss) || loads != 1 {
		t.Fatalf("post-purge fetch = %v loads=%d, want one fresh load", err, loads)
	}
}
