package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

func round15BloatedGoal(t *testing.T) json.RawMessage {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i := 0; i < 16; i++ {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(`"s`)
		buf.WriteString(strconv.Itoa(i))
		buf.WriteString(`":"`)
		buf.WriteString(strings.Repeat("<", 60000))
		buf.WriteByte('"')
	}
	buf.WriteByte('}')
	raw := buf.Bytes()
	// Raw wire JSON fits inside the HTTP 1 MiB decode cap (~960 KiB) and passes
	// per-string 64 KiB rules, but expands ~6x under default HTML-escaping json.Marshal.
	if len(raw) >= 1<<20 {
		t.Fatalf("fixture exceeds 1 MiB HTTP body limit: %d", len(raw))
	}
	return raw
}

func TestRound15DeckGoalStoredSizeAndHTMLBloatBounded(t *testing.T) {
	bloated := round15BloatedGoal(t)
	out, err := clampDeckTimeLimit(bloated, true)
	if err == nil {
		t.Fatalf("expected oversized serialized goal to be rejected, got %d bytes", len(out))
	}
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Field != "goal" {
		t.Fatalf("expected ValidationError on field goal, got %T: %v", err, err)
	}

	// Rejected CreateSimDeckJob must not store bloated goals in the in-memory table.
	svc := &Service{cfg: config.Config{DeckMaxPendingPerUser: 4}}
	_, err = svc.CreateSimDeckJob(context.Background(), "tw", 1, 0, "expert", bloated)
	if !errors.As(err, &ve) {
		t.Fatalf("CreateSimDeckJob expected ValidationError, got %v", err)
	}
	if len(svc.simJobs) != 0 {
		t.Fatalf("rejected goal still left %d entries in simJobs", len(svc.simJobs))
	}

	// Normal-sized goals keep their literal characters without HTML-escape expansion.
	normal := json.RawMessage(`{"kind":"score","note":"a<b>&c"}`)
	normOut, err := clampDeckTimeLimit(normal, true)
	if err != nil {
		t.Fatalf("normal goal rejected: %v", err)
	}
	if bytes.Contains(normOut, []byte(`\u003c`)) || !bytes.Contains(normOut, []byte(`a<b>&c`)) {
		t.Fatalf("goal was HTML-escape inflated: %s", string(normOut))
	}
	var decoded map[string]any
	if err := json.Unmarshal(normOut, &decoded); err != nil {
		t.Fatalf("clamped goal is not valid JSON: %v", err)
	}
	if decoded["rosterPreset"] != "allMax" || decoded["timeLimitMs"] != float64(maxDeckTimeLimitMs) {
		t.Fatalf("clamped goal lost required fields: %v", decoded)
	}
}

func TestRound15ClampDeckTimeLimitHugeFloatClampsToMax(t *testing.T) {
	cases := []struct {
		raw  string
		want float64
	}{
		{`{"timeLimitMs":1e300}`, maxDeckTimeLimitMs},
		{`{"timeLimitMs":999999999999999999999}`, maxDeckTimeLimitMs},
		{`{"timeLimitMs":10001}`, maxDeckTimeLimitMs},
		{`{"timeLimitMs":0.5}`, minDeckTimeLimitMs},
		{`{"timeLimitMs":5000}`, 5000},
	}
	for _, tc := range cases {
		out, err := clampDeckTimeLimit(json.RawMessage(tc.raw), true)
		if err != nil {
			t.Fatalf("clamp(%s) error: %v", tc.raw, err)
		}
		var obj map[string]any
		if err := json.Unmarshal(out, &obj); err != nil {
			t.Fatal(err)
		}
		if got, ok := obj["timeLimitMs"].(float64); !ok || got != tc.want {
			t.Fatalf("clamp(%s) timeLimitMs = %v, want %v", tc.raw, obj["timeLimitMs"], tc.want)
		}
	}
}

func TestRound15SimQueueFullDoesNotRetainRejectedGoal(t *testing.T) {
	goal := json.RawMessage(`{"kind":"score"}`)
	svc := &Service{
		cfg:       config.Config{HaneokaWorkerURL: "http://127.0.0.1:1", DeckMaxPendingPerUser: 4},
		deckQueue: make(chan deckTask), // unbuffered, no consumer -> non-blocking enqueue hits default
	}
	_, err := svc.CreateSimDeckJob(context.Background(), "tw", 1, 0, "expert", goal)
	var up *upstream.Error
	if !errors.As(err, &up) || up.Status != 429 || up.Code != "deck_queue_full" {
		t.Fatalf("expected 429 deck_queue_full, got %v", err)
	}
	for id, entry := range svc.simJobs {
		if len(entry.job.Goal) != 0 {
			t.Fatalf("rejected queue-full sim job %s retained %d bytes of goal", id, len(entry.job.Goal))
		}
	}
}

func TestRound15ArenaProgressDeterministicUnderCap(t *testing.T) {
	ranks := make(map[string]any, 200)
	for i := 1; i <= 200; i++ {
		ranks[strconv.Itoa(i)] = map[string]any{"_rank": i}
	}
	points := make(map[string]any, 600)
	for i := 101; i <= 700; i++ {
		points[strconv.Itoa(i)] = map[string]any{"_lp": i * 10}
	}
	player := map[string]any{
		"_arenaRanks":  ranks,
		"_arenaPoints": points,
	}
	first, err := json.Marshal(buildSaveProgression(player, model.InventorySummary{}))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		next, err := json.Marshal(buildSaveProgression(player, model.InventorySummary{}))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first, next) {
			t.Fatalf("arena progression output changed on iteration %d for identical input", i)
		}
	}
}
