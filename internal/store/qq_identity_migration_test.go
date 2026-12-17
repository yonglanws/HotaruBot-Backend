package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

func TestMigrateLegacyQQIdentityMergesAdapterHashesAndKeepsProofs(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy-qq.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	const schema = `
CREATE TABLE bindings (
  id INTEGER PRIMARY KEY AUTOINCREMENT, platform TEXT NOT NULL, platform_user_id TEXT NOT NULL,
  region TEXT NOT NULL, profile_id TEXT NOT NULL, player_id TEXT NOT NULL DEFAULT '',
  display_name TEXT NOT NULL DEFAULT '', slot_order INTEGER NOT NULL DEFAULT 1,
  is_primary INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, generation INTEGER NOT NULL DEFAULT 1,
  UNIQUE(platform, platform_user_id, region, profile_id)
);
CREATE UNIQUE INDEX idx_bindings_primary_per_region ON bindings(platform, platform_user_id, region) WHERE is_primary=1;
CREATE TABLE save_imports (
  binding_id INTEGER PRIMARY KEY, save_server TEXT NOT NULL, account_id TEXT NOT NULL,
  sha256 TEXT NOT NULL, player_blob BLOB NOT NULL, summary_json TEXT NOT NULL, imported_at INTEGER NOT NULL,
  binding_generation INTEGER NOT NULL DEFAULT 0, download_profile_id TEXT NOT NULL DEFAULT '',
  proof_app_id TEXT NOT NULL DEFAULT '', proof_version TEXT NOT NULL DEFAULT '', snapshot_version INTEGER NOT NULL DEFAULT 0,
  source_version TEXT NOT NULL DEFAULT '', source_uploaded_at INTEGER NOT NULL DEFAULT 0,
  FOREIGN KEY(binding_id) REFERENCES bindings(id) ON DELETE CASCADE
);
CREATE TABLE binding_links (
  ticket_hash TEXT PRIMARY KEY, platform TEXT NOT NULL, platform_user_id TEXT NOT NULL,
  expires_at INTEGER NOT NULL, state TEXT NOT NULL, results_json TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL DEFAULT 0, UNIQUE(platform, platform_user_id)
);
CREATE TABLE user_preferences (
  platform TEXT NOT NULL, platform_user_id TEXT NOT NULL, default_region TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL, PRIMARY KEY(platform, platform_user_id)
);
PRAGMA user_version=5;`
	if _, err := old.ExecContext(ctx, schema); err != nil {
		_ = old.Close()
		t.Fatal(err)
	}
	const seed = `
INSERT INTO bindings(id,platform,platform_user_id,region,profile_id,slot_order,is_primary,created_at,generation) VALUES
 (1,'bot:aaaaaaaaaaaaaaaaaaaaaaaaaaaa','2155762216','tw','29746438291',1,1,100,1),
 (2,'bot:aaaaaaaaaaaaaaaaaaaaaaaaaaaa','2155762216','tw','27034518621',2,0,300,1),
 (3,'bot:bbbbbbbbbbbbbbbbbbbbbbbbbbbb','2155762216','tw','29746438291',1,0,200,1),
 (4,'bot:bbbbbbbbbbbbbbbbbbbbbbbbbbbb','2155762216','tw','27034518621',2,1,250,1),
 (5,'bot:aaaaaaaaaaaaaaaaaaaaaaaaaaaa','OPENID_ABC','jp','123456',1,1,150,1),
 (6,'bot:aaaaaaaaaaaaaaaaaaaaaaaaaaaa','2791341584','tw','21743740132',1,1,400,1),
 (7,'bot:bbbbbbbbbbbbbbbbbbbbbbbbbbbb','2791341584','tw','21743740132',1,1,410,1);
INSERT INTO save_imports(binding_id,save_server,account_id,sha256,player_blob,summary_json,imported_at,
 binding_generation,download_profile_id,proof_app_id,proof_version,snapshot_version)
VALUES
 (3,'intl','29746438291','s1',x'01','{}',500,1,'29746438291','app','p-old-1',2),
 (4,'intl','27034518621','s2',x'02','{}',510,1,'27034518621','app','p-old-2',1);
INSERT INTO user_preferences VALUES
 ('bot:aaaaaaaaaaaaaaaaaaaaaaaaaaaa','2155762216','tw',300),
 ('bot:bbbbbbbbbbbbbbbbbbbbbbbbbbbb','2155762216','jp',100),
 ('bot:aaaaaaaaaaaaaaaaaaaaaaaaaaaa','OPENID_ABC','jp',120);
INSERT INTO binding_links VALUES
 ('pending-old','bot:aaaaaaaaaaaaaaaaaaaaaaaaaaaa','2155762216',999,'pending','',10),
 ('done-old','bot:bbbbbbbbbbbbbbbbbbbbbbbbbbbb','2155762216',999,'completed','{}',20);`
	if _, err := old.ExecContext(ctx, seed); err != nil {
		_ = old.Close()
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	for attempt := 0; attempt < 2; attempt++ {
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var version int
		if err := st.DB().QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 6 {
			t.Fatalf("user_version=%d err=%v", version, err)
		}
		rows, err := st.ListBindingsByRegion(ctx, model.CanonicalQQPlatform, "2155762216", "tw")
		if err != nil || len(rows) != 2 {
			t.Fatalf("merged bindings=%+v err=%v", rows, err)
		}
		if rows[0].ProfileID != "29746438291" || !rows[0].IsPrimary || rows[0].SlotOrder != 1 ||
			rows[1].ProfileID != "27034518621" || rows[1].IsPrimary || rows[1].SlotOrder != 2 {
			t.Fatalf("unexpected merged slots: %+v", rows)
		}
		if rows[0].ProofPlatform != "bot:bbbbbbbbbbbbbbbbbbbbbbbbbbbb" ||
			rows[1].ProofPlatform != "bot:bbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
			t.Fatalf("legacy proof platform was not preserved: %+v", rows)
		}
		if n, err := st.CountSaveImports(ctx); err != nil || n != 2 {
			t.Fatalf("save imports=%d err=%v", n, err)
		}
		// Non-numeric openid rows stay in their adapter namespace.
		openid, err := st.ListBindingsByRegion(ctx, "bot:aaaaaaaaaaaaaaaaaaaaaaaaaaaa", "OPENID_ABC", "jp")
		if err != nil || len(openid) != 1 || openid[0].ProfileID != "123456" {
			t.Fatalf("openid binding changed: %+v err=%v", openid, err)
		}
		pref, err := st.GetUserPreference(ctx, model.CanonicalQQPlatform, "2155762216")
		if err != nil || pref.DefaultRegion != "tw" {
			t.Fatalf("preference=%+v err=%v", pref, err)
		}
		var oldPrefs int
		if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM user_preferences WHERE platform LIKE 'bot:%' AND platform_user_id='2155762216'`).Scan(&oldPrefs); err != nil || oldPrefs != 0 {
			t.Fatalf("legacy preferences remain: %d err=%v", oldPrefs, err)
		}
		var pending, completed int
		if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM binding_links WHERE state='pending'`).Scan(&pending); err != nil || pending != 0 {
			t.Fatalf("pending legacy link remains: %d err=%v", pending, err)
		}
		if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM binding_links WHERE state='completed' AND platform=? AND platform_user_id='2155762216'`, model.CanonicalQQPlatform).Scan(&completed); err != nil || completed != 1 {
			t.Fatalf("completed receipt not migrated: %d err=%v", completed, err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
