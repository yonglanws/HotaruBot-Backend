package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hotarubot/ournotes-cloud/internal/model"
)

func TestFailStaleDeckJobsClosesQueuedAndRunning(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "ournotes.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	for _, job := range []model.DeckJob{
		{ID: "queued", BindingID: 1, Region: "tw", Status: "queued"},
		{ID: "running", BindingID: 1, Region: "tw", Status: "running"},
		{ID: "done", BindingID: 1, Region: "tw", Status: "done"},
	} {
		if err := st.CreateDeckJob(ctx, job); err != nil {
			t.Fatalf("create %s: %v", job.ID, err)
		}
	}
	n, err := st.FailStaleDeckJobs(ctx, "restart")
	if err != nil {
		t.Fatalf("fail stale: %v", err)
	}
	if n != 2 {
		t.Fatalf("closed %d jobs, want 2", n)
	}
	for _, id := range []string{"queued", "running"} {
		job, err := st.GetDeckJob(ctx, id)
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		if job.Status != "failed" || job.Error != "restart" {
			t.Fatalf("%s = %q/%q, want failed/restart", id, job.Status, job.Error)
		}
	}
	job, err := st.GetDeckJob(ctx, "done")
	if err != nil {
		t.Fatalf("get done: %v", err)
	}
	if job.Status != "done" {
		t.Fatalf("done status = %q", job.Status)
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
	for _, job := range []model.DeckJob{
		{ID: "a-old", BindingID: 1, Region: "tw", Status: "done", CreatedAt: now.Add(-3 * time.Hour)},
		{ID: "a-new", BindingID: 1, Region: "tw", Status: "done", CreatedAt: now.Add(-2 * time.Hour)},
		{ID: "b-old", BindingID: 2, Region: "tw", Status: "done", CreatedAt: now.Add(-3 * time.Hour)},
		{ID: "b-new", BindingID: 2, Region: "tw", Status: "done", CreatedAt: now.Add(-2 * time.Hour)},
	} {
		if err := st.CreateDeckJob(ctx, job); err != nil {
			t.Fatalf("create %s: %v", job.ID, err)
		}
	}
	n, err := st.PurgeDeckJobs(ctx, now.Add(-time.Hour), 1)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if n != 2 {
		t.Fatalf("purged %d jobs, want 2", n)
	}
	for _, id := range []string{"a-new", "b-new"} {
		if _, err := st.GetDeckJob(ctx, id); err != nil {
			t.Fatalf("%s should be kept: %v", id, err)
		}
	}
	for _, id := range []string{"a-old", "b-old"} {
		if _, err := st.GetDeckJob(ctx, id); err == nil {
			t.Fatalf("%s should be deleted", id)
		}
	}
}
