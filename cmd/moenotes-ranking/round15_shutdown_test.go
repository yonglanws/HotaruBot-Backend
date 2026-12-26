package main

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/ranking"
	_ "modernc.org/sqlite"
)

func TestRound15RunGracefulShutdownDoesNotKillInflightRequest(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	_ = probe.Close()

	dbPath := filepath.Join(t.TempDir(), "ranking.db")
	cfg := ranking.Config{
		ListenAddr:       addr,
		DBPath:           dbPath,
		DataDir:          filepath.Dir(dbPath),
		APIKey:           "rk-test-api-key",
		AdminKey:         "rk-test-admin-key",
		UpstreamMode:     "gateway",
		GatewayBase:      "http://127.0.0.1:1",
		GatewayKey:       "", // keep sampler disabled
		MaxRPS:           0,
		SampleWorkers:    1,
		Timeout:          time.Second,
		SampleInterval:   60 * time.Second,
		FastInterval:     30 * time.Second,
		FinalInterval:    15 * time.Second,
		MinInterval:      10 * time.Second,
		MaxInterval:      5 * time.Minute,
		Heartbeat:        30 * time.Minute,
		RetentionRaw:     24 * time.Hour,
		RetentionPollLog: 24 * time.Hour,
		LogLevel:         "error",
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	doneCh := make(chan error, 1)
	go func() { doneCh <- run(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil))) }()

	httpClient := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := httpClient.Get("http://" + addr + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("ranking API did not become healthy in time")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Hold an external SQLite write lock so handleAdminImportEvents blocks inside
	// its write transaction (SQLite busy_timeout is 5000ms).
	extDB, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(500)")
	if err != nil {
		t.Fatal(err)
	}
	defer extDB.Close()
	conn, err := extDB.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("acquire external write lock: %v", err)
	}

	type result struct {
		status int
		body   string
		err    error
	}
	resultCh := make(chan result, 1)
	go func() {
		payload := `{"region":"tw","source":"round15-test","events":[{"eventId":777,"name":"lock test","startAt":1790000000,"endAt":1790600000}]}`
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/admin/events/import", bytes.NewBufferString(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer rk-test-admin-key")
		resp, err := httpClient.Do(req)
		if err != nil {
			resultCh <- result{err: err}
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		resultCh <- result{status: resp.StatusCode, body: string(b)}
	}()

	// Give the handler time to block on the write lock, then trigger shutdown.
	time.Sleep(200 * time.Millisecond)
	cancel()

	// Unfixed run() calls requestCancel() immediately, aborting this request
	// before it can finish once the DB lock is released.
	select {
	case early := <-resultCh:
		t.Fatalf("in-flight request returned before DB lock release during shutdown: status=%d err=%v body=%s", early.status, early.err, early.body)
	case <-time.After(300 * time.Millisecond):
	}

	// Release the external DB lock; the in-flight handler should now complete 200.
	if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-resultCh:
		if res.err != nil || res.status != http.StatusOK {
			t.Fatalf("in-flight request failed to complete after lock release: status=%d err=%v body=%s", res.status, res.err, res.body)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("in-flight request never finished after releasing DB lock")
	}

	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("run() returned error on clean shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run() did not return within shutdown budget")
	}
}
