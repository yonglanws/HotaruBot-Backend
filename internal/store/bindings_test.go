package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

func TestMigrateV2ToV3PreservesDataAndForeignKeys(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "v2.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	const v2Schema = `
CREATE TABLE bindings (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  platform TEXT NOT NULL,
  platform_user_id TEXT NOT NULL,
  region TEXT NOT NULL,
  profile_id TEXT NOT NULL,
  player_id TEXT NOT NULL DEFAULT '',
  display_name TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  generation INTEGER NOT NULL DEFAULT 1,
  UNIQUE(platform, platform_user_id, region)
);
CREATE TABLE save_imports (
  binding_id INTEGER PRIMARY KEY,
  save_server TEXT NOT NULL,
  account_id TEXT NOT NULL,
  sha256 TEXT NOT NULL,
  player_blob BLOB NOT NULL,
  summary_json TEXT NOT NULL,
  imported_at INTEGER NOT NULL,
  binding_generation INTEGER NOT NULL DEFAULT 0,
  download_profile_id TEXT NOT NULL DEFAULT '',
  proof_app_id TEXT NOT NULL DEFAULT '',
  proof_version TEXT NOT NULL DEFAULT '',
  snapshot_version INTEGER NOT NULL DEFAULT 0,
  FOREIGN KEY(binding_id) REFERENCES bindings(id) ON DELETE CASCADE
);
CREATE TABLE deck_jobs (
  id TEXT PRIMARY KEY,
  binding_id INTEGER NOT NULL,
  region TEXT NOT NULL,
  event_id INTEGER NOT NULL,
  song_id INTEGER NOT NULL DEFAULT 0,
  difficulty TEXT NOT NULL DEFAULT '',
  goal_json TEXT NOT NULL DEFAULT '{}',
  status TEXT NOT NULL,
  result_json TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  binding_generation INTEGER NOT NULL DEFAULT 0,
  snapshot_version INTEGER NOT NULL DEFAULT 0,
  proof_version TEXT NOT NULL DEFAULT ''
);
INSERT INTO bindings(id, platform, platform_user_id, region, profile_id, player_id, display_name, created_at, generation)
VALUES(7, 'bot:0123456789abcdef0123456789ab', 'user-1', 'tw', '21111111111', 'p-1', 'Kasumi', 1000, 3);
INSERT INTO save_imports(binding_id, save_server, account_id, sha256, player_blob, summary_json, imported_at, binding_generation, download_profile_id, proof_app_id, proof_version, snapshot_version)
VALUES(7, 'intl', '51', 'abc', x'0102', '{"accountId":"51"}', 1001, 3, '21111111111', 'app_1', 'pv-1', 2);
PRAGMA user_version = 2;`
	if _, err := old.ExecContext(ctx, v2Schema); err != nil {
		_ = old.Close()
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var userVersion int
	if err := st.DB().QueryRowContext(ctx, `PRAGMA user_version`).Scan(&userVersion); err != nil || userVersion != 3 {
		t.Fatalf("user_version=%d err=%v, want 3", userVersion, err)
	}
	rows, err := st.DB().QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		_ = rows.Close()
		t.Fatal("foreign_key_check reported violations after v3 migration")
	}
	_ = rows.Close()

	got, err := st.GetBinding(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if !got.IsPrimary || got.SlotOrder != 1 || got.Generation != 3 || got.DisplayName != "Kasumi" {
		t.Fatalf("unexpected migrated binding: %+v", got)
	}

	// Partial unique index must prevent two primaries in the same region.
	if _, err := st.DB().ExecContext(ctx, `
INSERT INTO bindings(platform, platform_user_id, region, profile_id, slot_order, is_primary, created_at, generation)
VALUES('bot:0123456789abcdef0123456789ab', 'user-1', 'tw', '22222222222', 2, 1, 1002, 1)`); err == nil {
		t.Fatal("expected partial unique index to reject second primary in same region")
	}

	// Foreign key ON DELETE CASCADE must still fire after table rebuild.
	scope := model.RequestScope{Platform: got.Platform, Sender: got.PlatformUserID, Region: "tw", Audience: "private"}
	if _, err := st.DeleteBindingWithPromotion(ctx, 7, &scope); err != nil {
		t.Fatal(err)
	}
	if n, err := st.CountSaveImports(ctx); err != nil || n != 0 {
		t.Fatalf("expected save_imports cascade delete, count=%d err=%v", n, err)
	}
}

func TestMultiAccountBindingsIdempotencyAndPromotion(t *testing.T) {
	ctx := t.Context()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const bot = "bot:0123456789abcdef0123456789ab"
	const sender = "u-1"
	scope := model.RequestScope{Platform: bot, Sender: sender, Region: "tw", Audience: "private"}

	b1, created, err := st.UpsertBindingWithOptions(ctx, model.Binding{
		Platform: bot, PlatformUserID: sender, Region: "tw", ProfileID: "21111111111", DisplayName: "First",
	}, false, 3)
	if err != nil || !created || !b1.IsPrimary || b1.SlotOrder != 1 || b1.Generation != 1 {
		t.Fatalf("first bind: %+v created=%v err=%v", b1, created, err)
	}

	// Attach a save snapshot to b1 to verify idempotent rebind never bumps generation.
	snap := model.SaveSnapshot{
		BindingID: b1.ID, Generation: b1.Generation,
		Grant: model.SaveOwnerGrant{
			Subject:           model.SaveOwnerSubject{AppID: "app", Platform: bot, Sender: sender, Region: "tw", ProfileID: b1.ProfileID},
			DownloadAccountID: "51", ProofVersion: "pv-1",
		},
	}
	snap.Version, err = st.UpsertSaveImport(ctx, snap, 0, []byte{1, 2, 3}, model.InventorySummary{AccountID: "51", SHA256: "s1", ImportedAt: time.Now()})
	if err != nil || snap.Version != 1 {
		t.Fatalf("import save: ver=%d err=%v", snap.Version, err)
	}

	b2, created, err := st.UpsertBindingWithOptions(ctx, model.Binding{
		Platform: bot, PlatformUserID: sender, Region: "tw", ProfileID: "22222222222", DisplayName: "Second",
	}, false, 3)
	if err != nil || !created || b2.IsPrimary || b2.SlotOrder != 2 || b2.Generation != 1 {
		t.Fatalf("second bind: %+v created=%v err=%v", b2, created, err)
	}

	b3, created, err := st.UpsertBindingWithOptions(ctx, model.Binding{
		Platform: bot, PlatformUserID: sender, Region: "tw", ProfileID: "23333333333", DisplayName: "Third",
	}, false, 3)
	if err != nil || !created || b3.IsPrimary || b3.SlotOrder != 3 {
		t.Fatalf("third bind: %+v created=%v err=%v", b3, created, err)
	}

	// 4th binding hits region limit (3).
	if _, _, err := st.UpsertBindingWithOptions(ctx, model.Binding{
		Platform: bot, PlatformUserID: sender, Region: "tw", ProfileID: "24444444444",
	}, false, 3); !errors.Is(err, ErrBindingLimitExceeded) {
		t.Fatalf("expected ErrBindingLimitExceeded, got %v", err)
	}

	// Idempotent rebind of b1 updates metadata without bumping generation or invalidating save.
	b1Again, created, err := st.UpsertBindingWithOptions(ctx, model.Binding{
		Platform: bot, PlatformUserID: sender, Region: "tw", ProfileID: "21111111111", DisplayName: "First-Renamed",
	}, false, 3)
	if err != nil || created || b1Again.ID != b1.ID || b1Again.Generation != 1 || !b1Again.IsPrimary || b1Again.DisplayName != "First-Renamed" {
		t.Fatalf("idempotent rebind: %+v created=%v err=%v", b1Again, created, err)
	}
	if _, sum, err := st.GetSaveImport(ctx, snap); err != nil || sum.SHA256 != "s1" {
		t.Fatalf("idempotent rebind invalidated save: err=%v", err)
	}

	// Idempotent rebind of b2 with setPrimary=true switches primary without bumping generation.
	b2Promoted, created, err := st.UpsertBindingWithOptions(ctx, model.Binding{
		Platform: bot, PlatformUserID: sender, Region: "tw", ProfileID: "22222222222", DisplayName: "Second-Primary",
	}, true, 3)
	if err != nil || created || b2Promoted.ID != b2.ID || !b2Promoted.IsPrimary || b2Promoted.SlotOrder != 2 || b2Promoted.Generation != 1 {
		t.Fatalf("promote via upsert: %+v created=%v err=%v", b2Promoted, created, err)
	}

	// Default GetBindingByUser returns current primary (b2).
	def, err := st.GetBindingByUser(ctx, bot, sender, "tw")
	if err != nil || def.ID != b2.ID {
		t.Fatalf("GetBindingByUser got %+v, want b2 (%d), err=%v", def, b2.ID, err)
	}

	// Delete primary (b2): lowest remaining slot_order (b1, slot_order=1) is promoted.
	promotedID, err := st.DeleteBindingWithPromotion(ctx, b2.ID, &scope)
	if err != nil || promotedID != b1.ID {
		t.Fatalf("delete b2: promotedID=%d want=%d err=%v", promotedID, b1.ID, err)
	}
	def, err = st.GetBindingByUser(ctx, bot, sender, "tw")
	if err != nil || def.ID != b1.ID || !def.IsPrimary {
		t.Fatalf("expected b1 promoted, got %+v err=%v", def, err)
	}

	// SetPrimaryBinding switches to b3; deleting b3 promotes remaining b1.
	b3Prim, err := st.SetPrimaryBinding(ctx, b3.ID, &scope)
	if err != nil || !b3Prim.IsPrimary {
		t.Fatalf("SetPrimaryBinding b3: %+v err=%v", b3Prim, err)
	}
	promotedID, err = st.DeleteBindingWithPromotion(ctx, b3.ID, &scope)
	if err != nil || promotedID != b1.ID {
		t.Fatalf("delete b3: promotedID=%d want=%d err=%v", promotedID, b1.ID, err)
	}

	// Deleting last binding returns promotedID=0.
	promotedID, err = st.DeleteBindingWithPromotion(ctx, b1.ID, &scope)
	if err != nil || promotedID != 0 {
		t.Fatalf("delete last b1: promotedID=%d err=%v", promotedID, err)
	}
}

func TestUserPreferencesRoundTrip(t *testing.T) {
	ctx := t.Context()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := st.GetUserPreference(ctx, "bot:0123456789abcdef0123456789ab", "u1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	pref, err := st.UpsertUserPreference(ctx, model.UserPreference{
		Platform: "bot:0123456789abcdef0123456789ab", PlatformUserID: "u1", DefaultRegion: "jp",
	})
	if err != nil || pref.DefaultRegion != "jp" {
		t.Fatalf("upsert pref: %+v err=%v", pref, err)
	}
	got, err := st.GetUserPreference(ctx, pref.Platform, pref.PlatformUserID)
	if err != nil || got.DefaultRegion != "jp" {
		t.Fatalf("get pref: %+v err=%v", got, err)
	}
	cleared, err := st.UpsertUserPreference(ctx, model.UserPreference{
		Platform: pref.Platform, PlatformUserID: pref.PlatformUserID, DefaultRegion: "",
	})
	if err != nil || cleared.DefaultRegion != "" {
		t.Fatalf("clear pref: %+v err=%v", cleared, err)
	}
}
