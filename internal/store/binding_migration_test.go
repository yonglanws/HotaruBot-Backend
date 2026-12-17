package store

import (
	"bytes"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

func TestLegacySnapshotQuarantinedOnRepeatedOpen(t *testing.T) {
	for _, tc := range []struct {
		name string
		o01  bool
	}{
		{"v0", false}, {"O-01", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "legacy.db")
			old, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			const legacy = `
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
CREATE TABLE deck_jobs (
  id TEXT PRIMARY KEY, binding_id INTEGER NOT NULL, region TEXT NOT NULL, event_id INTEGER NOT NULL,
  song_id INTEGER NOT NULL DEFAULT 0, difficulty TEXT NOT NULL DEFAULT '', goal_json TEXT NOT NULL DEFAULT '{}',
  status TEXT NOT NULL, result_json TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
INSERT INTO bindings VALUES(1,'bot:0123456789abcdef0123456789ab','sender','tw','21111111111','old','old',1);
INSERT INTO save_imports VALUES(1,'intl','51','legacy',x'0123','{}',1);
INSERT INTO deck_jobs(id,binding_id,region,event_id,status,result_json,created_at,updated_at)
VALUES('legacy',1,'tw',42,'done','{"status":"ok"}',1,1);`
			_, err = old.ExecContext(ctx, legacy)
			if err == nil && tc.o01 {
				_, err = old.ExecContext(ctx, `
ALTER TABLE bindings ADD COLUMN generation INTEGER NOT NULL DEFAULT 1;
ALTER TABLE save_imports ADD COLUMN binding_generation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE save_imports ADD COLUMN download_profile_id TEXT NOT NULL DEFAULT '';
UPDATE bindings SET player_id='', display_name='';
UPDATE save_imports SET binding_generation=1, download_profile_id='21111111111';
PRAGMA user_version=1;`)
			}
			if closeErr := old.Close(); err != nil || closeErr != nil {
				t.Fatal(errors.Join(err, closeErr))
			}
			scope := model.RequestScope{Platform: "bot:0123456789abcdef0123456789ab", Sender: "sender", Region: "tw", Audience: "private"}
			snapshot := model.SaveSnapshot{BindingID: 1, Generation: 1, Version: 1,
				Grant: model.SaveOwnerGrant{Subject: model.SaveOwnerSubject{AppID: "fixture-app", Platform: scope.Platform,
					Sender: scope.Sender, Region: scope.Region, ProfileID: "21111111111"}, DownloadAccountID: "51", ProofVersion: "fixture-1"}}
			for i := 0; i < 3; i++ {
				func() {
					st, err := Open(path)
					if err != nil {
						t.Fatal(err)
					}
					defer st.Close()
					binding, err := st.GetBinding(ctx, 1)
					if err != nil || binding.ProfileID != snapshot.Grant.Subject.ProfileID || binding.PlayerID != "" || binding.DisplayName != "" || binding.Generation != 1 {
						t.Fatalf("migration did not retain public metadata: %v", err)
					}
					if _, err := st.LookupDeckJob(ctx, "legacy", scope); !errors.Is(err, ErrNotFound) {
						t.Fatalf("legacy result was eligible: %v", err)
					}
					if i < 2 {
						current, eligible, sourceVersion, err := st.SaveVersions(ctx, snapshot)
						if err != nil || current != 0 || eligible != 0 || sourceVersion != "" {
							t.Fatalf("legacy snapshot was eligible: %d/%d %q %v", current, eligible, sourceVersion, err)
						}
						if _, _, err := st.GetSaveImport(ctx, snapshot); !errors.Is(err, ErrNotFound) {
							t.Fatalf("legacy snapshot could be read: %v", err)
						}
						var blob []byte
						if err := st.DB().QueryRowContext(ctx, `SELECT player_blob FROM save_imports WHERE binding_id=1`).Scan(&blob); err != nil || !bytes.Equal(blob, []byte{1, 35}) {
							t.Fatalf("migration did not retain legacy ciphertext: %v", err)
						}
					}
					if i == 1 {
						summary := model.InventorySummary{ProfileID: binding.ProfileID, AccountID: "51", ImportedAt: time.Now(), SHA256: "fresh"}
						if version, err := st.UpsertSaveImport(ctx, snapshot, 0, []byte{4, 5, 6}, summary); err != nil || version != 1 {
							t.Fatalf("could not replace legacy with a verified snapshot: version=%d %v", version, err)
						}
					}
					if i == 2 {
						if _, summary, err := st.GetSaveImport(ctx, snapshot); err != nil || summary.SHA256 != "fresh" {
							t.Fatalf("verified import lost after reopen: %v", err)
						}
						if err := st.DeleteBinding(ctx, binding.ID, &scope); err != nil {
							t.Fatal(err)
						}
						if n, err := st.CountSaveImports(ctx); err != nil || n != 0 {
							t.Fatalf("unbind did not delete the snapshot: count=%d, err=%v", n, err)
						}
					}
				}()
			}
		})
	}
}
