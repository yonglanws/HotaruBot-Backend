package service

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"testing"

	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

type fakeArenaLookup struct {
	searchJSON  string
	windowJSON  string
	searchErr   error
	windowErr   error
	searchHits  int
	windowHits  int
	windowStart int64
}

func (f *fakeArenaLookup) ArenaPlayer(_ context.Context, _ string, _, _ int64, _ string) ([]byte, error) {
	f.searchHits++
	if f.searchErr != nil {
		return nil, f.searchErr
	}
	return []byte(f.searchJSON), nil
}

func (f *fakeArenaLookup) ArenaRankingWindow(_ context.Context, _ string, _, _, start int64) ([]byte, error) {
	f.windowHits++
	f.windowStart = start
	if f.windowErr != nil {
		return nil, f.windowErr
	}
	return []byte(f.windowJSON), nil
}

func arenaRowJSON(rank int, point int, profileID, name string) string {
	return `{"rank":` + itoa(rank) + `,"tied":false,"playerId":"player-` + profileID + `","profileId":"` + profileID +
		`","name":"` + name + `","rankExp":123456,"favoriteMemberCardId":64,"favoriteMemberExp":100,"favoriteMemberAwakeCount":2,"favoriteMemberRank":3,"score":null,"point":` +
		itoa(point) + `,"deckId":1,"deckName":"deck","totalPower":1234567,"cards":[{"slot":0,"memberCardId":64,"memberExp":10,"memberAwakeCount":2,"memberRank":3,"supportCardId":51,"supportExp":20,"supportRank":2}]}`
}

func itoa(value int) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func TestArenaPlayerNormalizesWindowAndCaches(t *testing.T) {
	lookup := &fakeArenaLookup{
		searchJSON: `{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","searchedTo":20,"observedAtMs":1797472260462,"row":` +
			arenaRowJSON(10, 500, "21111111111", "self") + `}`,
		windowJSON: `{"region":"tw","seasonId":"2","bandId":"1","start":5,"end":104,"maxRank":20,"observedAtMs":1797472260462,"rows":[` +
			arenaRowJSON(5, 505, "21111111110", "p5") + `,` +
			arenaRowJSON(6, 504, "21111111112", "p6") + `,` +
			arenaRowJSON(7, 503, "21111111113", "p7") + `,` +
			arenaRowJSON(8, 502, "21111111114", "p8") + `,` +
			arenaRowJSON(9, 501, "21111111115", "p9") + `,` +
			arenaRowJSON(10, 500, "21111111111", "self") + `,` +
			arenaRowJSON(11, 499, "21111111116", "p11") + `]}`,
	}
	svc, _ := newTestService(t, &fakeProvider{})
	svc.SetArenaLookup(lookup)
	for i := 0; i < 2; i++ {
		raw, err := svc.ArenaPlayer(context.Background(), "TW", 2, 1, "21111111111", 5)
		if err != nil {
			t.Fatal(err)
		}
		var response ArenaPlayerResponse
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		if response.Region != "tw" || response.SeasonID != 2 || response.BandID != 1 ||
			response.ProfileID != "21111111111" || response.Rank != 10 || response.Point != 500 ||
			response.MaxRank != 20 || response.WindowStart != 5 || response.WindowEnd != 15 {
			t.Fatalf("unexpected response: %+v", response)
		}
		if response.ObservedAt != 1797472260 {
			t.Fatalf("observedAt=%d", response.ObservedAt)
		}
		if len(response.Ranking) != 7 {
			t.Fatalf("ranking rows=%d", len(response.Ranking))
		}
		self := response.Ranking[5]
		if self.Rank != 10 || self.Point != 500 || !self.IsSelf ||
			self.Profile.ProfileID != "21111111111" || self.Profile.Name != "self" ||
			self.Profile.FavoriteMemberCard.CardID != 64 || self.Profile.RankExp != 123456 {
			t.Fatalf("unexpected self row: %+v", self)
		}
		if len(self.Deck.Cards) != 1 || self.Deck.Cards[0].MemberCard.CardID != 64 ||
			self.Deck.Cards[0].SupportCard.CardID != 51 {
			t.Fatalf("unexpected deck: %+v", self.Deck)
		}
	}
	if lookup.searchHits != 1 || lookup.windowHits != 1 || lookup.windowStart != 5 {
		t.Fatalf("cache miss repeated upstream calls: search=%d window=%d start=%d",
			lookup.searchHits, lookup.windowHits, lookup.windowStart)
	}
}

func TestArenaPlayerClipsWindowToBoardAndInsertsMissingSelf(t *testing.T) {
	lookup := &fakeArenaLookup{
		searchJSON: `{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","observedAtMs":1000,"row":` +
			arenaRowJSON(3, 0, "21111111111", "self") + `}`,
		windowJSON: `{"region":"tw","seasonId":"2","bandId":"1","start":1,"end":100,"maxRank":4,"observedAtMs":1000,"rows":[` +
			arenaRowJSON(1, 10, "21111111110", "p1") + `,` +
			arenaRowJSON(2, 5, "21111111112", "p2") + `]}`,
	}
	svc, _ := newTestService(t, &fakeProvider{})
	svc.SetArenaLookup(lookup)
	raw, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111", 5)
	if err != nil {
		t.Fatal(err)
	}
	var response ArenaPlayerResponse
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if response.WindowStart != 1 || response.WindowEnd != 4 || response.MaxRank != 4 {
		t.Fatalf("window=%d..%d max=%d", response.WindowStart, response.WindowEnd, response.MaxRank)
	}
	if len(response.Ranking) != 3 {
		t.Fatalf("rows=%d, want 3", len(response.Ranking))
	}
	if response.Ranking[2].Rank != 3 || !response.Ranking[2].IsSelf {
		t.Fatalf("missing self was not inserted in order: %+v", response.Ranking)
	}
}

