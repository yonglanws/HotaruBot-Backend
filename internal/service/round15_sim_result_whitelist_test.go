package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

func TestRound15SimDoneResultEnvelopeWhitelistDropsPlayerEcho(t *testing.T) {
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/recommend" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"status":"ok",
			"engine":{"name":"ournotes-deck","version":"0.0.12"},
			"dataset":{"id":"synthetic"},
			"attribution":"synthetic attribution",
			"result":{"proven":true,"teams":[]},
			"player":{"_player":{"sentinel":"player-echo-secret-sentinel"}},
			"rawDump":[1,2,3]
		}`))
	}))
	defer worker.Close()

	svc, _ := newTestService(t, &fakeProvider{})
	svc.cfg.HaneokaWorkerURL = worker.URL
	ctx := WithRequestScope(context.Background(), model.RequestScope{Platform: "qq", Sender: "synthetic-sim-user", Region: "tw", Audience: "group"})

	job, err := svc.CreateSimDeckJob(ctx, "tw", 9, 100001, "expert", json.RawMessage(`{"kind":"score"}`))
	if err != nil {
		t.Fatalf("CreateSimDeckJob: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	var done model.DeckJob
	for time.Now().Before(deadline) {
		cur, err := svc.SimDeckJob(ctx, job.ID)
		if err != nil {
			t.Fatalf("SimDeckJob: %v", err)
		}
		if cur.Status == "done" {
			done = cur
			break
		}
		if cur.Status == "failed" {
			t.Fatalf("sim job failed unexpectedly: %s", cur.Error)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if done.Status != "done" {
		t.Fatalf("sim job did not finish in time: status=%s", done.Status)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(done.Result, &fields); err != nil {
		t.Fatalf("unmarshal result envelope: %v", err)
	}
	wantKeys := map[string]bool{"status": true, "engine": true, "dataset": true, "attribution": true, "result": true}
	if len(fields) != len(wantKeys) {
		t.Fatalf("result envelope key count = %d, want %d: keys=%v", len(fields), len(wantKeys), fields)
	}
	for k := range fields {
		if !wantKeys[k] {
			t.Fatalf("unexpected non-whitelist key in result envelope: %q", k)
		}
	}
	if _, ok := fields["player"]; ok {
		t.Fatalf("player echo must be dropped from sim result envelope")
	}
	if strings.Contains(string(done.Result), "player-echo-secret-sentinel") || strings.Contains(string(done.Result), "rawDump") {
		t.Fatalf("leaked non-whitelist payload in result envelope")
	}
}
