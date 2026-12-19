package cache

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCacheCloseCancelsAndJoinsActiveFlight(t *testing.T) {
	c := New(newFakeBackend())
	started := make(chan struct{})
	exited := make(chan struct{})
	fetchDone := make(chan error, 1)
	go func() {
		_, err := c.FetchJSON(context.Background(), "shared:key", time.Minute, func(ctx context.Context) ([]byte, error) {
			close(started)
			<-ctx.Done()
			close(exited)
			return nil, ctx.Err()
		})
		fetchDone <- err
	}()
	<-started

	closed := make(chan struct{})
	go func() {
		c.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Cache.Close did not wait for/cancel the active flight")
	}
	select {
	case <-exited:
	default:
		t.Fatal("active loader was not canceled before Close returned")
	}
	select {
	case err := <-fetchDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("in-flight fetch error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight fetch did not return after Close")
	}
	if _, err := c.FetchJSON(context.Background(), "shared:key", time.Minute, func(context.Context) ([]byte, error) {
		t.Fatal("closed cache invoked loader")
		return nil, nil
	}); !errors.Is(err, ErrCacheClosed) {
		t.Fatalf("fetch after Close = %v, want ErrCacheClosed", err)
	}
}
