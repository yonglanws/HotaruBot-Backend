package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound       = errors.New("not found")
	ErrBindingChanged = errors.New("binding changed; read the current binding and import again")
)

// Store wraps SQLite with a serialized single-connection writer pool and a
// bounded reader pool so WAL reads do not contend with background cache writes.
type Store struct {
	writeDB *sql.DB
	readDB  *sql.DB
}

type scanner interface {
	Scan(dest ...any) error
}

func Open(path string) (*Store, error) {
	inMemory := path == ":memory:" || strings.Contains(path, "mode=memory")
	if !inMemory {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("create database directory: %w", err)
		}
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	dsn := path + sep + "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	writeDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite writer: %w", err)
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	writeDB.SetConnMaxLifetime(0)

	readDB := writeDB
	if !inMemory {
		readDB, err = sql.Open("sqlite", dsn)
		if err != nil {
			_ = writeDB.Close()
			return nil, fmt.Errorf("open sqlite reader: %w", err)
		}
		readDB.SetMaxOpenConns(4)
		readDB.SetMaxIdleConns(4)
		readDB.SetConnMaxLifetime(0)
	}

	s := &Store{writeDB: writeDB, readDB: readDB}
	if err := s.migrate(context.Background()); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	var err error
	if s.readDB != nil && s.readDB != s.writeDB {
		err = errors.Join(err, s.readDB.Close())
	}
	if s.writeDB != nil {
		err = errors.Join(err, s.writeDB.Close())
	}
	return err
}

func (s *Store) Ping(ctx context.Context) error {
	if err := s.writeDB.PingContext(ctx); err != nil {
		return err
	}
	if s.readDB != nil && s.readDB != s.writeDB {
		return s.readDB.PingContext(ctx)
	}
	return nil
}

func (s *Store) DB() *sql.DB { return s.writeDB }

func (s *Store) migrate(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS bindings (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  platform TEXT NOT NULL,
  platform_user_id TEXT NOT NULL,
  region TEXT NOT NULL,
  profile_id TEXT NOT NULL,
  player_id TEXT NOT NULL DEFAULT '',
  display_name TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  UNIQUE(platform, platform_user_id, region)
);
CREATE TABLE IF NOT EXISTS save_imports (
  binding_id INTEGER PRIMARY KEY,
  save_server TEXT NOT NULL,
  account_id TEXT NOT NULL,
  sha256 TEXT NOT NULL,
  player_blob BLOB NOT NULL,
  summary_json TEXT NOT NULL,
  imported_at INTEGER NOT NULL,
  FOREIGN KEY(binding_id) REFERENCES bindings(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS cache (
  key TEXT PRIMARY KEY,
  payload BLOB NOT NULL,
  content_type TEXT NOT NULL DEFAULT 'application/json',
  fetched_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS cache_expires_at ON cache(expires_at);
CREATE TABLE IF NOT EXISTS deck_jobs (
  id TEXT PRIMARY KEY,
  binding_id INTEGER NOT NULL,
  region TEXT NOT NULL,
  event_id INTEGER NOT NULL,
  song_id INTEGER NOT NULL DEFAULT 0,
  difficulty TEXT NOT NULL DEFAULT '',
  goal_json TEXT NOT NULL DEFAULT '{}',
  status TEXT NOT NULL,
  result_json TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS deck_jobs_binding ON deck_jobs(binding_id, created_at DESC);
CREATE INDEX IF NOT EXISTS deck_jobs_created_at ON deck_jobs(created_at);
`
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return err
	}
	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version < 1 {
		// Legacy blobs have no verifiable download target. Leave them encrypted
		// and ineligible. Even a binding without a blob could have been
		// recreated by an old import racing with deletion, so its cached
		// display fields are not evidence of a public profile lookup.
		const bindingGenerations = `
ALTER TABLE bindings ADD COLUMN generation INTEGER NOT NULL DEFAULT 1;
ALTER TABLE save_imports ADD COLUMN binding_generation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE save_imports ADD COLUMN download_profile_id TEXT NOT NULL DEFAULT '';
UPDATE bindings SET player_id='', display_name='';
PRAGMA user_version=1;`
		if _, err := tx.ExecContext(ctx, bindingGenerations); err != nil {
			return fmt.Errorf("migrate binding generations: %w", err)
		}
	}
	if version < 2 {
		// O-01 pinned a profile and a binding generation, not a save owner.
		// Do not backfill proof or stamp old ciphertext or jobs as eligible.
		const ownerProofColumns = `
ALTER TABLE save_imports ADD COLUMN proof_app_id TEXT NOT NULL DEFAULT '';
ALTER TABLE save_imports ADD COLUMN proof_version TEXT NOT NULL DEFAULT '';
ALTER TABLE save_imports ADD COLUMN snapshot_version INTEGER NOT NULL DEFAULT 0;
ALTER TABLE deck_jobs ADD COLUMN binding_generation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE deck_jobs ADD COLUMN snapshot_version INTEGER NOT NULL DEFAULT 0;
ALTER TABLE deck_jobs ADD COLUMN proof_version TEXT NOT NULL DEFAULT '';
PRAGMA user_version=2;`
		if _, err := tx.ExecContext(ctx, ownerProofColumns); err != nil {
			return fmt.Errorf("migrate save ownership: %w", err)
		}
	}
	return tx.Commit()
}
