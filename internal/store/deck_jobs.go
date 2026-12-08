package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"hotarubot/ournotes-cloud/internal/model"
)

func (s *Store) CreateDeckJob(ctx context.Context, job model.DeckJob) error {
	goal := string(job.Goal)
	if goal == "" {
		goal = "{}"
	}
	now := time.Now().UTC()
	if job.CreatedAt.IsZero() {
		job.CreatedAt = now
	}
	_, err := s.writeDB.ExecContext(ctx, `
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
	_, err := s.writeDB.ExecContext(ctx, `
UPDATE deck_jobs SET status=?, result_json=?, error=?, updated_at=? WHERE id=?`,
		status, string(result), jobErr, time.Now().Unix(), id)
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

// PurgeDeckJobs deletes jobs older than before while keeping the newest keep
// jobs for every binding.
func (s *Store) PurgeDeckJobs(ctx context.Context, before time.Time, keep int) (int64, error) {
	if keep < 0 {
		keep = 0
	}
	res, err := s.writeDB.ExecContext(ctx, `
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
	err := s.readDB.QueryRowContext(ctx, `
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
