package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

func TestSimulateDeckJobRunsWithoutSaveAndIsolatesCaller(t *testing.T) {
	var received map[string]any
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/recommend" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","result":{"proven":true,"teams":[]}}`))
	}))
	defer worker.Close()

	svc, _ := newTestService(t, &fakeProvider{})
	svc.cfg.HaneokaWorkerURL = worker.URL
	ctxA := WithRequestScope(context.Background(), model.RequestScope{Platform: "qq", Sender: "userA", Region: "tw", Audience: "group"})
	ctxB := WithRequestScope(context.Background(), model.RequestScope{Platform: "qq", Sender: "userB", Region: "tw", Audience: "group"})

	job, err := svc.CreateSimDeckJob(ctxA, "tw", 9, 100001, "expert", json.RawMessage(`{"kind":"score","rosterPreset":"ownedMax"}`))
	if err != nil {
		t.Fatalf("CreateSimDeckJob: %v", err)
	}
	if job.Status != "queued" {
		t.Fatalf("status=%q want queued", job.Status)
	}
	var goal map[string]any
	if err := json.Unmarshal(job.Goal, &goal); err != nil {
		t.Fatalf("unmarshal job goal: %v", err)
	}
	if goal["rosterPreset"] != "allMax" {
		t.Fatalf("expected server-enforced allMax, got %v", goal["rosterPreset"])
	}

	deadline := time.Now().Add(3 * time.Second)
	var done bool
	for time.Now().Before(deadline) {
		cur, err := svc.SimDeckJob(ctxA, job.ID)
		if err != nil {
			t.Fatalf("SimDeckJob(ctxA): %v", err)
		}
		if cur.Status == "done" {
			done = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !done {
		t.Fatalf("sim deck job did not complete")
	}
	if _, hasPlayer := received["player"]; hasPlayer {
		t.Fatalf("simulate request must not include player save: %v", received)
	}
	if _, err := svc.SimDeckJob(ctxB, job.ID); err == nil {
		t.Fatalf("expected other caller to be denied access to sim job")
	}
}
