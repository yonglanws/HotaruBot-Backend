package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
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

func TestPurgeDeckJobsKeepsNewestPerBinding(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "ournotes.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	now := time.Now().UTC()
	seedLegacyJobs(t, st, []model.DeckJob{
		{ID: "a-old", BindingID: 1, Region: "tw", Status: "done", CreatedAt: now.Add(-3 * time.Hour)},
		{ID: "a-new", BindingID: 1, Region: "tw", Status: "done", CreatedAt: now.Add(-2 * time.Hour)},
		{ID: "b-old", BindingID: 2, Region: "tw", Status: "done", CreatedAt: now.Add(-3 * time.Hour)},
		{ID: "b-new", BindingID: 2, Region: "tw", Status: "done", CreatedAt: now.Add(-2 * time.Hour)},
	})
	n, err := st.PurgeDeckJobs(ctx, now.Add(-time.Hour), 1)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if n != 2 {
		t.Fatalf("purged %d jobs, want 2", n)
	}
	for id, want := range map[string]int{"a-new": 1, "b-new": 1, "a-old": 0, "b-old": 0} {
		var count int
		if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM deck_jobs WHERE id=?`, id).Scan(&count); err != nil || count != want {
			t.Fatalf("%s: count=%d want=%d err=%v", id, count, want, err)
		}
	}
}
