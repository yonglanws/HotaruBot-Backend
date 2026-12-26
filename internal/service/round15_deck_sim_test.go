package service

import (
	"bytes"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

func TestRound15ClampDeckTimeLimitConsistentNumericForms(t *testing.T) {
	cases := []struct {
		raw  string
		want int
	}{
		{`{"timeLimitMs":"5000"}`, 5000},
		{`{"timeLimitMs":" 5000 "}`, 5000},
		{`{"timeLimitMs":0}`, minDeckTimeLimitMs},
		{`{"timeLimitMs":-5}`, minDeckTimeLimitMs},
		{`{"timeLimitMs":500}`, minDeckTimeLimitMs},
		{`{"timeLimitMs":"0"}`, minDeckTimeLimitMs},
		{`{"timeLimitMs":100000000000000000000}`, maxDeckTimeLimitMs},
		{`{"timeLimitMs":-100000000000000000000}`, minDeckTimeLimitMs},
		{`{"timeLimitMs":1e400}`, maxDeckTimeLimitMs},
		{`{"timeLimitMs":"9999999999999999999999999999"}`, maxDeckTimeLimitMs},
	}
	for _, tc := range cases {
		out, err := clampDeckTimeLimit(json.RawMessage(tc.raw), false)
		if err != nil {
			t.Fatalf("clamp(%s) unexpected error: %v", tc.raw, err)
		}
		var obj map[string]any
		if err := json.Unmarshal(out, &obj); err != nil {
			t.Fatal(err)
		}
		if got, ok := obj["timeLimitMs"].(float64); !ok || int(got) != tc.want {
			t.Fatalf("clamp(%s) timeLimitMs = %v, want %d", tc.raw, obj["timeLimitMs"], tc.want)
		}
	}

	// Non-timeLimitMs numbers must not suffer float64 precision loss, and an
	// overflowing float literal in an unrelated field must not fail the goal.
	preserve, err := clampDeckTimeLimit(json.RawMessage(`{"timeLimitMs":5000,"big":9007199254740993,"exp":1e400}`), true)
	if err != nil {
		t.Fatalf("clamp with big int / exp literal failed: %v", err)
	}
	if !bytes.Contains(preserve, []byte(`"big":9007199254740993`)) {
		t.Fatalf("goal big integer was rewritten by float64 round-trip: %s", string(preserve))
	}
	if !bytes.Contains(preserve, []byte(`"rosterPreset":"allMax"`)) {
		t.Fatalf("forceAllMax missing: %s", string(preserve))
	}
}

func TestRound15StoreSimJobNeverEvictsActiveJobs(t *testing.T) {
	svc := &Service{}
	now := time.Now()
	put := func(id, status string) {
		svc.storeSimJob(model.DeckJob{ID: id, Status: status, CreatedAt: now.UTC(), UpdatedAt: now.UTC()}, "caller")
	}

	// Oldest entry (index 0) is actively queued; the other 63 are done.
	put("active-queued", "queued")
	for i := 0; i < maxSimDeckJobs-1; i++ {
		put("done-"+strconv.Itoa(i), "done")
	}
	// Inserting beyond capacity must evict a terminal entry, never active-queued.
	for i := 0; i < 5; i++ {
		put("new-done-"+strconv.Itoa(i), "done")
		if !storeSimJobInserted(svc, "probe-"+strconv.Itoa(i)) {
			t.Fatalf("insert with terminal entries available must succeed")
		}
		svc.simJobsMu.Lock()
		_, alive := svc.simJobs["active-queued"]
		mapLen := len(svc.simJobs)
		orderLen := len(svc.simJobsOrder)
		svc.simJobsMu.Unlock()
		if !alive {
			t.Fatalf("active queued job evicted by storeSimJob (insert %d)", i)
		}
		if mapLen != maxSimDeckJobs || orderLen != mapLen {
			t.Fatalf("simJobs map/order size mismatch: map=%d order=%d", mapLen, orderLen)
		}
	}

	// Now make ALL entries active (queued/running). Further inserts must be
	// refused (return false so caller returns 429), never evicting active jobs.
	svc.simJobsMu.Lock()
	ids := make([]string, 0, len(svc.simJobs))
	for id, entry := range svc.simJobs {
		job := entry.job
		job.Status = "running"
		entry.job = job
		svc.simJobs[id] = entry
		ids = append(ids, id)
	}
	svc.simJobsMu.Unlock()

	if storeSimJobInserted(svc, "overflow-all-active") {
		t.Fatal("storeSimJob accepted new job when all 64 slots are active")
	}
	svc.simJobsMu.Lock()
	defer svc.simJobsMu.Unlock()
	for _, id := range ids {
		if _, ok := svc.simJobs[id]; !ok {
			t.Fatalf("active job %s was evicted on full-active insert", id)
		}
	}
	if len(svc.simJobs) != maxSimDeckJobs || len(svc.simJobsOrder) != maxSimDeckJobs {
		t.Fatalf("size changed after refused insert: map=%d order=%d", len(svc.simJobs), len(svc.simJobsOrder))
	}
}

func storeSimJobInserted(svc *Service, id string) bool {
	now := time.Now()
	svc.storeSimJob(model.DeckJob{ID: id, Status: "done", CreatedAt: now.UTC(), UpdatedAt: now.UTC()}, "caller")
	svc.simJobsMu.Lock()
	defer svc.simJobsMu.Unlock()
	_, ok := svc.simJobs[id]
	return ok
}
