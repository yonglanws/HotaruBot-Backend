package ranking

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	_ "modernc.org/sqlite"
)

const (
	schemaVersion       = 2
	samplingLeadSeconds = 60
	samplingTailSeconds = 120

	// stopSamplingAt parks a manually stopped event far in the future.
	stopSamplingAt = int64(1) << 62
)

// Store is the ranking SQLite store: one serialized writer and a small reader
// pool, mirroring internal/store so WAL reads do not contend with sampling.
type Store struct {
	writeDB *sql.DB
	readDB  *sql.DB
}

func Open(path string) (*Store, error) {
	inMemory := path == ":memory:" || strings.Contains(path, "mode=memory")
	if !inMemory {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("create ranking database directory: %w", err)
		}
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	dsn := path + sep + "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	writeDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open ranking sqlite writer: %w", err)
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	writeDB.SetConnMaxLifetime(0)

	readDB := writeDB
	if !inMemory {
		readDB, err = sql.Open("sqlite", dsn)
		if err != nil {
			_ = writeDB.Close()
			return nil, fmt.Errorf("open ranking sqlite reader: %w", err)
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

// DB exposes the writer for the binary's backup command and tests.
func (s *Store) DB() *sql.DB { return s.writeDB }

const schema = `
CREATE TABLE IF NOT EXISTS schema_migrations (
  version    INTEGER PRIMARY KEY,
  applied_at INTEGER NOT NULL
);

-- Event calendar, synced by the plugin. Times are Unix seconds (UTC).
CREATE TABLE IF NOT EXISTS ranking_events (
  region          TEXT    NOT NULL,
  event_id        INTEGER NOT NULL,
  name            TEXT    NOT NULL DEFAULT '',
  event_type      INTEGER NOT NULL DEFAULT 0,
  start_at        INTEGER NOT NULL,
  end_at          INTEGER NOT NULL,
  display_end_at  INTEGER NOT NULL DEFAULT 0,
  ranking_enabled INTEGER NOT NULL DEFAULT 1,
  source          TEXT    NOT NULL DEFAULT 'plugin-masterdata',
  updated_at      INTEGER NOT NULL,
  PRIMARY KEY (region, event_id),
  CHECK (start_at > 0 AND end_at > start_at)
);
CREATE INDEX IF NOT EXISTS ranking_events_window
  ON ranking_events(region, end_at);

-- Per-region tier ladder. Defaults live in code; rows here override them.
CREATE TABLE IF NOT EXISTS ranking_tiers (
  region  TEXT    NOT NULL,
  rank    INTEGER NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  PRIMARY KEY (region, rank)
);

-- Raw samples: rank and score only, never player names or IDs.
CREATE TABLE IF NOT EXISTS ranking_samples (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  region     TEXT    NOT NULL,
  event_id   INTEGER NOT NULL,
  rank       INTEGER NOT NULL,
  score      INTEGER NOT NULL,
  sampled_at INTEGER NOT NULL,
  source     TEXT    NOT NULL DEFAULT 'gateway',
  anomaly    TEXT    NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS ranking_samples_key
  ON ranking_samples(region, event_id, rank, sampled_at);
CREATE INDEX IF NOT EXISTS ranking_samples_rank_time
  ON ranking_samples(region, event_id, rank, sampled_at DESC);

-- Sampler state: restart recovery, health checks and scheduling.
CREATE TABLE IF NOT EXISTS ranking_sampler_state (
  region               TEXT    NOT NULL,
  event_id             INTEGER NOT NULL,
  last_attempt_at      INTEGER NOT NULL DEFAULT 0,
  last_success_at      INTEGER NOT NULL DEFAULT 0,
  consecutive_failures INTEGER NOT NULL DEFAULT 0,
  next_due_at          INTEGER NOT NULL DEFAULT 0,
  interval_seconds     INTEGER NOT NULL DEFAULT 60,
  interval_override_seconds INTEGER NOT NULL DEFAULT 0,
  last_error           TEXT    NOT NULL DEFAULT '',
  PRIMARY KEY (region, event_id)
);

-- One row per sampling attempt. The only source for coverage and gaps.
CREATE TABLE IF NOT EXISTS ranking_poll_log (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  region           TEXT    NOT NULL,
  event_id         INTEGER NOT NULL,
  polled_at        INTEGER NOT NULL,
  interval_seconds INTEGER NOT NULL,
  duration_ms      INTEGER NOT NULL DEFAULT 0,
  tiers_requested  INTEGER NOT NULL DEFAULT 0,
  tiers_returned   INTEGER NOT NULL DEFAULT 0,
  result           TEXT    NOT NULL,
  error_code       TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS ranking_poll_log_event
  ON ranking_poll_log(region, event_id, polled_at);
CREATE INDEX IF NOT EXISTS ranking_poll_log_result
  ON ranking_poll_log(result, polled_at);
`

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.writeDB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		applied_at INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	var version int
	if err := s.writeDB.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version > schemaVersion {
		return fmt.Errorf("ranking database schema version %d is newer than supported version %d", version, schemaVersion)
	}
	if version == schemaVersion {
		return nil
	}
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("apply ranking schema: %w", err)
	}
	if version < 2 {
		hasColumn, err := tableHasColumn(ctx, tx, "ranking_sampler_state", "interval_override_seconds")
		if err != nil {
			return fmt.Errorf("inspect sampler state schema: %w", err)
		}
		if !hasColumn {
			if _, err := tx.ExecContext(ctx,
				`ALTER TABLE ranking_sampler_state ADD COLUMN interval_override_seconds INTEGER NOT NULL DEFAULT 0`); err != nil {
				return fmt.Errorf("add sampler interval override column: %w", err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, applied_at) VALUES (?, strftime('%s','now'))`,
		schemaVersion); err != nil {
		return fmt.Errorf("record schema version: %w", err)
	}
	return tx.Commit()
}

func tableHasColumn(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// UpsertEvents inserts or updates the given calendar rows and returns how many
// rows were processed.
func (s *Store) UpsertEvents(ctx context.Context, events []Event) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO ranking_events
  (region, event_id, name, event_type, start_at, end_at, display_end_at, ranking_enabled, source, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(region, event_id) DO UPDATE SET
  name = excluded.name,
  event_type = excluded.event_type,
  start_at = excluded.start_at,
  end_at = excluded.end_at,
  display_end_at = excluded.display_end_at,
  ranking_enabled = excluded.ranking_enabled,
  source = excluded.source,
  updated_at = excluded.updated_at`)
	if err != nil {
		return 0, err
	}
	defer func() { _ = stmt.Close() }()
	for _, event := range events {
		if _, err := stmt.ExecContext(ctx, event.Region, event.EventID, event.Name,
			event.EventType, event.StartAt, event.EndAt, event.DisplayEndAt,
			boolInt(event.RankingEnabled), event.Source, event.UpdatedAt); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(events), nil
}

// ListEvents returns calendar rows for a region. status is one of upcoming,
// ongoing, ended or all.
func (s *Store) ListEvents(ctx context.Context, region, status string, now int64, limit int) ([]Event, error) {
	query := `SELECT e.region, e.event_id, e.name, e.event_type, e.start_at, e.end_at,
	       e.display_end_at, e.ranking_enabled, e.source, e.updated_at,
	       COALESCE(st.last_success_at, 0)
	FROM ranking_events e
	LEFT JOIN ranking_sampler_state st
	  ON st.region = e.region AND st.event_id = e.event_id
	WHERE e.region = ?`
	args := []any{region}
	switch status {
	case "upcoming":
		query += ` AND e.start_at > ?`
		args = append(args, now)
	case "ongoing":
		query += ` AND e.start_at <= ? AND e.end_at >= ?`
		args = append(args, now, now)
	case "ended":
		query += ` AND e.end_at < ?`
		args = append(args, now)
	}
	query += ` ORDER BY e.start_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Event
	for rows.Next() {
		event, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, event)
	}
	return out, rows.Err()
}

// Event returns one calendar row. The bool is false when the row is absent.
func (s *Store) Event(ctx context.Context, region string, eventID int64) (Event, bool, error) {
	row := s.readDB.QueryRowContext(ctx, `SELECT e.region, e.event_id, e.name, e.event_type,
	       e.start_at, e.end_at, e.display_end_at, e.ranking_enabled, e.source, e.updated_at,
	       COALESCE(st.last_success_at, 0)
	FROM ranking_events e
	LEFT JOIN ranking_sampler_state st
	  ON st.region = e.region AND st.event_id = e.event_id
	WHERE e.region = ? AND e.event_id = ?`, region, eventID)
	event, err := scanEvent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, false, nil
	}
	if err != nil {
		return Event{}, false, err
	}
	return event, true, nil
}

// ActiveEvents returns events whose sampling window is open right now. A
// manually started event with no calendar row is included as long as its state
// row is due; this is the admin escape hatch from §2.4.
func (s *Store) ActiveEvents(ctx context.Context, now int64) ([]Event, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT region, event_id, name, event_type,
	       start_at, end_at, display_end_at, ranking_enabled, source, updated_at, 0
	FROM ranking_events
	WHERE ranking_enabled = 1 AND start_at <= ? AND end_at >= ?
	UNION ALL
	SELECT st.region, st.event_id, '', 0, 0, 0, 0, 1, 'manual', st.last_attempt_at, 0
	FROM ranking_sampler_state st
	WHERE st.next_due_at <= ?
	  AND NOT EXISTS (
	    SELECT 1 FROM ranking_events e
	    WHERE e.region = st.region AND e.event_id = st.event_id
	  )
	ORDER BY region, event_id`, now+samplingLeadSeconds, now-samplingTailSeconds, now)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Event
	for rows.Next() {
		event, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, event)
	}
	return out, rows.Err()
}

// Tiers returns the enabled ladder for a region. An empty result means the
// caller should fall back to the built-in default ladder.
func (s *Store) Tiers(ctx context.Context, region string) ([]int, error) {
	rows, err := s.readDB.QueryContext(ctx,
		`SELECT rank FROM ranking_tiers WHERE region = ? AND enabled = 1 ORDER BY rank`, region)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []int
	for rows.Next() {
		var rank int
		if err := rows.Scan(&rank); err != nil {
			return nil, err
		}
		out = append(out, rank)
	}
	return out, rows.Err()
}

// SetTiers replaces a region's ladder. It does not rewrite history.
func (s *Store) SetTiers(ctx context.Context, region string, ranks []int) error {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM ranking_tiers WHERE region = ?`, region); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO ranking_tiers (region, rank, enabled) VALUES (?, ?, 1)`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, rank := range ranks {
		if _, err := stmt.ExecContext(ctx, region, rank); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// InsertSamples writes samples idempotently: the unique key on
// (region, event_id, rank, sampled_at) turns a duplicate into a no-op.
func (s *Store) InsertSamples(ctx context.Context, samples []Sample) (int, error) {
	if len(samples) == 0 {
		return 0, nil
	}
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO ranking_samples (region, event_id, rank, score, sampled_at, source, anomaly)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT DO NOTHING`)
	if err != nil {
		return 0, err
	}
	defer func() { _ = stmt.Close() }()
	written := 0
	for _, sample := range samples {
		res, err := stmt.ExecContext(ctx, sample.Region, sample.EventID, sample.Rank,
			sample.Score, sample.SampledAt, sample.Source, sample.Anomaly)
		if err != nil {
			return 0, err
		}
		if n, err := res.RowsAffected(); err == nil {
			written += int(n)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return written, nil
}

// LatestSamples returns the newest sample per requested rank.
func (s *Store) LatestSamples(ctx context.Context, region string, eventID int64, ranks []int) (map[int]Sample, error) {
	out := make(map[int]Sample, len(ranks))
	if len(ranks) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(ranks)+2)
	args = append(args, region, eventID)
	for _, rank := range ranks {
		args = append(args, rank)
	}
	query := `SELECT rank, score, sampled_at, source, anomaly FROM (
		SELECT rank, score, sampled_at, source, anomaly,
		       ROW_NUMBER() OVER (PARTITION BY rank ORDER BY sampled_at DESC, id DESC) AS rn
		FROM ranking_samples
		WHERE region = ? AND event_id = ? AND rank IN (` + placeholders(len(ranks)) + `)
	) WHERE rn = 1`
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var sample Sample
		sample.Region = region
		sample.EventID = eventID
		if err := rows.Scan(&sample.Rank, &sample.Score, &sample.SampledAt,
			&sample.Source, &sample.Anomaly); err != nil {
			return nil, err
		}
		out[sample.Rank] = sample
	}
	return out, rows.Err()
}

// SampleAtOrBefore returns the newest sample for a rank at or before at.
func (s *Store) SampleAtOrBefore(ctx context.Context, region string, eventID int64, rank int, at int64) (Sample, bool, error) {
	var sample Sample
	sample.Region = region
	sample.EventID = eventID
	err := s.readDB.QueryRowContext(ctx, `SELECT rank, score, sampled_at, source, anomaly
	FROM ranking_samples
	WHERE region = ? AND event_id = ? AND rank = ? AND sampled_at <= ?
	ORDER BY sampled_at DESC, id DESC LIMIT 1`,
		region, eventID, rank, at).
		Scan(&sample.Rank, &sample.Score, &sample.SampledAt, &sample.Source, &sample.Anomaly)
	if errors.Is(err, sql.ErrNoRows) {
		return Sample{}, false, nil
	}
	if err != nil {
		return Sample{}, false, err
	}
	return sample, true, nil
}

// SamplesAtOrBeforeBatch returns the newest sample per rank at or before its
// per-rank cutoff timestamp in a single query.
func (s *Store) SamplesAtOrBeforeBatch(ctx context.Context, region string, eventID int64, targets map[int]int64) (map[int]Sample, error) {
	out := make(map[int]Sample, len(targets))
	if len(targets) == 0 {
		return out, nil
	}
	ranks := make([]int, 0, len(targets))
	for rank := range targets {
		ranks = append(ranks, rank)
	}
	sort.Ints(ranks)

	var values strings.Builder
	args := make([]any, 0, len(ranks)*2+2)
	for i, rank := range ranks {
		if i > 0 {
			values.WriteByte(',')
		}
		values.WriteString("(?,?)")
		args = append(args, rank, targets[rank])
	}
	args = append(args, region, eventID)

	query := `WITH targets(rank, cutoff) AS (VALUES ` + values.String() + `)
	SELECT rank, score, sampled_at, source, anomaly FROM (
		SELECT s.rank, s.score, s.sampled_at, s.source, s.anomaly,
		       ROW_NUMBER() OVER (PARTITION BY s.rank ORDER BY s.sampled_at DESC, s.id DESC) AS rn
		FROM ranking_samples s
		JOIN targets t ON s.rank = t.rank
		WHERE s.region = ? AND s.event_id = ? AND s.sampled_at <= t.cutoff
	) WHERE rn = 1`
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var sample Sample
		sample.Region = region
		sample.EventID = eventID
		if err := rows.Scan(&sample.Rank, &sample.Score, &sample.SampledAt,
			&sample.Source, &sample.Anomaly); err != nil {
			return nil, err
		}
		out[sample.Rank] = sample
	}
	return out, rows.Err()
}

// MaxSampleAt returns the newest sample time for an event, or 0.
func (s *Store) MaxSampleAt(ctx context.Context, region string, eventID int64) (int64, error) {
	var at int64
	err := s.readDB.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(sampled_at), 0) FROM ranking_samples WHERE region = ? AND event_id = ?`,
		region, eventID).Scan(&at)
	return at, err
}

// SamplesRange returns samples for the requested ranks inside [from, to].
func (s *Store) SamplesRange(ctx context.Context, region string, eventID int64, ranks []int, from, to int64) ([]Sample, error) {
	if len(ranks) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(ranks)+4)
	args = append(args, region, eventID)
	for _, rank := range ranks {
		args = append(args, rank)
	}
	args = append(args, from, to)
	query := `SELECT rank, score, sampled_at, source, anomaly FROM ranking_samples
	WHERE region = ? AND event_id = ? AND rank IN (` + placeholders(len(ranks)) + `)
	  AND sampled_at >= ? AND sampled_at <= ?
	ORDER BY rank, sampled_at`
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Sample
	for rows.Next() {
		var sample Sample
		sample.Region = region
		sample.EventID = eventID
		if err := rows.Scan(&sample.Rank, &sample.Score, &sample.SampledAt,
			&sample.Source, &sample.Anomaly); err != nil {
			return nil, err
		}
		out = append(out, sample)
	}
	return out, rows.Err()
}

// HistoryCounts returns the number of raw samples (width <= 0) or distinct
// bucket timestamps (width > 0) per requested rank inside [from, to]. It lets
// the history endpoint choose a downsample stride before streaming rows, so a
// long window never has to be materialized as a large Go slice.
func (s *Store) HistoryCounts(ctx context.Context, region string, eventID int64, ranks []int, from, to, width int64) (map[int]int, error) {
	out := make(map[int]int, len(ranks))
	if len(ranks) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(ranks)+5)
	countExpr := `COUNT(*)`
	if width > 0 {
		countExpr = `COUNT(DISTINCT sampled_at - (sampled_at % ?))`
		args = append(args, width)
	}
	args = append(args, region, eventID)
	for _, rank := range ranks {
		args = append(args, rank)
	}
	args = append(args, from, to)
	query := `SELECT rank, ` + countExpr + ` FROM ranking_samples
	WHERE region = ? AND event_id = ? AND rank IN (` + placeholders(len(ranks)) + `)
	  AND sampled_at >= ? AND sampled_at <= ?
	GROUP BY rank`
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var rank, count int
		if err := rows.Scan(&rank, &count); err != nil {
			return nil, err
		}
		out[rank] = count
	}
	return out, rows.Err()
}

