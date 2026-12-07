package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"hotarubot/ournotes-cloud/internal/model"
)

var ErrNotFound = errors.New("not found")

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}
	dsn := path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(0)
	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) DB() *sql.DB { return s.db }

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
	_, err := s.db.ExecContext(ctx, schema)
	return err
}

// ---- bindings -------------------------------------------------------------

func (s *Store) UpsertBinding(ctx context.Context, b model.Binding) (model.Binding, error) {
	now := time.Now().UTC()
	if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO bindings(platform, platform_user_id, region, profile_id, player_id, display_name, created_at)
VALUES(?,?,?,?,?,?,?)
ON CONFLICT(platform, platform_user_id, region) DO UPDATE SET
  profile_id=excluded.profile_id,
  player_id=excluded.player_id,
  display_name=excluded.display_name`,
		b.Platform, b.PlatformUserID, b.Region, b.ProfileID, b.PlayerID, b.DisplayName, b.CreatedAt.Unix())
	if err != nil {
		return model.Binding{}, err
	}
	return s.GetBindingByUser(ctx, b.Platform, b.PlatformUserID, b.Region)
}

func (s *Store) GetBinding(ctx context.Context, id int64) (model.Binding, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, platform, platform_user_id, region, profile_id, player_id, display_name, created_at
FROM bindings WHERE id=?`, id)
	return scanBinding(row)
}

func (s *Store) GetBindingByUser(ctx context.Context, platform, userID, region string) (model.Binding, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, platform, platform_user_id, region, profile_id, player_id, display_name, created_at
FROM bindings WHERE platform=? AND platform_user_id=? AND region=?`, platform, userID, region)
	return scanBinding(row)
}

func (s *Store) ListBindings(ctx context.Context, platform, userID string) ([]model.Binding, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, platform, platform_user_id, region, profile_id, player_id, display_name, created_at
FROM bindings WHERE platform=? AND platform_user_id=? ORDER BY region`, platform, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Binding
	for rows.Next() {
		b, err := scanBinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) CountBindings(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM bindings`).Scan(&n)
	return n, err
}

func (s *Store) CountSaveImports(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM save_imports`).Scan(&n)
	return n, err
}

func (s *Store) DeleteBinding(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM bindings WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanBinding(row scanner) (model.Binding, error) {
	var b model.Binding
	var created int64
	if err := row.Scan(&b.ID, &b.Platform, &b.PlatformUserID, &b.Region, &b.ProfileID, &b.PlayerID, &b.DisplayName, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.Binding{}, ErrNotFound
		}
		return model.Binding{}, err
	}
	b.CreatedAt = time.Unix(created, 0).UTC()
	return b, nil
}

// ---- save imports ---------------------------------------------------------

func (s *Store) UpsertSaveImport(ctx context.Context, bindingID int64, saveServer, accountID, sha256 string, playerBlob []byte, summary model.InventorySummary, importedAt time.Time) error {
	summaryJSON, err := json.Marshal(summary)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO save_imports(binding_id, save_server, account_id, sha256, player_blob, summary_json, imported_at)
VALUES(?,?,?,?,?,?,?)
ON CONFLICT(binding_id) DO UPDATE SET
  save_server=excluded.save_server,
  account_id=excluded.account_id,
  sha256=excluded.sha256,
  player_blob=excluded.player_blob,
  summary_json=excluded.summary_json,
  imported_at=excluded.imported_at`,
		bindingID, saveServer, accountID, sha256, playerBlob, string(summaryJSON), importedAt.Unix())
	return err
}

func (s *Store) GetSaveImport(ctx context.Context, bindingID int64) (playerBlob []byte, summary model.InventorySummary, err error) {
	var summaryJSON string
	var imported int64
	err = s.db.QueryRowContext(ctx, `
SELECT player_blob, summary_json, imported_at FROM save_imports WHERE binding_id=?`, bindingID).
		Scan(&playerBlob, &summaryJSON, &imported)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, model.InventorySummary{}, ErrNotFound
	}
	if err != nil {
		return nil, model.InventorySummary{}, err
	}
	if err := json.Unmarshal([]byte(summaryJSON), &summary); err != nil {
		return nil, model.InventorySummary{}, fmt.Errorf("decode inventory summary: %w", err)
	}
	if summary.ImportedAt.IsZero() {
		summary.ImportedAt = time.Unix(imported, 0).UTC()
	}
	return playerBlob, summary, nil
}

// ---- cache ----------------------------------------------------------------

func (s *Store) CacheGet(ctx context.Context, key string) ([]byte, string, bool, error) {
	var payload []byte
	var contentType string
	var expires int64
	err := s.db.QueryRowContext(ctx, `SELECT payload, content_type, expires_at FROM cache WHERE key=?`, key).
		Scan(&payload, &contentType, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	if time.Now().Unix() >= expires {
		return nil, "", false, nil
	}
	return payload, contentType, true, nil
}

func (s *Store) CacheSet(ctx context.Context, key string, payload []byte, contentType string, ttl time.Duration) error {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO cache(key, payload, content_type, fetched_at, expires_at) VALUES(?,?,?,?,?)
ON CONFLICT(key) DO UPDATE SET
  payload=excluded.payload,
  content_type=excluded.content_type,
  fetched_at=excluded.fetched_at,
  expires_at=excluded.expires_at`,
		key, payload, contentType, now.Unix(), now.Add(ttl).Unix())
	return err
}

