package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"hotarubot/ournotes-cloud/internal/model"
)

// UpsertSaveImport commits the encrypted snapshot only for the binding used to
// select its download target. The upstream request runs outside the writer.
func (s *Store) UpsertSaveImport(ctx context.Context, binding model.Binding, playerBlob []byte, summary model.InventorySummary) error {
	summaryJSON, err := json.Marshal(summary)
	if err != nil {
		return err
	}
	res, err := s.writeDB.ExecContext(ctx, `
INSERT INTO save_imports(binding_id, save_server, account_id, sha256, player_blob, summary_json, imported_at, binding_generation, download_profile_id)
SELECT id, ?, ?, ?, ?, ?, ?, generation, profile_id FROM bindings
WHERE id=? AND generation=? AND region=? AND profile_id=?
ON CONFLICT(binding_id) DO UPDATE SET
  save_server=excluded.save_server,
  account_id=excluded.account_id,
  sha256=excluded.sha256,
  player_blob=excluded.player_blob,
  summary_json=excluded.summary_json,
  imported_at=excluded.imported_at,
  binding_generation=excluded.binding_generation,
  download_profile_id=excluded.download_profile_id`,
		model.SaveServer(binding.Region), summary.AccountID, summary.SHA256, playerBlob, string(summaryJSON), summary.ImportedAt.Unix(),
		binding.ID, binding.Generation, binding.Region, binding.ProfileID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrBindingChanged
	}
	return err
}

func (s *Store) GetSaveImport(ctx context.Context, binding model.Binding) (playerBlob []byte, summary model.InventorySummary, err error) {
	var summaryJSON string
	var imported int64
	err = s.readDB.QueryRowContext(ctx, `
SELECT s.player_blob, s.summary_json, s.imported_at FROM save_imports s
JOIN bindings b ON b.id=s.binding_id AND b.generation=s.binding_generation AND b.profile_id=s.download_profile_id
WHERE b.id=? AND b.generation=? AND b.region=? AND b.profile_id=? AND s.save_server=?`,
		binding.ID, binding.Generation, binding.Region, binding.ProfileID, model.SaveServer(binding.Region)).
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

func (s *Store) CountSaveImports(ctx context.Context) (int, error) {
	var n int
	err := s.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM save_imports`).Scan(&n)
	return n, err
}
