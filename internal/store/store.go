package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound             = errors.New("not found")
	ErrBindingChanged       = errors.New("binding changed; read the current binding and import again")
	ErrBindingLimitExceeded = errors.New("binding limit exceeded for region")
)

// cloudSchemaVersion is the newest SQLite schema this binary can read and
// migrate. A database written by a newer binary must fail closed instead of
// being treated as an older layout or having its user_version rewritten.
const cloudSchemaVersion = 6

// Store wraps SQLite with a serialized single-connection writer pool and a
// bounded reader pool so WAL reads do not contend with background cache writes.
type Store struct {
	writeDB *sql.DB
	readDB  *sql.DB

	// summaryCipher encrypts save_imports.summary_json at rest. It is optional
	// so store unit tests and embedded tools can keep using plaintext JSON;
	// production bootstrap installs the same AES-256-GCM box as player_blob.
	summaryCipher SummaryCipher
}

// SummaryCipher encrypts and decrypts derived save summaries at rest.
type SummaryCipher interface {
	Encrypt([]byte) ([]byte, error)
	Decrypt([]byte) ([]byte, error)
}

// SetSummaryCipher installs the cipher used for save summaries. Call before
// serving requests; bootstrap calls it immediately after opening the store.
func (s *Store) SetSummaryCipher(cipher SummaryCipher) {
	s.summaryCipher = cipher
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
	if !inMemory && runtime.GOOS != "windows" {
		// Tighten SQLite file permissions to owner-only even when a pre-existing
		// DB file was created under a permissive umask (0644). Unencrypted
		// platform_user_id columns live here alongside encrypted blobs.
		dbFile := path
		if idx := strings.IndexByte(dbFile, '?'); idx >= 0 {
			dbFile = dbFile[:idx]
		}
		for _, f := range []string{dbFile, dbFile + "-wal", dbFile + "-shm"} {
			_ = os.Chmod(f, 0o600)
		}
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
CREATE TABLE IF NOT EXISTS binding_links (
  ticket_hash TEXT PRIMARY KEY,
  platform TEXT NOT NULL,
  platform_user_id TEXT NOT NULL,
  expires_at INTEGER NOT NULL,
  state TEXT NOT NULL CHECK(state IN ('pending','completed','expired')),
  results_json TEXT NOT NULL DEFAULT '',
  UNIQUE(platform, platform_user_id)
);
CREATE INDEX IF NOT EXISTS binding_links_expiry ON binding_links(expires_at);
`
	var preVersion int
	if err := s.writeDB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&preVersion); err != nil {
		return err
	}
	if preVersion > cloudSchemaVersion {
		return fmt.Errorf("sqlite schema version %d is newer than supported version %d", preVersion, cloudSchemaVersion)
	}
	fkDisabled := false
	if preVersion < 3 {
		// Rebuilding bindings while save_imports holds a foreign key requires
		// disabling foreign_keys outside the transaction so save_imports keeps
		// its reference to bindings(id) ON DELETE CASCADE.
		if _, err := s.writeDB.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
			return fmt.Errorf("disable foreign keys for migration: %w", err)
		}
		fkDisabled = true
		defer func() {
			if fkDisabled {
				_, _ = s.writeDB.ExecContext(context.Background(), "PRAGMA foreign_keys = ON")
			}
		}()
	}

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
	if version > cloudSchemaVersion {
		return fmt.Errorf("sqlite schema version %d is newer than supported version %d", version, cloudSchemaVersion)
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
	if version < 3 {
		const multiAccountBindings = `
CREATE TABLE bindings_v3 (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  platform TEXT NOT NULL,
  platform_user_id TEXT NOT NULL,
  region TEXT NOT NULL,
  profile_id TEXT NOT NULL,
  player_id TEXT NOT NULL DEFAULT '',
  display_name TEXT NOT NULL DEFAULT '',
  slot_order INTEGER NOT NULL DEFAULT 1,
  is_primary INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  generation INTEGER NOT NULL DEFAULT 1,
  UNIQUE(platform, platform_user_id, region, profile_id)
);
INSERT INTO bindings_v3(id, platform, platform_user_id, region, profile_id, player_id, display_name, slot_order, is_primary, created_at, generation)
SELECT id, platform, platform_user_id, region, profile_id, player_id, display_name, 1, 1, created_at, generation
FROM bindings;
DROP TABLE bindings;
ALTER TABLE bindings_v3 RENAME TO bindings;
CREATE UNIQUE INDEX IF NOT EXISTS idx_bindings_primary_per_region
  ON bindings(platform, platform_user_id, region)
  WHERE is_primary = 1;
CREATE INDEX IF NOT EXISTS idx_bindings_user_region_slot
  ON bindings(platform, platform_user_id, region, slot_order, id);
CREATE TABLE IF NOT EXISTS user_preferences (
  platform TEXT NOT NULL,
  platform_user_id TEXT NOT NULL,
  default_region TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL,
  PRIMARY KEY(platform, platform_user_id)
);
PRAGMA user_version=3;`
		if _, err := tx.ExecContext(ctx, multiAccountBindings); err != nil {
			return fmt.Errorf("migrate multi-account bindings: %w", err)
		}
	}
	if version < 4 {
		// The source version records which upstream save content a snapshot
		// was imported from. Existing rows keep an empty version and are
		// refreshed on the next verified access.
		const sourceVersionColumns = `
ALTER TABLE save_imports ADD COLUMN source_version TEXT NOT NULL DEFAULT '';
ALTER TABLE save_imports ADD COLUMN source_uploaded_at INTEGER NOT NULL DEFAULT 0;
PRAGMA user_version=4;`
		if _, err := tx.ExecContext(ctx, sourceVersionColumns); err != nil {
			return fmt.Errorf("migrate save source versions: %w", err)
		}
	}
	if version < 5 {
		// slot_order is the user-visible slot number, so collapse any gaps
		// left by older deletions; started_at backs the pairing start cooldown.
		if _, err := tx.ExecContext(ctx, `ALTER TABLE binding_links ADD COLUMN started_at INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("migrate binding link cooldown: %w", err)
		}
		if err := normalizeAllBindingSlots(ctx, tx); err != nil {
			return fmt.Errorf("normalize binding slots: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version=5`); err != nil {
			return fmt.Errorf("bump schema version: %w", err)
		}
	}
	if version < 6 {
		// Canonical QQ identity: numeric QQ senders share platform "qq" across
		// all adapter instances. proof_platform preserves the subject namespace
		// that existing StarMoe save proofs were minted under.
		if _, err := tx.ExecContext(ctx, `ALTER TABLE bindings ADD COLUMN proof_platform TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add binding proof platform: %w", err)
		}
		if err := migrateLegacyQQIdentity(ctx, tx); err != nil {
			return fmt.Errorf("migrate legacy QQ identity: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version=6`); err != nil {
			return fmt.Errorf("bump schema version: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if fkDisabled {
		fkDisabled = false
		if _, err := s.writeDB.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
			return fmt.Errorf("re-enable foreign keys after migration: %w", err)
		}
	}
	return nil
}
