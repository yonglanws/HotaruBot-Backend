package cache

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPurgePrefixDoesNotBlockUnrelatedFetchDuringDelete(t *testing.T) {
	backend := &blockingPurgeBackend{
		fakeBackend:   newFakeBackend(),
		deleteStarted: make(chan struct{}),
		deleteRelease: make(chan struct{}),
	}
	c := New(backend)
	ctx := context.Background()
	if _, err := c.FetchJSON(ctx, "profile:tw:1", time.Minute, func(context.Context) ([]byte, error) {
		return []byte(`{"stale":true}`), nil
	}); err != nil {
		t.Fatal(err)
	}
	purgeDone := make(chan error, 1)
	go func() {
		_, err := c.PurgePrefix(ctx, "profile:")
		purgeDone <- err
	}()
	<-backend.deleteStarted

	result := make(chan fetchOutcome, 1)
	go func() {
		payload, err := c.FetchJSON(ctx, "card:tw:1", time.Minute, func(context.Context) ([]byte, error) {
			return []byte(`{"card":true}`), nil
		})
		result <- fetchOutcome{string(payload), err}
	}()
	select {
	case got := <-result:
		if got.err != nil || got.payload != `{"card":true}` {
			t.Fatalf("unrelated fetch = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("unrelated fetch blocked on a slow PurgePrefix backend delete")
	}

	close(backend.deleteRelease)
	if err := <-purgeDone; err != nil {
		t.Fatal(err)
	}
}

func TestFetchJSONWithNegativeSkipsEntryDuringActivePurge(t *testing.T) {
	c := New(newFakeBackend())
	miss := errors.New("gone")
	isNegative := func(error) bool { return true }
	const key = "profile:tw:7"
	if _, err := c.FetchJSONWithNegative(context.Background(), key, time.Minute, time.Minute,
		func(context.Context) ([]byte, error) { return nil, miss }, isNegative); !errors.Is(err, miss) {
		t.Fatalf("seed fetch = %v", err)
	}

	// Hold the L1 lock so PurgePrefix registers its gate and then blocks in its
	// first memory clear. A concurrent lookup must not replay the stale entry.
	c.mu.Lock()
	locked := true
	defer func() {
		if locked {
			c.mu.Unlock()
		}
	}()
	purgeDone := make(chan error, 1)
	go func() {
		_, err := c.PurgePrefix(context.Background(), "profile:")
		purgeDone <- err
	}()
	deadline := time.Now().Add(time.Second)
	for !c.purgeActive(key) {
		if time.Now().After(deadline) {
			t.Fatal("purge gate was not registered")
		}
		time.Sleep(time.Millisecond)
	}

	freshStarted := make(chan struct{})
	result := make(chan fetchOutcome, 1)
	go func() {
		payload, err := c.FetchJSONWithNegative(context.Background(), key, time.Minute, time.Minute,
			func(context.Context) ([]byte, error) {
				close(freshStarted)
				return []byte(`{"fresh":true}`), nil
			}, isNegative)
		result <- fetchOutcome{string(payload), err}
	}()
	select {
	case <-freshStarted:
	case got := <-result:
		t.Fatalf("lookup served stale negative during active purge: %+v", got)
	case <-time.After(time.Second):
		t.Fatal("fresh loader was not called during active purge")
	}
	c.mu.Unlock()
	locked = false
	select {
	case got := <-result:
		if got.err != nil || got.payload != `{"fresh":true}` {
			t.Fatalf("fresh lookup = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("fresh lookup did not finish")
	}
	select {
	case err := <-purgeDone:
		if err != nil {
			t.Fatalf("purge: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("purge did not finish")
	}
}