func (s *Store) CacheDeletePrefix(ctx context.Context, prefix string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM cache WHERE key LIKE ?`, prefix+"%")
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) CachePurgeExpired(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM cache WHERE expires_at <= ?`, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) CacheCount(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cache WHERE expires_at > ?`, time.Now().Unix()).Scan(&n)
	return n, err
}

// ---- deck jobs ------------------------------------------------------------

func (s *Store) CreateDeckJob(ctx context.Context, job model.DeckJob) error {
	goal := string(job.Goal)
	if goal == "" {
		goal = "{}"
	}
	now := time.Now().UTC()
	if job.CreatedAt.IsZero() {
		job.CreatedAt = now
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO deck_jobs(id, binding_id, region, event_id, song_id, difficulty, goal_json, status, result_json, error, created_at, updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		job.ID, job.BindingID, job.Region, job.EventID, job.SongID, job.Difficulty, goal,
		job.Status, "", job.Error, job.CreatedAt.Unix(), now.Unix())
	return err
}

func (s *Store) UpdateDeckJob(ctx context.Context, id, status string, result json.RawMessage, jobErr string) error {
	if result == nil {
		result = json.RawMessage("")
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE deck_jobs SET status=?, result_json=?, error=?, updated_at=? WHERE id=?`,
		status, string(result), jobErr, time.Now().Unix(), id)
	return err
}

// FailStaleDeckJobs closes jobs that were queued or running when the process
// stopped. Their worker call is gone, so leaving them queued would make them
// look live forever.
func (s *Store) FailStaleDeckJobs(ctx context.Context, message string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
UPDATE deck_jobs SET status='failed', error=?, updated_at=? WHERE status IN ('queued','running')`,
		message, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PurgeDeckJobs deletes jobs older than before while keeping the newest keep
// jobs for every binding.
func (s *Store) PurgeDeckJobs(ctx context.Context, before time.Time, keep int) (int64, error) {
	if keep < 0 {
		keep = 0
	}
	res, err := s.db.ExecContext(ctx, `
DELETE FROM deck_jobs
WHERE created_at < ?
  AND id NOT IN (
    SELECT id FROM (
      SELECT id, ROW_NUMBER() OVER (PARTITION BY binding_id ORDER BY created_at DESC) AS rn
      FROM deck_jobs
    ) WHERE rn <= ?
  )`, before.Unix(), keep)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) GetDeckJob(ctx context.Context, id string) (model.DeckJob, error) {
	var job model.DeckJob
	var goal, result string
	var created, updated int64
	err := s.db.QueryRowContext(ctx, `
SELECT id, binding_id, region, event_id, song_id, difficulty, goal_json, status, result_json, error, created_at, updated_at
FROM deck_jobs WHERE id=?`, id).
		Scan(&job.ID, &job.BindingID, &job.Region, &job.EventID, &job.SongID, &job.Difficulty, &goal,
			&job.Status, &result, &job.Error, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return model.DeckJob{}, ErrNotFound
	}
	if err != nil {
		return model.DeckJob{}, err
	}
	job.Goal = json.RawMessage(goal)
	if result != "" {
		job.Result = json.RawMessage(result)
	}
	job.CreatedAt = time.Unix(created, 0).UTC()
	job.UpdatedAt = time.Unix(updated, 0).UTC()
	return job, nil
}
