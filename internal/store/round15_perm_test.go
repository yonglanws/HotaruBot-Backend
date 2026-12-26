package store

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRound15SQLiteFilesAreOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits do not apply on Windows; verified on Linux/CI and cross-compile")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cloud.db")
	// Pre-create with world-readable permissions; Open must tighten to 0600.
	if err := os.WriteFile(dbPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dbPath, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		info, err := os.Stat(p)
		if err != nil {
			if os.IsNotExist(err) && p != dbPath {
				continue
			}
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("database file %s mode = %v, group/other bits must be 0", filepath.Base(p), info.Mode().Perm())
		}
	}
}