// StreamSamplesRange visits samples for the requested ranks inside [from, to]
// in (rank, sampled_at) order without retaining the full result in memory.
func (s *Store) StreamSamplesRange(ctx context.Context, region string, eventID int64, ranks []int, from, to int64, visit func(Sample) error) error {
	if len(ranks) == 0 {
		return nil
	}
	args := make([]any, 0, len(ranks)+4)
	args = append(args, region, eventID)
	for _, rank := range ranks {
		args = append(args, rank)
	}
	args = append(args, from, to)
	query := `SELECT rank, score, sampled_at FROM ranking_samples
	WHERE region = ? AND event_id = ? AND rank IN (` + placeholders(len(ranks)) + `)
	  AND sampled_at >= ? AND sampled_at <= ?
	ORDER BY rank, sampled_at`
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var sample Sample
		sample.Region = region
		sample.EventID = eventID
		if err := rows.Scan(&sample.Rank, &sample.Score, &sample.SampledAt); err != nil {
			return err
		}
		if err := visit(sample); err != nil {
			return err
		}
	}
	return rows.Err()
}

// InsertPollLog records one sampling attempt.
func (s *Store) InsertPollLog(ctx context.Context, log PollLog) error {
	_, err := s.writeDB.ExecContext(ctx, `INSERT INTO ranking_poll_log
	  (region, event_id, polled_at, interval_seconds, duration_ms, tiers_requested, tiers_returned, result, error_code)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		log.Region, log.EventID, log.PolledAt, log.IntervalSecond, log.DurationMS,
		log.TiersRequested, log.TiersReturned, log.Result, log.ErrorCode)
	return err
}

// PollLogs returns attempts inside [from, to], oldest first.
func (s *Store) PollLogs(ctx context.Context, region string, eventID int64, from, to int64) ([]PollLog, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT polled_at, interval_seconds, result, error_code
	FROM ranking_poll_log
	WHERE region = ? AND event_id = ? AND polled_at >= ? AND polled_at <= ?
	ORDER BY polled_at, id`, region, eventID, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []PollLog
	for rows.Next() {
		log := PollLog{Region: region, EventID: eventID}
		if err := rows.Scan(&log.PolledAt, &log.IntervalSecond, &log.Result, &log.ErrorCode); err != nil {
			return nil, err
		}
		out = append(out, log)
	}
	return out, rows.Err()
}

// PollLogStats keeps history coverage bounded: it counts all attempts and
// distinct 5-minute buckets with at least one successful poll without loading
// the rows into memory.
func (s *Store) PollLogStats(ctx context.Context, region string, eventID int64, from, to int64) (total int64, successBuckets int64, err error) {
	err = s.readDB.QueryRowContext(ctx, `SELECT COUNT(*),
	  COUNT(DISTINCT CASE WHEN result = 'ok' THEN polled_at / 300 END)
	FROM ranking_poll_log
	WHERE region = ? AND event_id = ? AND polled_at >= ? AND polled_at <= ?`,
		region, eventID, from, to).Scan(&total, &successBuckets)
	return total, successBuckets, err
}

// StreamSuccessfulPolls visits successful attempts inside [from, to] oldest
// first without buffering the whole poll log.
func (s *Store) StreamSuccessfulPolls(ctx context.Context, region string, eventID int64, from, to int64, visit func(PollLog)) error {
	rows, err := s.readDB.QueryContext(ctx, `SELECT polled_at, interval_seconds
	FROM ranking_poll_log
	WHERE region = ? AND event_id = ? AND polled_at >= ? AND polled_at <= ? AND result = 'ok'
	ORDER BY polled_at, id`, region, eventID, from, to)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		log := PollLog{Region: region, EventID: eventID, Result: "ok"}
		if err := rows.Scan(&log.PolledAt, &log.IntervalSecond); err != nil {
			return err
		}
		visit(log)
	}
	return rows.Err()
}