func TestArenaPlayerNotFound(t *testing.T) {
	lookup := &fakeArenaLookup{
		searchJSON: `{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","searchedTo":20,"observedAtMs":1,"row":null}`,
	}
	svc, _ := newTestService(t, &fakeProvider{})
	svc.SetArenaLookup(lookup)
	_, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111", 5)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusNotFound || upstreamErr.Code != "arena_player_not_found" {
		t.Fatalf("expected 404 arena_player_not_found, got %v", err)
	}
	if lookup.windowHits != 0 {
		t.Fatalf("window fetched for an unranked player")
	}
}

func TestArenaPlayerDisabledAndValidation(t *testing.T) {
	svc, _ := newTestService(t, &fakeProvider{})
	if _, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111", 5); !errors.Is(err, ErrArenaLookupDisabled) {
		t.Fatalf("expected ErrArenaLookupDisabled, got %v", err)
	}
	for _, tc := range []struct {
		region  string
		season  int64
		band    int64
		profile string
		window  int
	}{
		{"cn", 2, 1, "21111111111", 5},
		{"tw", 0, 1, "21111111111", 5},
		{"tw", 2, 0, "21111111111", 5},
		{"tw", 2, 1, "31119987976", 5},
		{"tw", 2, 1, "21111111111", 50},
	} {
		if _, err := svc.ArenaPlayer(context.Background(), tc.region, tc.season, tc.band, tc.profile, tc.window); err == nil {
			t.Fatalf("expected validation error for %+v", tc)
		} else {
			var validation *ValidationError
			if !errors.As(err, &validation) {
				t.Fatalf("expected ValidationError for %+v, got %T %v", tc, err, err)
			}
		}
	}
}

func TestArenaPlayerRejectsRankOverflow(t *testing.T) {
	lookup := &fakeArenaLookup{
		searchJSON: `{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","observedAtMs":1000,"row":` +
			arenaRowJSON(math.MaxInt64, 1, "21111111111", "self") + `}`,
		windowJSON: `{"region":"tw","seasonId":"2","bandId":"1","start":1,"end":100,"maxRank":100,"observedAtMs":1000,"rows":[]}`,
	}
	svc, _ := newTestService(t, &fakeProvider{})
	svc.SetArenaLookup(lookup)
	_, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111", 5)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusBadGateway ||
		upstreamErr.Code != "arena_lookup_invalid_response" {
		t.Fatalf("overflowing rank = %v, want invalid response", err)
	}
	if lookup.windowHits != 0 {
		t.Fatalf("window fetched for an overflowing rank")
	}
}

func TestArenaPlayerRejectsMalformedOrMismatchedResponse(t *testing.T) {
	for _, search := range []string{
		`not-json`,
		`{"region":"jp","seasonId":"2","bandId":"1","profileId":"21111111111","row":` + arenaRowJSON(1, 1, "21111111111", "x") + `}`,
		`{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","row":` + arenaRowJSON(0, 1, "21111111111", "x") + `}`,
		`{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","row":` + arenaRowJSON(1, 1, "21111111116", "x") + `}`,
		`{"region":"tw","seasonId":"2","bandId":"1","row":` + arenaRowJSON(1, 1, "21111111111", "x") + `}`,
		`{"region":"tw","seasonId":"2","bandId":"1","profileId":"","row":` + arenaRowJSON(1, 1, "21111111111", "x") + `}`,
		`{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","row":{"rank":1,"point":1}}`,
	} {
		lookup := &fakeArenaLookup{searchJSON: search}
		svc, _ := newTestService(t, &fakeProvider{})
		svc.SetArenaLookup(lookup)
		_, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111", 5)
		var upstreamErr *upstream.Error
		if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusBadGateway ||
			upstreamErr.Code != "arena_lookup_invalid_response" {
			t.Fatalf("search=%s: expected invalid response, got %v", search, err)
		}
	}
}

func TestArenaPlayerFiltersWindowByNormalizedRank(t *testing.T) {
	lookup := &fakeArenaLookup{
		searchJSON: `{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","observedAtMs":1000,"row":` +
			arenaRowJSON(10, 500, "21111111111", "self") + `}`,
		windowJSON: `{"region":"tw","seasonId":"2","bandId":"1","start":5,"end":50,"maxRank":20,"observedAtMs":1000,"rows":[` +
			arenaRowJSON(4, 506, "21111111110", "out-before") + `,` +
			arenaRowJSON(7, 503, "21111111112", "inside") + `,` +
			arenaRowJSON(20, 490, "21111111113", "out-after") + `]}`,
	}
	svc, _ := newTestService(t, &fakeProvider{})
	svc.SetArenaLookup(lookup)
	raw, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111", 5)
	if err != nil {
		t.Fatal(err)
	}
	var response ArenaPlayerResponse
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Ranking) != 2 || response.Ranking[0].Rank != 7 || response.Ranking[1].Rank != 10 {
		t.Fatalf("unexpected filtered rows: %+v", response.Ranking)
	}
	if response.WindowStart != 5 || response.WindowEnd != 15 {
		t.Fatalf("window=%d..%d", response.WindowStart, response.WindowEnd)
	}
}
