package bootstrap

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/store"
)

func TestNewFailsWhenStaleDeckJobsCannotBeClosed(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cloud.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("seed store: %v", err)
	}
	if _, err := st.DB().ExecContext(t.Context(), `INSERT INTO deck_jobs(id,binding_id,region,event_id,status,created_at,updated_at)
VALUES('stale-job',1,'tw',1,'running',1,1)`); err != nil {
		t.Fatalf("seed job: %v", err)
	}
	if _, err := st.DB().ExecContext(t.Context(), `CREATE TRIGGER reject_deck_job_update
BEFORE UPDATE ON deck_jobs BEGIN SELECT RAISE(ABORT, 'forced failure'); END`); err != nil {
		t.Fatalf("seed trigger: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}
	cfg := config.Config{
		DataDir:                dir,
		DBPath:                 dbPath,
		UpstreamMode:           "gateway",
		MoenotesAPIBase:        "http://127.0.0.1:1",
		MoenotesAPIKey:         "fixture-key",
		UpstreamTimeout:        5 * time.Second,
		UpstreamMaxConcurrency: 2,
	}
	app, err := New(cfg, "test")
	if err == nil {
		app.Run(t.Context())
		t.Fatal("New succeeded despite stale deck job update failure")
	}
	if app != nil {
		t.Fatal("New returned an App alongside an error")
	}
	if !strings.Contains(err.Error(), "close stale deck jobs") {
		t.Fatalf("New error = %v, want close stale deck jobs context", err)
	}
}
