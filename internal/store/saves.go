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

func (s *Store) UpsertSaveImport(ctx context.Context, bindingID int64, saveServer, accountID, sha256 string, playerBlob []byte, summary model.InventorySummary, importedAt time.Time) error {
	summaryJSON, err := json.Marshal(summary)
	if err != nil {
		return err
	}
	_, err = s.writeDB.ExecContext(ctx, `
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
	err = s.readDB.QueryRowContext(ctx, `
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

func (s *Store) CountSaveImports(ctx context.Context) (int, error) {
	var n int
	err := s.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM save_imports`).Scan(&n)
	return n, err
}