// previousSuccessfulPoll returns the successful log preceding the one just
// written by the sampler. Keep equal-second entries adjacent so a duplicate
// timestamp does not count the same completed gap twice.
func (s *Store) previousSuccessfulPoll(ctx context.Context, current PollLog) (PollLog, bool, error) {
	var previous PollLog
	err := s.readDB.QueryRowContext(ctx, `SELECT polled_at, interval_seconds
	FROM ranking_poll_log
	WHERE region = ? AND event_id = ? AND polled_at <= ? AND result = 'ok'
	ORDER BY polled_at DESC, id DESC LIMIT 1 OFFSET 1`,
		current.Region, current.EventID, current.PolledAt).Scan(&previous.PolledAt, &previous.IntervalSecond)
	if errors.Is(err, sql.ErrNoRows) {
		return PollLog{}, false, nil
	}
	return previous, err == nil, err
}

// State returns the sampler state for an event.
func (s *Store) State(ctx context.Context, region string, eventID int64) (State, bool, error) {
	var state State
	err := s.readDB.QueryRowContext(ctx, `SELECT region, event_id, last_attempt_at, last_success_at,
	       consecutive_failures, next_due_at, interval_seconds, interval_override_seconds, last_error
	FROM ranking_sampler_state WHERE region = ? AND event_id = ?`, region, eventID).
		Scan(&state.Region, &state.EventID, &state.LastAttemptAt, &state.LastSuccessAt,
			&state.ConsecutiveFailures, &state.NextDueAt, &state.IntervalSecond, &state.IntervalOverride, &state.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	return state, true, nil
}

// SaveState upserts the sampler state.
func (s *Store) SaveState(ctx context.Context, state State) error {
	_, err := s.writeDB.ExecContext(ctx, `INSERT INTO ranking_sampler_state
	  (region, event_id, last_attempt_at, last_success_at, consecutive_failures, next_due_at, interval_seconds, interval_override_seconds, last_error)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(region, event_id) DO UPDATE SET
	  last_attempt_at = excluded.last_attempt_at,
	  last_success_at = excluded.last_success_at,
	  consecutive_failures = excluded.consecutive_failures,
	  next_due_at = excluded.next_due_at,
	  interval_seconds = excluded.interval_seconds,
	  interval_override_seconds = excluded.interval_override_seconds,
	  last_error = excluded.last_error`,
		state.Region, state.EventID, state.LastAttemptAt, state.LastSuccessAt,
		state.ConsecutiveFailures, state.NextDueAt, state.IntervalSecond, state.IntervalOverride, state.LastError)
	return err
}

// UpdateState atomically reads, mutates and upserts one sampler state row.
// The mutation runs on the writer connection inside a transaction so an
// in-flight sample completion cannot overwrite a concurrent admin stop/start
// or interval override with a stale full-row snapshot.
func (s *Store) UpdateState(ctx context.Context, region string, eventID int64, defaults State, mutate func(*State)) (State, error) {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return State{}, err
	}
	defer func() { _ = tx.Rollback() }()
	state := defaults
	var row State
	err = tx.QueryRowContext(ctx, `SELECT region, event_id, last_attempt_at, last_success_at,
	       consecutive_failures, next_due_at, interval_seconds, interval_override_seconds, last_error
	FROM ranking_sampler_state WHERE region = ? AND event_id = ?`, region, eventID).
		Scan(&row.Region, &row.EventID, &row.LastAttemptAt, &row.LastSuccessAt,
			&row.ConsecutiveFailures, &row.NextDueAt, &row.IntervalSecond, &row.IntervalOverride, &row.LastError)
	if err == nil {
		state = row
	} else if !errors.Is(err, sql.ErrNoRows) {
		return State{}, err
	}
	state.Region = region
	state.EventID = eventID
	mutate(&state)
	if _, err := tx.ExecContext(ctx, `INSERT INTO ranking_sampler_state
	  (region, event_id, last_attempt_at, last_success_at, consecutive_failures, next_due_at, interval_seconds, interval_override_seconds, last_error)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(region, event_id) DO UPDATE SET
	  last_attempt_at = excluded.last_attempt_at,
	  last_success_at = excluded.last_success_at,
	  consecutive_failures = excluded.consecutive_failures,
	  next_due_at = excluded.next_due_at,
	  interval_seconds = excluded.interval_seconds,
	  interval_override_seconds = excluded.interval_override_seconds,
	  last_error = excluded.last_error`,
		state.Region, state.EventID, state.LastAttemptAt, state.LastSuccessAt,
		state.ConsecutiveFailures, state.NextDueAt, state.IntervalSecond, state.IntervalOverride, state.LastError); err != nil {
		return State{}, err
	}
	if err := tx.Commit(); err != nil {
		return State{}, err
	}
	return state, nil
}

