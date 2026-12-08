package ranking

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "ranking.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func mustUpsertEvent(t *testing.T, store *Store, event Event) {
	t.Helper()
	event.UpdatedAt = 1_800_000_000
	if _, err := store.UpsertEvents(context.Background(), []Event{event}); err != nil {
		t.Fatalf("upsert event: %v", err)
	}
}

func countSamples(t *testing.T, store *Store, source string) int {
	t.Helper()
	var count int
	if err := store.readDB.QueryRow(
		`SELECT COUNT(*) FROM ranking_samples WHERE source = ?`, source).Scan(&count); err != nil {
		t.Fatalf("count samples: %v", err)
	}
	return count
}

func countPollLogs(t *testing.T, store *Store, result string) int {
	t.Helper()
	var count int
	if err := store.readDB.QueryRow(
		`SELECT COUNT(*) FROM ranking_poll_log WHERE result = ?`, result).Scan(&count); err != nil {
		t.Fatalf("count poll log: %v", err)
	}
	return count
}
