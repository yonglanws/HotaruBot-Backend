package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

// bindingMatches pins the binding row and generation. The platform/sender are
// validated by the service against the request scope; keeping them out of the
// SQL match lets a migrated binding keep an older proof subject platform.
const bindingMatches = `b.id=? AND b.generation=? AND b.region=? AND b.profile_id=?`
const saveOwnerMatches = `s.binding_generation=b.generation AND s.download_profile_id=b.profile_id
  AND s.save_server=? AND s.proof_app_id=? AND s.account_id=? AND s.proof_version=?
  AND s.proof_app_id<>'' AND s.account_id<>'' AND s.proof_version<>'' AND s.snapshot_version>0`
const snapshotMatches = bindingMatches + ` AND ` + saveOwnerMatches + ` AND s.snapshot_version=? AND s.source_version=?`

func bindingArgs(snapshot model.SaveSnapshot) []any {
	subject := snapshot.Grant.Subject
	return []any{snapshot.BindingID, snapshot.Generation, subject.Region, subject.ProfileID}
}

func ownerArgs(snapshot model.SaveSnapshot) []any {
	grant := snapshot.Grant
	return []any{model.SaveServer(grant.Subject.Region), grant.Subject.AppID, grant.DownloadAccountID, grant.ProofVersion}
}

func snapshotArgs(snapshot model.SaveSnapshot) []any {
	return append(append(bindingArgs(snapshot), ownerArgs(snapshot)...), snapshot.Version, snapshot.SourceVersion)
}

// SaveVersions reads only version/eligibility metadata, not summary or ciphertext.
// An old proof's version still participates in the write CAS, but is not eligible.
func (s *Store) SaveVersions(ctx context.Context, snapshot model.SaveSnapshot) (current, eligible int64, sourceVersion string, err error) {
	err = s.readDB.QueryRowContext(ctx, `
SELECT COALESCE(s.snapshot_version,0),
       CASE WHEN `+saveOwnerMatches+` THEN s.snapshot_version ELSE 0 END,
       COALESCE(s.source_version,'')
FROM bindings b LEFT JOIN save_imports s ON s.binding_id=b.id
WHERE `+bindingMatches, append(ownerArgs(snapshot), bindingArgs(snapshot)...)...).Scan(&current, &eligible, &sourceVersion)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrBindingChanged
	}
	return
}

// UpsertSaveImport is a compare-and-swap against the exact binding and the
// snapshot version active when the import started. Download and proof checks
// happen outside the SQLite writer; old requests cannot overwrite new imports.
func (s *Store) UpsertSaveImport(ctx context.Context, snapshot model.SaveSnapshot, expectedVersion int64, playerBlob []byte, summary model.InventorySummary) (int64, error) {
	grant := snapshot.Grant
	if grant.Subject.AppID == "" || grant.ProofVersion == "" || grant.DownloadAccountID == "" || summary.AccountID != grant.DownloadAccountID {
		return 0, ErrBindingChanged
	}
	if grant.SaveVersion != "" && summary.SHA256 != grant.SaveVersion {
		return 0, ErrBindingChanged
	}
	summaryJSON, err := json.Marshal(summary)
	if err != nil {
		return 0, err
	}
	args := []any{model.SaveServer(grant.Subject.Region), grant.DownloadAccountID, summary.SHA256, playerBlob,
		string(summaryJSON), summary.ImportedAt.Unix(), grant.Subject.AppID, grant.ProofVersion,
		grant.SaveVersion, grant.UploadedAt}
	args = append(append(args, bindingArgs(snapshot)...), expectedVersion)
	var version int64
	err = s.writeDB.QueryRowContext(ctx, `
INSERT INTO save_imports(binding_id, save_server, account_id, sha256, player_blob, summary_json, imported_at,
                         binding_generation, download_profile_id, proof_app_id, proof_version, snapshot_version,
                         source_version, source_uploaded_at)
SELECT b.id, ?, ?, ?, ?, ?, ?, b.generation, b.profile_id, ?, ?, COALESCE(s.snapshot_version,0)+1, ?, ?
FROM bindings b LEFT JOIN save_imports s ON s.binding_id=b.id
WHERE `+bindingMatches+` AND COALESCE(s.snapshot_version,0)=?
ON CONFLICT(binding_id) DO UPDATE SET
  save_server=excluded.save_server,
  account_id=excluded.account_id,
  sha256=excluded.sha256,
  player_blob=excluded.player_blob,
  summary_json=excluded.summary_json,
  imported_at=excluded.imported_at,
  binding_generation=excluded.binding_generation,
  download_profile_id=excluded.download_profile_id,
  proof_app_id=excluded.proof_app_id,
  proof_version=excluded.proof_version,
  snapshot_version=excluded.snapshot_version,
  source_version=excluded.source_version,
  source_uploaded_at=excluded.source_uploaded_at
RETURNING snapshot_version`, args...).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrBindingChanged
	}
	return version, err
}

func (s *Store) GetSaveSummary(ctx context.Context, snapshot model.SaveSnapshot) (model.InventorySummary, error) {
	_, summary, err := s.getSave(ctx, snapshot, false)
	return summary, err
}

func (s *Store) GetSaveImport(ctx context.Context, snapshot model.SaveSnapshot) ([]byte, model.InventorySummary, error) {
	return s.getSave(ctx, snapshot, true)
}

func (s *Store) getSave(ctx context.Context, snapshot model.SaveSnapshot, withBlob bool) ([]byte, model.InventorySummary, error) {
	var summaryJSON string
	var imported int64
	var playerBlob []byte
	columns := `s.summary_json, s.imported_at`
	fields := []any{&summaryJSON, &imported}
	if withBlob {
		columns += `, s.player_blob`
		fields = append(fields, &playerBlob)
	}
	err := s.readDB.QueryRowContext(ctx, `SELECT `+columns+`
FROM bindings b JOIN save_imports s ON s.binding_id=b.id
WHERE `+snapshotMatches, snapshotArgs(snapshot)...).Scan(fields...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, model.InventorySummary{}, ErrNotFound
	}
	if err != nil {
		return nil, model.InventorySummary{}, err
	}
	var summary model.InventorySummary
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