// HealthCounts is the aggregate used by GET /v1/health.
type HealthCounts struct {
	Known         int
	Active        int
	Sampling      int
	Stale         int
	Degraded      int
	LastSuccessAt int64
	MaxFailures   int
	TrackedEvents int
}

// HealthCounts aggregates event and sampler state. The stale rule matches the
// line endpoint: no success for max(3*interval, 180s).
func (s *Store) HealthCounts(ctx context.Context, now int64) (HealthCounts, error) {
	var counts HealthCounts
	if err := s.readDB.QueryRowContext(ctx, `SELECT
	  (SELECT COUNT(*) FROM ranking_events),
	  (SELECT COUNT(*) FROM ranking_events WHERE ranking_enabled = 1 AND start_at <= ? AND end_at >= ?)`,
		now, now).Scan(&counts.Known, &counts.Active); err != nil {
		return HealthCounts{}, err
	}
	rows, err := s.readDB.QueryContext(ctx,
		`SELECT st.last_attempt_at, st.last_success_at, st.consecutive_failures, st.interval_seconds
	FROM ranking_sampler_state st
	LEFT JOIN ranking_events e ON e.region = st.region AND e.event_id = st.event_id
	WHERE st.next_due_at <> ?
	  AND (
	    (e.event_id IS NOT NULL AND e.ranking_enabled = 1 AND e.start_at <= ? AND e.end_at >= ?)
	    OR (e.event_id IS NULL AND (st.next_due_at <= ? OR st.last_attempt_at > 0))
	  )`, stopSamplingAt, now, now, now)
	if err != nil {
		return HealthCounts{}, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var attempt, success int64
		var failures, interval int
		if err := rows.Scan(&attempt, &success, &failures, &interval); err != nil {
			return HealthCounts{}, err
		}
		counts.TrackedEvents++
		if interval <= 0 {
			interval = 60
		}
		if attempt > 0 && now-attempt <= staleWindow(interval) {
			counts.Sampling++
		}
		if success == 0 || now-success > staleWindow(interval) {
			counts.Stale++
		}
		if failures >= 3 {
			counts.Degraded++
		}
		if success > counts.LastSuccessAt {
			counts.LastSuccessAt = success
		}
		if failures > counts.MaxFailures {
			counts.MaxFailures = failures
		}
	}
	return counts, rows.Err()
}

