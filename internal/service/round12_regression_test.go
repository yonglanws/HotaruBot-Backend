package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

func TestMarshalSaveJSONRejectsEscapingExpansion(t *testing.T) {
	// A decoded U+2028 string within the 1 MiB reader limit expands to 2 MiB
	// when re-encoded; the stored plaintext must satisfy the same limits.
	value := map[string]any{
		"_profileId": "21111111111",
		"text":       strings.Repeat("\u2028", (1<<20)/3),
	}
	if _, err := marshalSaveJSON(value, maxSaveJSONBytes); !errors.Is(err, ErrSaveFormat) {
		t.Fatalf("marshalSaveJSON(U+2028) error = %v, want ErrSaveFormat", err)
	}
}

func TestArenaPlayerRejectsOversizedCardArrays(t *testing.T) {
	cards := make([]string, maxArenaCardsPerRow+1)
	for i := range cards {
		cards[i] = `{}`
	}
	row := `{"rank":50,"point":950,"playerId":"21111111111","profileId":"21111111111","name":"p","cards":[` +
		strings.Join(cards, ",") + `]}`
	lookup := &fakeArenaLookup{
		searchJSON: `{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","observedAtMs":1000,"row":` + row + `}`,
		windowJSON: `{"region":"tw","seasonId":"2","bandId":"1","start":1,"end":100,"maxRank":100,"observedAtMs":1000,"rows":[` + row + `]}`,
	}
	svc, _ := newTestService(t, &fakeProvider{})
	svc.SetArenaLookup(lookup)
	_, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111", 49)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) || upstreamErr.Code != "arena_lookup_invalid_response" {
		t.Fatalf("oversized arena cards err = %#v (%v), want arena_lookup_invalid_response", upstreamErr, err)
	}
}
