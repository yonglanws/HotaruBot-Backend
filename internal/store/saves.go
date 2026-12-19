package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

const encryptedSummaryPrefix = "enc:v1:"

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

// queryRower is implemented by both *sql.DB and *sql.Tx.
type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// SaveVersions reads only version/eligibility metadata, not summary or ciphertext.
// An old proof's version still participates in the write CAS, but is not eligible.
func (s *Store) SaveVersions(ctx context.Context, snapshot model.SaveSnapshot) (current, eligible int64, sourceVersion string, err error) {
	return saveVersionsQuery(ctx, s.readDB, snapshot)
}

func saveVersionsQuery(ctx context.Context, q queryRower, snapshot model.SaveSnapshot) (current, eligible int64, sourceVersion string, err error) {
	err = q.QueryRowContext(ctx, `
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
	return s.upsertSaveImportQuery(ctx, s.writeDB, snapshot, expectedVersion, playerBlob, summary)
}

func (s *Store) upsertSaveImportQuery(ctx context.Context, q queryRower, snapshot model.SaveSnapshot, expectedVersion int64, playerBlob []byte, summary model.InventorySummary) (int64, error) {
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
	encodedSummary, err := s.encodeSummary(summaryJSON)
	if err != nil {
		return 0, err
	}
	args := []any{model.SaveServer(grant.Subject.Region), grant.DownloadAccountID, summary.SHA256, playerBlob,
		encodedSummary, summary.ImportedAt.Unix(), grant.Subject.AppID, grant.ProofVersion,
		grant.SaveVersion, grant.UploadedAt}
	args = append(append(args, bindingArgs(snapshot)...), expectedVersion)
	var version int64
	err = q.QueryRowContext(ctx, `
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
	decodedSummary, err := s.decodeSummary(summaryJSON)
	if err != nil {
		return nil, model.InventorySummary{}, fmt.Errorf("decode inventory summary: %w", err)
	}
	var summary model.InventorySummary
	if err := json.Unmarshal(decodedSummary, &summary); err != nil {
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

func (s *Store) encodeSummary(plain []byte) (string, error) {
	if s.summaryCipher == nil {
		return string(plain), nil
	}
	encrypted, err := s.summaryCipher.Encrypt(plain)
	if err != nil {
		return "", fmt.Errorf("encrypt save summary: %w", err)
	}
	return encryptedSummaryPrefix + base64.StdEncoding.EncodeToString(encrypted), nil
}

func (s *Store) decodeSummary(stored string) ([]byte, error) {
	if !strings.HasPrefix(stored, encryptedSummaryPrefix) {
		// Older rows may still hold plaintext JSON until the startup migration
		// or the next save refresh rewrites them.
		return []byte(stored), nil
	}
	if s.summaryCipher == nil {
		return nil, errors.New("save summary is encrypted but no cipher is configured")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, encryptedSummaryPrefix))
	if err != nil {
		return nil, err
	}
	return s.summaryCipher.Decrypt(raw)
}

// EncryptPlaintextSummaries rewrites legacy plaintext summary_json rows with
// the configured cipher. It is idempotent and returns the number of rows
// rewritten. Call after SetSummaryCipher during startup.
func (s *Store) EncryptPlaintextSummaries(ctx context.Context) (int64, error) {
	if s.summaryCipher == nil {
		return 0, nil
	}
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	type pendingSummary struct {
		bindingID int64
		value     string
	}
	const summaryMigrationBatch = 128
	var count int64
	lastID := int64(-1)
	for {
		rows, err := tx.QueryContext(ctx, `
SELECT binding_id, summary_json FROM save_imports
WHERE binding_id > ? AND summary_json <> '' AND summary_json NOT LIKE 'enc:v1:%'
ORDER BY binding_id ASC LIMIT ?`, lastID, summaryMigrationBatch)
		if err != nil {
			return 0, err
		}
		updates := make([]pendingSummary, 0, summaryMigrationBatch)
		for rows.Next() {
			var item pendingSummary
			if err := rows.Scan(&item.bindingID, &item.value); err != nil {
				_ = rows.Close()
				return 0, err
			}
			updates = append(updates, item)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return 0, err
		}
		if err := rows.Close(); err != nil {
			return 0, err
		}
		if len(updates) == 0 {
			break
		}
		for _, item := range updates {
			encoded, err := s.encodeSummary([]byte(item.value))
			if err != nil {
				return 0, err
			}
			res, err := tx.ExecContext(ctx, `UPDATE save_imports SET summary_json=? WHERE binding_id=?`, encoded, item.bindingID)
			if err != nil {
				return 0, err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return 0, err
			}
			count += n
			lastID = item.bindingID
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}
