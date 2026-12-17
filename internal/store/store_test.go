package store

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/secret"
)

func seedLegacyJobs(t *testing.T, st *Store, jobs []model.DeckJob) {
	t.Helper()
	for _, job := range jobs {
		if _, err := st.DB().ExecContext(t.Context(), `INSERT INTO deck_jobs(id,binding_id,region,event_id,status,created_at,updated_at)
VALUES(?,?,?,0,?,?,?)`, job.ID, job.BindingID, job.Region, job.Status, job.CreatedAt.Unix(), job.CreatedAt.Unix()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFailStaleDeckJobsClosesQueuedAndRunning(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "ournotes.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	seedLegacyJobs(t, st, []model.DeckJob{
		{ID: "queued", BindingID: 1, Region: "tw", Status: "queued"},
		{ID: "running", BindingID: 1, Region: "tw", Status: "running"},
		{ID: "done", BindingID: 1, Region: "tw", Status: "done"},
	})
	n, err := st.FailStaleDeckJobs(ctx, "restart")
	if err != nil {
		t.Fatalf("fail stale: %v", err)
	}
	if n != 2 {
		t.Fatalf("closed %d jobs, want 2", n)
	}
	for _, id := range []string{"queued", "running", "done"} {
		var status, message string
		if err := st.DB().QueryRowContext(ctx, `SELECT status,error FROM deck_jobs WHERE id=?`, id).Scan(&status, &message); err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		if id == "done" && (status != "done" || message != "") || id != "done" && (status != "failed" || message != "restart") {
			t.Fatalf("unexpected maintenance state for %s: %q/%q", id, status, message)
		}
	}
}

func TestSnapshotVersionGuardsImportAndDeckResultWrites(t *testing.T) {
	ctx := t.Context()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	subject := model.SaveOwnerSubject{AppID: "fixture-app", Platform: "bot:0123456789abcdef0123456789ab",
		Sender: "sender", Region: "tw", ProfileID: "21111111111"}
	binding, err := st.UpsertBinding(ctx, model.Binding{Platform: subject.Platform, PlatformUserID: subject.Sender,
		Region: subject.Region, ProfileID: subject.ProfileID})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := model.SaveSnapshot{BindingID: binding.ID, Generation: binding.Generation,
		Grant: model.SaveOwnerGrant{Subject: subject, DownloadAccountID: "51", ProofVersion: "fixture-1"}}
	summary := model.InventorySummary{AccountID: "51", SHA256: "first"}
	snapshot.Version, err = st.UpsertSaveImport(ctx, snapshot, 0, []byte{1}, summary)
	if err != nil || snapshot.Version != 1 {
		t.Fatalf("first snapshot: version=%d err=%v", snapshot.Version, err)
	}
	job := model.DeckJob{ID: "fixture-job", Status: "queued", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := st.CreateDeckJob(ctx, job, snapshot); err != nil {
		t.Fatal(err)
	}
	if err := st.StartDeckJob(ctx, job.ID, snapshot); err != nil {
		t.Fatal(err)
	}
	summary.SHA256 = "refresh"
	if version, err := st.UpsertSaveImport(ctx, snapshot, 1, []byte{2}, summary); err != nil || version != 2 {
		t.Fatalf("refresh: version=%d err=%v", version, err)
	}
	if _, err := st.UpsertSaveImport(ctx, snapshot, 1, []byte{1}, summary); !errors.Is(err, ErrBindingChanged) {
		t.Fatalf("racing import overwrote a newer snapshot: %v", err)
	}
	if err := st.SaveDeckResult(ctx, job.ID, snapshot, []byte(`{"status":"ok"}`)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale job accepted a result: %v", err)
	}
	if _, err := st.GetDeckJob(ctx, job.ID, snapshot); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale job returned its payload: %v", err)
	}
}

func TestPurgeDeckJobsDeletesExpiredAndCapsRecent(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "ournotes.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	now := time.Now().UTC()
	seedLegacyJobs(t, st, []model.DeckJob{
		{ID: "expired-a", BindingID: 1, Region: "tw", Status: "done", CreatedAt: now.Add(-2 * time.Hour)},
		{ID: "expired-b", BindingID: 2, Region: "tw", Status: "done", CreatedAt: now.Add(-3 * time.Hour)},
		{ID: "active-old", BindingID: 1, Region: "tw", Status: "running", CreatedAt: now.Add(-2 * time.Hour)},
		{ID: "recent-a1", BindingID: 1, Region: "tw", Status: "done", CreatedAt: now.Add(-50 * time.Minute)},
		{ID: "recent-a2", BindingID: 1, Region: "tw", Status: "done", CreatedAt: now.Add(-40 * time.Minute)},
		{ID: "recent-a3", BindingID: 1, Region: "tw", Status: "done", CreatedAt: now.Add(-30 * time.Minute)},
		{ID: "recent-b1", BindingID: 2, Region: "tw", Status: "done", CreatedAt: now.Add(-50 * time.Minute)},
	})
	n, err := st.PurgeDeckJobs(ctx, now.Add(-time.Hour), 2)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if n != 3 {
		t.Fatalf("purged %d jobs, want 3 (two expired + capped recent)", n)
	}
	for id, want := range map[string]int{
		"expired-a": 0, "expired-b": 0, "active-old": 1,
		"recent-a1": 0, "recent-a2": 1, "recent-a3": 1, "recent-b1": 1,
	} {
		var count int
		if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM deck_jobs WHERE id=?`, id).Scan(&count); err != nil || count != want {
			t.Fatalf("%s: count=%d want=%d err=%v", id, count, want, err)
		}
	}
}

func TestSaveSummaryIsEncryptedAtRestAndLegacyRowsMigrate(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "ournotes.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	subject := model.SaveOwnerSubject{AppID: "fixture-app", Platform: "bot:0123456789abcdef0123456789ab",
		Sender: "sender", Region: "tw", ProfileID: "21111111111"}
	binding, err := st.UpsertBinding(ctx, model.Binding{Platform: subject.Platform, PlatformUserID: subject.Sender,
		Region: subject.Region, ProfileID: subject.ProfileID})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := model.SaveSnapshot{BindingID: binding.ID, Generation: binding.Generation,
		Grant: model.SaveOwnerGrant{Subject: subject, DownloadAccountID: "12345678901", ProofVersion: "fixture-1"}}
	summary := model.InventorySummary{AccountID: "12345678901", Name: "Secret Player", SHA256: "first", ImportedAt: time.Now().UTC()}
	snapshot.Version, err = st.UpsertSaveImport(ctx, snapshot, 0, []byte{1}, summary)
	if err != nil {
		t.Fatal(err)
	}
	// The plaintext row written before installing the cipher is migrated.
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	box, err := secret.New(key, "")
	if err != nil {
		t.Fatal(err)
	}
	st.SetSummaryCipher(box)
	migrated, err := st.EncryptPlaintextSummaries(ctx)
	if err != nil || migrated != 1 {
		t.Fatalf("migrate summaries: count=%d err=%v", migrated, err)
	}
	var stored string
	if err := st.DB().QueryRowContext(ctx, `SELECT summary_json FROM save_imports WHERE binding_id=?`, binding.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored, encryptedSummaryPrefix) || strings.Contains(stored, "Secret Player") || strings.Contains(stored, summary.AccountID) {
		t.Fatalf("summary_json was not encrypted at rest: %q", stored[:min(len(stored), 24)])
	}
	got, err := st.GetSaveSummary(ctx, snapshot)
	if err != nil || got.Name != summary.Name || got.AccountID != summary.AccountID {
		t.Fatalf("decrypt summary: %+v err=%v", got, err)
	}
	// A new write is encrypted directly, and migration is idempotent.
	summary.Name = "Refreshed Player"
	if _, err := st.UpsertSaveImport(ctx, snapshot, 1, []byte{2}, summary); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().QueryRowContext(ctx, `SELECT summary_json FROM save_imports WHERE binding_id=?`, binding.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored, encryptedSummaryPrefix) || strings.Contains(stored, "Refreshed Player") {
		t.Fatalf("new summary_json was not encrypted: %q", stored[:min(len(stored), 24)])
	}
	if again, err := st.EncryptPlaintextSummaries(ctx); err != nil || again != 0 {
		t.Fatalf("second migration: count=%d err=%v", again, err)
	}
}

func TestDeleteBindingRemovesDeckJobsAndPreference(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "ournotes.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	const platform = "bot:0123456789abcdef0123456789ab"
	const sender = "cleanup-user"
	scope := model.RequestScope{Platform: platform, Sender: sender, Region: "tw", Audience: "private"}
	first, err := st.UpsertBinding(ctx, model.Binding{Platform: platform, PlatformUserID: sender, Region: "tw", ProfileID: "21111111111"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.UpsertBinding(ctx, model.Binding{Platform: platform, PlatformUserID: sender, Region: "tw", ProfileID: "22222222222"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertUserPreference(ctx, model.UserPreference{Platform: platform, PlatformUserID: sender, DefaultRegion: "tw"}); err != nil {
		t.Fatal(err)
	}
	seedLegacyJobs(t, st, []model.DeckJob{
		{ID: "job-first", BindingID: first.ID, Region: "tw", Status: "done", CreatedAt: time.Now()},
		{ID: "job-second", BindingID: second.ID, Region: "tw", Status: "done", CreatedAt: time.Now()},
	})
	if _, err := st.DeleteBindingWithPromotion(ctx, first.ID, &scope); err != nil {
		t.Fatal(err)
	}
	var jobs, prefs int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM deck_jobs WHERE id='job-first'`).Scan(&jobs); err != nil || jobs != 0 {
		t.Fatalf("deleted binding job count=%d err=%v", jobs, err)
	}
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM deck_jobs WHERE id='job-second'`).Scan(&jobs); err != nil || jobs != 1 {
		t.Fatalf("remaining binding job count=%d err=%v", jobs, err)
	}
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM user_preferences WHERE platform=? AND platform_user_id=?`, platform, sender).Scan(&prefs); err != nil || prefs != 1 {
		t.Fatalf("preference after first delete=%d err=%v", prefs, err)
	}
	if _, err := st.DeleteBindingWithPromotion(ctx, second.ID, &scope); err != nil {
		t.Fatal(err)
	}
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM user_preferences WHERE platform=? AND platform_user_id=?`, platform, sender).Scan(&prefs); err != nil || prefs != 0 {
		t.Fatalf("preference after last delete=%d err=%v", prefs, err)
	}
}

func TestCacheDeletePrefixIsExactAndCaseSensitive(t *testing.T) {
	ctx := t.Context()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, key := range []string{"profile:a", "profiles:b", "Profile:c", "x_y", "x%y"} {
		if err := st.CacheSet(ctx, key, []byte("v"), "application/json", time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if deleted, err := st.CacheDeletePrefix(ctx, "profile:"); err != nil || deleted != 1 {
		t.Fatalf("deleted=%d err=%v, want 1", deleted, err)
	}
	if deleted, err := st.CacheDeletePrefix(ctx, "x_"); err != nil || deleted != 1 {
		t.Fatalf("exact prefix deleted %d rows, want 1", deleted)
	}
	if _, _, _, ok, err := st.CacheGet(ctx, "x%y"); err != nil || !ok {
		t.Fatalf("wildcard-like key x%%y was removed: ok=%v err=%v", ok, err)
	}
	if _, _, _, ok, err := st.CacheGet(ctx, "profiles:b"); err != nil || !ok {
		t.Fatalf("profiles:b was removed: ok=%v err=%v", ok, err)
	}
	if _, _, _, ok, err := st.CacheGet(ctx, "Profile:c"); err != nil || !ok {
		t.Fatalf("case-sensitive prefix removed Profile:c: ok=%v err=%v", ok, err)
	}
}
