package bootstrap

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/config"
)

func TestRound15BootstrapListenConflictLeavesDataDirUntouched(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()

	dir := t.TempDir()
	dataDir := filepath.Join(dir, "cloud-data")
	dbPath := filepath.Join(dataDir, "cloud.db")
	cfg := config.Config{
		ListenAddr:             occupied.Addr().String(),
		DataDir:                dataDir,
		DBPath:                 dbPath,
		UpstreamMode:           "gateway",
		MoenotesAPIBase:        "http://127.0.0.1:1",
		MoenotesAPIKey:         "fixture-key",
		UpstreamTimeout:        2 * time.Second,
		UpstreamMaxConcurrency: 2,
		APIKey:                 "read-key",
		AdminKey:               "admin-key",
		OwnerVerifierMode:      "disabled",
	}

	app, err := New(cfg, "round15-test")
	if err == nil {
		if app != nil {
			app.service.Close()
			_ = app.store.Close()
		}
		t.Fatal("New succeeded even though ListenAddr is already bound by another socket")
	}
	if app != nil {
		t.Fatal("New returned a non-nil App alongside an error")
	}
	// Listen failure must abort before DB creation, key generation or
	// FailStaleDeckJobs (which could otherwise fail running jobs of a live peer).
	if _, statErr := os.Stat(dataDir); !os.IsNotExist(statErr) {
		t.Fatalf("dataDir was touched on bind failure (err=%v): stat err = %v", err, statErr)
	}
}