// PruneSamples deletes raw samples older than before.
func (s *Store) PruneSamples(ctx context.Context, before int64) (int64, error) {
	res, err := s.writeDB.ExecContext(ctx, `DELETE FROM ranking_samples WHERE sampled_at < ?`, before)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PrunePollLog deletes poll log rows older than before.
func (s *Store) PrunePollLog(ctx context.Context, before int64) (int64, error) {
	res, err := s.writeDB.ExecContext(ctx, `DELETE FROM ranking_poll_log WHERE polled_at < ?`, before)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanEvent(row rowScanner) (Event, error) {
	var event Event
	var enabled int
	if err := row.Scan(&event.Region, &event.EventID, &event.Name, &event.EventType,
		&event.StartAt, &event.EndAt, &event.DisplayEndAt, &enabled, &event.Source,
		&event.UpdatedAt, &event.LastSampleAt); err != nil {
		return Event{}, err
	}
	event.RankingEnabled = enabled != 0
	event.HasSamples = event.LastSampleAt > 0
	return event, nil
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	var b strings.Builder
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('?')
	}
	return b.String()
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// staleWindow is max(3*interval, 180s), in seconds.
func staleWindow(intervalSeconds int) int64 {
	if intervalSeconds <= 0 {
		return 180
	}
	if int64(intervalSeconds) > math.MaxInt64/3 {
		return math.MaxInt64
	}
	window := 3 * int64(intervalSeconds)
	if window < 180 {
		window = 180
	}
	return window
}
