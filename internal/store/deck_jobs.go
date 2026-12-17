package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

const deckJobMatches = `j.binding_id=b.id AND j.region=b.region AND j.binding_generation=b.generation
  AND j.snapshot_version=s.snapshot_version AND j.proof_version=s.proof_version`

func (s *Store) CreateDeckJob(ctx context.Context, job model.DeckJob, snapshot model.SaveSnapshot) error {
	goal := string(job.Goal)
	if goal == "" {
		goal = "{}"
	}
	args := []any{job.ID, job.EventID, job.SongID, job.Difficulty, goal, job.Status, job.Error,
		job.CreatedAt.Unix(), job.UpdatedAt.Unix()}
	res, err := s.writeDB.ExecContext(ctx, `
INSERT INTO deck_jobs(id, binding_id, region, event_id, song_id, difficulty, goal_json, status, error,
                      created_at, updated_at, binding_generation, snapshot_version, proof_version)
SELECT ?, b.id, b.region, ?, ?, ?, ?, ?, ?, ?, ?, b.generation, s.snapshot_version, s.proof_version
FROM bindings b JOIN save_imports s ON s.binding_id=b.id WHERE `+snapshotMatches,
		append(args, snapshotArgs(snapshot)...)...)
	return requireChangedRow(res, err)
}

// CountActiveDeckJobsForUser counts queued/running deck jobs owned by a
// sender. It backs the per-sender admission limit without holding private data.
func (s *Store) CountActiveDeckJobsForUser(ctx context.Context, platform, userID string) (int, error) {
	var n int
	err := s.writeDB.QueryRowContext(ctx, `
SELECT COUNT(*) FROM deck_jobs j JOIN bindings b ON b.id=j.binding_id
WHERE b.platform=? AND b.platform_user_id=? AND j.status IN ('queued','running')`,
		platform, userID).Scan(&n)
	return n, err
}

// deckHasCurrentSnapshot indexes the job transition by its pinned owner and
// the current binding and snapshot, atomically with the write.
const deckHasCurrentSnapshot = `EXISTS (
  SELECT 1 FROM bindings b JOIN save_imports s ON s.binding_id=b.id
  WHERE ` + snapshotMatches + ` AND ` + deckJobMatches + `)`

func (s *Store) StartDeckJob(ctx context.Context, id string, snapshot model.SaveSnapshot) error {
	res, err := s.writeDB.ExecContext(ctx, `
UPDATE deck_jobs AS j SET status='running', updated_at=?
WHERE j.id=? AND j.status='queued' AND `+deckHasCurrentSnapshot,
		append([]any{time.Now().Unix(), id}, snapshotArgs(snapshot)...)...)
	return requireChangedRow(res, err)
}

// FailDeckJob can close a stale job without making its status or error visible
// to the caller. It never writes a worker payload.
func (s *Store) FailDeckJob(ctx context.Context, id, jobErr string) error {
	res, err := s.writeDB.ExecContext(ctx, `
UPDATE deck_jobs SET status='failed', result_json='', error=?, updated_at=? WHERE id=? AND status IN ('queued','running')`,
		jobErr, time.Now().Unix(), id)
	return requireChangedRow(res, err)
}

func (s *Store) SaveDeckResult(ctx context.Context, id string, snapshot model.SaveSnapshot, result json.RawMessage) error {
	res, err := s.writeDB.ExecContext(ctx, `
UPDATE deck_jobs AS j SET status='done', result_json=?, error='', updated_at=?
WHERE j.id=? AND j.status='running' AND `+deckHasCurrentSnapshot,
		append([]any{string(result), time.Now().Unix(), id}, snapshotArgs(snapshot)...)...)
	return requireChangedRow(res, err)
}

func requireChangedRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// FailStaleDeckJobs closes jobs that were queued or running when the process
// stopped. Their worker call is gone, so leaving them queued would make them
// look live forever.
func (s *Store) FailStaleDeckJobs(ctx context.Context, message string) (int64, error) {
	res, err := s.writeDB.ExecContext(ctx, `
UPDATE deck_jobs SET status='failed', error=?, updated_at=? WHERE status IN ('queued','running')`,
		message, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PurgeDeckJobs deletes terminal jobs older than before and caps each
// binding at the newest keep terminal jobs. Old rows are deleted even when a
// binding has fewer than keep jobs; previously the keep window kept them
// forever. Active queued/running jobs are left for FailStaleDeckJobs and the
// task timeout instead of being deleted under a worker.
func (s *Store) PurgeDeckJobs(ctx context.Context, before time.Time, keep int) (int64, error) {
	if keep < 0 {
		keep = 0
	}
	res, err := s.writeDB.ExecContext(ctx, `
DELETE FROM deck_jobs
WHERE status NOT IN ('queued','running')
  AND (
    created_at < ?
    OR id NOT IN (
      SELECT id FROM (
        SELECT id, ROW_NUMBER() OVER (
          PARTITION BY binding_id ORDER BY created_at DESC, id DESC
        ) AS rn
        FROM deck_jobs
        WHERE status NOT IN ('queued','running')
      ) WHERE rn <= ?
    )
  )`, before.Unix(), keep)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// LookupDeckJob only reads eligibility metadata; job IDs are never authority.
func (s *Store) LookupDeckJob(ctx context.Context, id string, scope model.RequestScope) (model.DeckJobRef, error) {
	var ref model.DeckJobRef
	err := s.readDB.QueryRowContext(ctx, `
SELECT j.binding_id, j.region, j.binding_generation, j.snapshot_version, j.proof_version
FROM deck_jobs j JOIN bindings b ON j.binding_id=b.id AND j.region=b.region AND j.binding_generation=b.generation
WHERE j.id=? AND b.platform=? AND b.platform_user_id=? AND (?='' OR b.region=?)
             AND j.snapshot_version>0 AND j.proof_version<>''`,
		id, scope.Platform, scope.Sender, scope.Region, scope.Region).
		Scan(&ref.BindingID, &ref.Region, &ref.Generation, &ref.SnapshotVersion, &ref.ProofVersion)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return ref, err
}

func (s *Store) GetDeckJob(ctx context.Context, id string, snapshot model.SaveSnapshot) (model.DeckJob, error) {
	var job model.DeckJob
	var goal, result string
	var created, updated int64
	err := s.readDB.QueryRowContext(ctx, `
SELECT j.id, j.binding_id, j.region, j.event_id, j.song_id, j.difficulty, j.goal_json, j.status, j.result_json, j.error, j.created_at, j.updated_at
FROM deck_jobs j JOIN bindings b ON j.binding_id=b.id JOIN save_imports s ON s.binding_id=b.id
WHERE j.id=? AND `+snapshotMatches+` AND `+deckJobMatches, append([]any{id}, snapshotArgs(snapshot)...)...).
		Scan(&job.ID, &job.BindingID, &job.Region, &job.EventID, &job.SongID, &job.Difficulty, &goal,
			&job.Status, &result, &job.Error, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return model.DeckJob{}, ErrNotFound
	}
	if err != nil {
		return model.DeckJob{}, err
	}
	job.SaveRevision = snapshot.Revision()
	job.Goal = json.RawMessage(goal)
	if result != "" {
		job.Result = json.RawMessage(result)
	}
	job.CreatedAt = time.Unix(created, 0).UTC()
	job.UpdatedAt = time.Unix(updated, 0).UTC()
	return job, nil
}
