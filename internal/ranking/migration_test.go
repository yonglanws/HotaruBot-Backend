package ranking

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenRefusesNewerSchemaVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ranking.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL);
INSERT INTO schema_migrations(version, applied_at) VALUES (?, 1800000000)`, schemaVersion+1); err != nil {
		t.Fatalf("prepare newer schema: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(path)
	if err == nil || store != nil {
		if store != nil {
			_ = store.Close()
		}
		t.Fatal("expected Open to refuse a database newer than the binary")
	}
	if !strings.Contains(err.Error(), "newer than supported") {
		t.Fatalf("unexpected error: %v", err)
	}
	// The refused open must not have changed the recorded version.
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var version int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != schemaVersion+1 {
		t.Fatalf("schema version changed: got %d err=%v, want %d", version, err, schemaVersion+1)
	}
}

func TestMigrationAddsIntervalOverrideToExistingState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ranking.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL);
INSERT INTO schema_migrations(version, applied_at) VALUES (1, 1800000000);
CREATE TABLE ranking_sampler_state (
  region TEXT NOT NULL,
  event_id INTEGER NOT NULL,
  last_attempt_at INTEGER NOT NULL DEFAULT 0,
  last_success_at INTEGER NOT NULL DEFAULT 0,
  consecutive_failures INTEGER NOT NULL DEFAULT 0,
  next_due_at INTEGER NOT NULL DEFAULT 0,
  interval_seconds INTEGER NOT NULL DEFAULT 60,
  last_error TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (region, event_id)
);
INSERT INTO ranking_sampler_state(region,event_id,last_success_at,next_due_at,interval_seconds)
VALUES ('tw',42,1799999999,1800000060,60);
`); err != nil {
		t.Fatalf("prepare legacy schema: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(path)
	if err != nil {
		t.Fatalf("open migrated store: %v", err)
	}
	defer func() { _ = store.Close() }()
	state, ok, err := store.State(context.Background(), "tw", 42)
	if err != nil || !ok {
		t.Fatalf("state: ok=%v err=%v", ok, err)
	}
	if state.LastSuccessAt != 1799999999 || state.IntervalOverride != 0 || state.IntervalSecond != 60 {
		t.Fatalf("legacy state changed by migration: %+v", state)
	}
	state.IntervalOverride = 300
	state.IntervalSecond = 300
	if err := store.SaveState(context.Background(), state); err != nil {
		t.Fatal(err)
	}
	got, ok, err := store.State(context.Background(), "tw", 42)
	if err != nil || !ok || got.IntervalOverride != 300 || got.IntervalSecond != 300 {
		t.Fatalf("persisted override: %+v ok=%v err=%v", got, ok, err)
	}
	var version int
	if err := store.DB().QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("schema version=%d err=%v, want %d", version, err, schemaVersion)
	}
}
