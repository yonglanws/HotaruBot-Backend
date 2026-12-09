package store

import (
	"bytes"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"hotarubot/ournotes-cloud/internal/model"
)

func TestLegacySnapshotQuarantinedOnRepeatedOpen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = old.ExecContext(ctx, `
CREATE TABLE bindings (
  id INTEGER PRIMARY KEY AUTOINCREMENT, platform TEXT NOT NULL, platform_user_id TEXT NOT NULL,
  region TEXT NOT NULL, profile_id TEXT NOT NULL, player_id TEXT NOT NULL DEFAULT '',
  display_name TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, UNIQUE(platform, platform_user_id, region)
);
CREATE TABLE save_imports (
  binding_id INTEGER PRIMARY KEY, save_server TEXT NOT NULL, account_id TEXT NOT NULL,
  sha256 TEXT NOT NULL, player_blob BLOB NOT NULL, summary_json TEXT NOT NULL, imported_at INTEGER NOT NULL,
  FOREIGN KEY(binding_id) REFERENCES bindings(id) ON DELETE CASCADE
);
INSERT INTO bindings VALUES(1,'test','sender','tw','21111111111','old','old',1);
INSERT INTO save_imports VALUES(1,'intl','unknown','legacy',x'0123','{}',1);`)
	if closeErr := old.Close(); err != nil || closeErr != nil {
		t.Fatal(errors.Join(err, closeErr))
	}

	for i := 0; i < 2; i++ {
		func() {
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			b, err := s.GetBinding(ctx, 1)
			if err != nil || b.ProfileID != "21111111111" || b.PlayerID != "" || b.DisplayName != "" || b.Generation != 1 {
				t.Fatalf("migration did not preserve only trusted binding metadata: %v", err)
			}
			if _, _, err := s.GetSaveImport(ctx, b); !errors.Is(err, ErrNotFound) {
				t.Fatalf("legacy snapshot was not excluded: %v", err)
			}
			var blob []byte
			if err := s.DB().QueryRowContext(ctx, `SELECT player_blob FROM save_imports WHERE binding_id=?`, b.ID).Scan(&blob); err != nil || !bytes.Equal(blob, []byte{1, 35}) {
				t.Fatalf("migration did not retain legacy ciphertext: %v", err)
			}
		}()
	}
	for i := 0; i < 2; i++ {
		func() {
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			b, err := s.GetBinding(ctx, 1)
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				summary := model.InventorySummary{ProfileID: b.ProfileID, ImportedAt: time.Now(), SHA256: "fresh"}
				if err := s.UpsertSaveImport(ctx, b, []byte{4, 5, 6}, summary); err != nil {
					t.Fatal(err)
				}
			}
			if _, summary, err := s.GetSaveImport(ctx, b); err != nil || summary.SHA256 != "fresh" {
				t.Fatalf("fresh import lost after reopen: %v", err)
			}
			if i == 1 {
				if err := s.DeleteBinding(ctx, b.ID); err != nil {
					t.Fatal(err)
				}
				if n, err := s.CountSaveImports(ctx); err != nil || n != 0 {
					t.Fatalf("unbind did not delete the committed snapshot: count=%d, err=%v", n, err)
				}
			}
		}()
	}
}
