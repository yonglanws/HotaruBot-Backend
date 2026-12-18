package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestArenaPlayerCapsAndDeduplicatesWindowRows(t *testing.T) {
	rows := make([]string, 0, 300)
	for i := 0; i < 300; i++ {
		rank := (i % 99) + 1
		profileID := "21111111111"
		if rank != 50 {
			profileID = "2111998" + itoa(1000+rank)
		}
		rows = append(rows, arenaRowJSON(rank, 1000-rank, profileID, "p"+itoa(rank)))
	}
	lookup := &fakeArenaLookup{
		searchJSON: `{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","observedAtMs":1000,"row":` +
			arenaRowJSON(50, 950, "21111111111", "self") + `}`,
		windowJSON: `{"region":"tw","seasonId":"2","bandId":"1","start":1,"end":100,"maxRank":100,"observedAtMs":1000,"rows":[` +
			strings.Join(rows, ",") + `]}`,
	}
	svc, _ := newTestService(t, &fakeProvider{})
	svc.SetArenaLookup(lookup)
	raw, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111", 49)
	if err != nil {
		t.Fatal(err)
	}
	var response ArenaPlayerResponse
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if response.WindowStart != 1 || response.WindowEnd != 99 {
		t.Fatalf("window=%d..%d, want 1..99", response.WindowStart, response.WindowEnd)
	}
	if len(response.Ranking) > 99 {
		t.Fatalf("ranking rows=%d, want <= 99", len(response.Ranking))
	}
	seen := make(map[int64]bool, len(response.Ranking))
	for _, entry := range response.Ranking {
		if seen[entry.Rank] {
			t.Fatalf("duplicate rank %d in normalized window", entry.Rank)
		}
		seen[entry.Rank] = true
	}
	if !seen[50] {
		t.Fatal("self rank missing from window")
	}
	var selfFound bool
	for _, entry := range response.Ranking {
		if entry.Rank == 50 && entry.IsSelf {
			selfFound = true
		}
	}
	if !selfFound {
		t.Fatal("self row was not preserved")
	}
}
