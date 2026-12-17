package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

// Only a digest and a short-lived completion receipt are stored. Neither the
// invitation nor the confirmation code can be recovered from this table.
func (s *Store) BeginBindingLink(ctx context.Context, scope model.RequestScope, digest string, expires time.Time) error {
	_, err := s.writeDB.ExecContext(ctx, `INSERT INTO binding_links(ticket_hash,platform,platform_user_id,expires_at,state,started_at)
VALUES(?,?,?,?,'pending',?) ON CONFLICT(platform,platform_user_id) DO UPDATE SET
 ticket_hash=excluded.ticket_hash,expires_at=excluded.expires_at,state='pending',results_json='',started_at=excluded.started_at`,
		digest, scope.Platform, scope.Sender, expires.Unix(), time.Now().UTC().Unix())
	return err
}

// BindingLinkStartedAt returns when the sender's most recent pairing ticket
// was issued. It stores only a timestamp, never a ticket or code.
func (s *Store) BindingLinkStartedAt(ctx context.Context, scope model.RequestScope) (time.Time, error) {
	var started int64
	err := s.writeDB.QueryRowContext(ctx, `SELECT started_at FROM binding_links
WHERE platform=? AND platform_user_id=?`, scope.Platform, scope.Sender).Scan(&started)
	if errors.Is(err, sql.ErrNoRows) || err == nil && started <= 0 {
		return time.Time{}, ErrNotFound
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(started, 0).UTC(), nil
}

// BindingLinkLast returns the sender's most recent ticket state and start time.
// A completed pairing does not keep the sender in the pending cooldown.
func (s *Store) BindingLinkLast(ctx context.Context, scope model.RequestScope) (string, time.Time, error) {
	var state string
	var started int64
	err := s.writeDB.QueryRowContext(ctx, `SELECT CASE WHEN state='pending' AND expires_at<=? THEN 'expired' ELSE state END, started_at
FROM binding_links WHERE platform=? AND platform_user_id=?`, time.Now().Unix(), scope.Platform, scope.Sender).Scan(&state, &started)
	if errors.Is(err, sql.ErrNoRows) || err == nil && started <= 0 {
		return "", time.Time{}, ErrNotFound
	}
	if err != nil {
		return "", time.Time{}, err
	}
	return state, time.Unix(started, 0).UTC(), nil
}

func (s *Store) BindingLink(ctx context.Context, scope model.RequestScope, digest string) (model.BindingLink, error) {
	var link model.BindingLink
	var raw string
	err := s.readDB.QueryRowContext(ctx, `SELECT state,results_json FROM binding_links
WHERE ticket_hash=? AND platform=? AND platform_user_id=? AND expires_at>?`,
		digest, scope.Platform, scope.Sender, time.Now().Unix()).Scan(&link.State, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return link, ErrNotFound
	}
	if err == nil && link.State == "completed" {
		err = json.Unmarshal([]byte(raw), &link.Results)
	}
	return link, err
}

func (s *Store) FinishBindingLink(ctx context.Context, scope model.RequestScope, digest string, results []model.BindingLinkResult) error {
	raw, err := json.Marshal(results)
	if err != nil {
		return err
	}
	res, err := s.writeDB.ExecContext(ctx, `UPDATE binding_links SET state='completed',results_json=?
WHERE ticket_hash=? AND platform=? AND platform_user_id=? AND expires_at>? AND state='pending'`,
		string(raw), digest, scope.Platform, scope.Sender, time.Now().Unix())
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Store) ExpireBindingLink(ctx context.Context, scope model.RequestScope, digest string) error {
	_, err := s.writeDB.ExecContext(ctx, `UPDATE binding_links SET state='expired'
WHERE ticket_hash=? AND platform=? AND platform_user_id=?`, digest, scope.Platform, scope.Sender)
	return err
}

// CompleteBindingLink commits every binding, save snapshot and the completion
// receipt in one transaction. If the ticket expired or was revoked before the
// commit, nothing is written and ErrNotFound is returned.
func (s *Store) CompleteBindingLink(ctx context.Context, scope model.RequestScope, digest string, maxPerRegion int, commits []model.BindingLinkCommit) ([]model.BindingLinkResult, error) {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var active int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM binding_links
WHERE ticket_hash=? AND platform=? AND platform_user_id=? AND state='pending' AND expires_at>?`,
		digest, scope.Platform, scope.Sender, time.Now().Unix()).Scan(&active); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	results := make([]model.BindingLinkResult, 0, len(commits))
	for _, commit := range commits {
		result := commit.Result
		if commit.Binding.ProfileID == "" {
			results = append(results, result)
			continue
		}
		binding := commit.Binding
		binding.Platform = scope.Platform
		binding.PlatformUserID = scope.Sender
		stored, _, err := upsertBindingTx(ctx, tx, binding, false, maxPerRegion, digest)
		if errors.Is(err, ErrBindingLimitExceeded) {
			result.Status = "limit"
			results = append(results, result)
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := setBindingProofPlatformTx(ctx, tx, stored.ID, commit.ProofPlatform); err != nil {
			return nil, err
		}
		result.Region, result.ProfileID = stored.Region, stored.ProfileID
		result.SlotOrder, result.IsPrimary = stored.SlotOrder, stored.IsPrimary
		result.Status = "bound"
		if commit.HasImport {
			snapshot := model.SaveSnapshot{BindingID: stored.ID, Generation: stored.Generation, Grant: commit.Grant}
			current, eligible, sourceVersion, err := saveVersionsQuery(ctx, tx, snapshot)
			if err != nil {
				return nil, err
			}
			snapshot.Version = eligible
			snapshot.SourceVersion = sourceVersion
			stale := eligible > 0 && commit.Grant.SaveVersion != "" && sourceVersion != commit.Grant.SaveVersion
			if eligible > 0 && !stale {
				result.Status = "imported"
			} else if _, err := s.upsertSaveImportQuery(ctx, tx, snapshot, current, commit.PlayerBlob, commit.Summary); err == nil {
				result.Status = "imported"
			} else if !errors.Is(err, ErrBindingChanged) {
				return nil, err
			}
		}
		results = append(results, result)
	}
	raw, err := json.Marshal(results)
	if err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE binding_links SET state='completed', results_json=?
WHERE ticket_hash=? AND platform=? AND platform_user_id=? AND state='pending' AND expires_at>?`,
		string(raw), digest, scope.Platform, scope.Sender, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return results, nil
}

func (s *Store) PurgeBindingLinks(ctx context.Context) error {
	_, err := s.writeDB.ExecContext(ctx, `DELETE FROM binding_links WHERE expires_at<=?`, time.Now().Unix())
	return err
}
