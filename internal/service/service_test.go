package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

type fakeProvider struct {
	profileJSON  []byte
	rankingJSON  []byte
	saveGzip     []byte
	err          error
	saveHook     func(context.Context, string, string) ([]byte, error)
	profileHits  int
	saveHits     int
	rankingHits  int
	rankingCalls [][]int
	profileCalls [][]string
	card         []byte
	cardHits     int

	deckTrendHits     int
	circleHits        int
	circleSearchHits  int
	circleSearchNames []string
}

func (f *fakeProvider) Name() string { return "fake" }

func (f *fakeProvider) Profile(_ context.Context, _ string, profileID string) (json.RawMessage, error) {
	f.profileHits++
	if f.err != nil {
		return nil, f.err
	}
	if f.profileJSON != nil {
		return f.profileJSON, nil
	}
	return json.RawMessage(`{"id":"fixture-player","profileId":"` + profileID + `","name":"Fixture"}`), nil
}

func (f *fakeProvider) Profiles(_ context.Context, _ string, ids []string) (json.RawMessage, error) {
	f.profileCalls = append(f.profileCalls, append([]string(nil), ids...))
	return json.RawMessage(`{"players":[]}`), nil
}

func (f *fakeProvider) Favorites(context.Context, string, string) (json.RawMessage, error) {
	return json.RawMessage(`{"totalFavorite":1}`), nil
}

func (f *fakeProvider) EventRanking(_ context.Context, _ string, _ int64, ranks []int) (json.RawMessage, error) {
	f.rankingHits++
	f.rankingCalls = append(f.rankingCalls, append([]int(nil), ranks...))
	if f.err != nil {
		return nil, f.err
	}
	return f.rankingJSON, nil
}

func (f *fakeProvider) MusicRanking(context.Context, string, int64) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (f *fakeProvider) ChallengeRanking(context.Context, string, int64) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (f *fakeProvider) ChallengeTotalRanking(context.Context, string, int64) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (f *fakeProvider) ArenaRanking(context.Context, string, int64, int64, int64, *int64) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (f *fakeProvider) EventDeck(context.Context, string, int64, string) (json.RawMessage, error) {
	return json.RawMessage(`{"deck":{}}`), nil
}

func (f *fakeProvider) ArenaDeckTrend(context.Context, string, int64, int64) (json.RawMessage, error) {
	f.deckTrendHits++
	return json.RawMessage(`{"trend":[]}`), nil
}

func (f *fakeProvider) Circle(context.Context, string, string) (json.RawMessage, error) {
	f.circleHits++
	return json.RawMessage(`{"circle":{}}`), nil
}

func (f *fakeProvider) CircleSearch(_ context.Context, _ string, name string) (json.RawMessage, error) {
	f.circleSearchHits++
	f.circleSearchNames = append(f.circleSearchNames, name)
	return json.RawMessage(`{"circles":[]}`), nil
}

func (f *fakeProvider) GachaRates(context.Context, string, int64) (json.RawMessage, error) {
	return json.RawMessage(`{"rates":[]}`), nil
}

func (f *fakeProvider) Announcements(context.Context, string, string) (json.RawMessage, error) {
	return json.RawMessage(`{"announcements":[]}`), nil
}

func (f *fakeProvider) ProfileCard(context.Context, string, string, int) ([]byte, error) {
	f.cardHits++
	if f.card != nil {
		return f.card, nil
	}
	return []byte("\x89PNG\r\n\x1a\n"), nil
}

func (f *fakeProvider) Save(ctx context.Context, region, accountID string) ([]byte, error) {
	f.saveHits++
	if f.saveHook != nil {
		return f.saveHook(ctx, region, accountID)
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.saveGzip, nil
}

func testConfig(t *testing.T) config.Config {
	t.Helper()
	dir := t.TempDir()
	return config.Config{
		DataDir:                dir,
		DBPath:                 filepath.Join(dir, "test.db"),
		APIKey:                 "test-key",
		OpenPlatformClientID:   fixtureApp,
		UpstreamMode:           "gateway",
		UpstreamTimeout:        5 * time.Second,
		UpstreamMaxConcurrency: 4,
		CacheTTLProfile:        time.Minute,
		CacheTTLEvent:          time.Second,
		CacheTTLGacha:          time.Minute,
		CacheTTLAnnouncement:   time.Minute,
		CacheTTLCard:           time.Minute,
	}
}

func newTestService(t *testing.T, fake *fakeProvider, grants ...model.SaveOwnerGrant) (*Service, config.Config) {
	t.Helper()
	cfg := testConfig(t)
	return newTestServiceWithConfig(t, cfg, fake, grants...), cfg
}

func gzipJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestProfileParsesAndCaches(t *testing.T) {
	fake := &fakeProvider{profileJSON: []byte(`{
		"playerProfile": {
			"id": "player-1",
			"profileId": "21111111111",
			"name": "Test Player",
			"rankExp": "1234",
			"lastUpdatedAt": "1700000000",
			"profileCard": {"slot": 1, "name": "My Card", "thumbnailUrl": ["a", "b"]},
			"favoriteMemberCard": {"cardId": "99", "awakeCount": 2, "cardRank": 3}
		}
	}`)}
	svc, _ := newTestService(t, fake)
	ctx := context.Background()

	profile, err := svc.Profile(ctx, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if profile.Name != "Test Player" || profile.PlayerID != "player-1" || profile.RankExp != 1234 {
		t.Fatalf("unexpected profile: %+v", profile)
	}
	if profile.ProfileCard.Pages != 2 || profile.FavoriteMemberCard.CardID != 99 {
		t.Fatalf("unexpected card fields: %+v", profile)
	}
	if _, err := svc.Profile(ctx, "tw", "21111111111"); err != nil {
		t.Fatal(err)
	}
	if fake.profileHits != 1 {
		t.Fatalf("profile should be cached, upstream hits=%d", fake.profileHits)
	}
}

func TestProfileRejectsMismatchedProfileID(t *testing.T) {
	fake := &fakeProvider{profileJSON: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111116","name":"Other"}}`)}
	svc, _ := newTestService(t, fake)
	_, err := svc.Profile(context.Background(), "tw", "21111111111")
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusBadGateway || upstreamErr.Code != "protocol" {
		t.Fatalf("mismatched profile = %v, want 502 protocol", err)
	}
}

func TestProfileDoesNotCacheInvalidResponses(t *testing.T) {
	fake := &fakeProvider{profileJSON: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111116","name":"Other"}}`)}
	svc, _ := newTestService(t, fake)
	ctx := context.Background()
	_, err := svc.Profile(ctx, "tw", "21111111111")
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusBadGateway || upstreamErr.Code != "protocol" {
		t.Fatalf("mismatched profile = %v, want 502 protocol", err)
	}
	fake.profileJSON = []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111111","name":"Fixed"}}`)
	profile, err := svc.Profile(ctx, "tw", "21111111111")
	if err != nil || profile.Name != "Fixed" || fake.profileHits != 2 {
		t.Fatalf("recovered profile = %+v hits=%d err=%v; invalid response must not be cached", profile, fake.profileHits, err)
	}
}

func TestProfileCardRejectsNonPNGAndDoesNotCache(t *testing.T) {
	fake := &fakeProvider{card: []byte("<html>login</html>")}
	svc, _ := newTestService(t, fake)
	ctx := context.Background()
	_, err := svc.ProfileCard(ctx, "tw", "21111111111", 1)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusBadGateway || upstreamErr.Code != "invalid_response" {
		t.Fatalf("non-PNG card = %v, want 502 invalid_response", err)
	}
	fake.card = nil
	body, err := svc.ProfileCard(ctx, "tw", "21111111111", 1)
	if err != nil || !bytes.Equal(body, []byte("\x89PNG\r\n\x1a\n")) || fake.cardHits != 2 {
		t.Fatalf("recovered card body=%q hits=%d err=%v; invalid card must not be cached", body, fake.cardHits, err)
	}
}

func TestProfileRejectsBadID(t *testing.T) {
	svc, _ := newTestService(t, &fakeProvider{})
	if _, err := svc.Profile(context.Background(), "tw", "123"); err == nil {
		t.Fatal("expected validation error")
	}
}

func TestEventRankingPassesThrough(t *testing.T) {
	fake := &fakeProvider{rankingJSON: []byte(`{"ranking":[{"rank":1,"point":100,"profile":{"id":"p","name":"A"}}]}`)}
	svc, _ := newTestService(t, fake)
	raw, err := svc.EventRanking(context.Background(), "tw", 42, []int{1, 10})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`"rank":1`)) {
		t.Fatalf("unexpected ranking: %s", raw)
	}
	if _, err := svc.EventRanking(context.Background(), "tw", 42, []int{0}); err == nil {
		t.Fatal("expected validation error for rank 0")
	}
}

func TestEventRankingCanonicalizesRanks(t *testing.T) {
	fake := &fakeProvider{rankingJSON: []byte(`{"ranking":[{"rank":1,"point":100},{"rank":10,"point":90},{"rank":100,"point":80}]}`)}
	svc, _ := newTestService(t, fake)
	ctx := context.Background()

	if _, err := svc.EventRanking(ctx, "tw", 42, []int{10, 1, 100}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EventRanking(ctx, "tw", 42, []int{1, 10, 100}); err != nil {
		t.Fatal(err)
	}
	if fake.rankingHits != 1 {
		t.Fatalf("expected one upstream call for both orderings, got %d", fake.rankingHits)
	}

	// Duplicates collapse into the same canonical key as well.
	if _, err := svc.EventRanking(ctx, "tw", 42, []int{100, 1, 1, 10}); err != nil {
		t.Fatal(err)
	}
	if fake.rankingHits != 1 {
		t.Fatalf("expected duplicates to hit the same cache entry, got %d calls", fake.rankingHits)
	}

	// The caller's slice must not be reordered in place.
	input := []int{10, 1, 100}
	if _, err := svc.EventRanking(ctx, "tw", 43, input); err != nil {
		t.Fatal(err)
	}
	if input[0] != 10 || input[1] != 1 || input[2] != 100 {
		t.Fatalf("input slice was mutated: %v", input)
	}

	if len(fake.rankingCalls) == 0 {
		t.Fatal("expected recorded ranking calls")
	}
	for _, call := range fake.rankingCalls {
		if len(call) != 3 || call[0] != 1 || call[1] != 10 || call[2] != 100 {
			t.Fatalf("upstream received non-canonical ranks: %v", call)
		}
	}
}

func TestCanonicalRanks(t *testing.T) {
	cases := []struct {
		in   []int
		want []int
	}{
		{nil, []int{}},
		{[]int{10, 1, 100}, []int{1, 10, 100}},
		{[]int{5, 5, 5}, []int{5}},
		{[]int{2, 1}, []int{1, 2}},
	}
	for _, tc := range cases {
		got := canonicalRanks(tc.in)
		if len(got) != len(tc.want) {
			t.Fatalf("canonicalRanks(%v) = %v, want %v", tc.in, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("canonicalRanks(%v) = %v, want %v", tc.in, got, tc.want)
			}
		}
	}
}

func TestImportSaveSummarizesInventory(t *testing.T) {
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111111","name":"Test"}}`),
		saveGzip: gzipJSON(t, map[string]any{
			"_player": map[string]any{
				"_profileId": 21111111111,
				"_name":      "Test Player",
				"_memberCards": []any{
					map[string]any{"_masterId": 101},
					map[string]any{"_masterId": "102"},
					map[string]any{"_masterId": 101},
				},
				"_supportCards": []any{map[string]any{"_masterId": 5}},
				"_characters":   []any{map[string]any{"_masterId": 1, "_exp": 10}},
			},
		}),
	}
	svc, _ := newTestService(t, fake, fixtureGrant("21111111111", "21111111111"))
	ctx := WithRequestScope(t.Context(), fixtureScope)

	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	summary, err := svc.ImportSave(ctx, binding.ID)
	if err != nil {
		t.Fatal(err)
	}
	if summary.AccountID != "21111111111" || summary.Name != "Test Player" {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if summary.MemberCardCount != 3 || summary.SupportCardCount != 1 {
		t.Fatalf("unexpected counts: %+v", summary)
	}
	if len(summary.MemberCardIDs) != 2 || summary.MemberCardIDs[0] != 101 || summary.MemberCardIDs[1] != 102 {
		t.Fatalf("unexpected member ids: %v", summary.MemberCardIDs)
	}
	if summary.Counts["_memberCards"] != 3 {
		t.Fatalf("unexpected counts map: %v", summary.Counts)
	}

	stored, err := svc.Inventory(ctx, binding.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.SHA256 != summary.SHA256 {
		t.Fatalf("stored summary differs: %+v", stored)
	}
	if fake.saveHits != 1 {
		t.Fatalf("save should be fetched once, hits=%d", fake.saveHits)
	}
}

func TestDeckJobWithoutWorker(t *testing.T) {
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111111","name":"Test"}}`),
		saveGzip: gzipJSON(t, map[string]any{
			"_player": map[string]any{"_profileId": 21111111111, "_memberCards": []any{}},
		}),
	}
	svc, _ := newTestService(t, fake, fixtureGrant("21111111111", "21111111111"))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, binding.ID); err != nil {
		t.Fatal(err)
	}
	job, err := svc.CreateDeckJob(ctx, binding.ID, 42, 0, "expert", nil)
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "unavailable" || job.Error == "" {
		t.Fatalf("expected unavailable job, got %+v", job)
	}
}

func TestDeckJobRejectsNonObjectGoal(t *testing.T) {
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111111","name":"Test"}}`),
		saveGzip: gzipJSON(t, map[string]any{
			"_player": map[string]any{"_profileId": 21111111111, "_memberCards": []any{}},
		}),
	}
	svc := newTestServiceWithConfig(t, testConfig(t), fake, fixtureGrant("21111111111", "21111111111"))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, binding.ID); err != nil {
		t.Fatal(err)
	}
	for _, goal := range []json.RawMessage{json.RawMessage(`[]`), json.RawMessage(`"score"`), json.RawMessage(`null`), json.RawMessage(`12`)} {
		_, err := svc.CreateDeckJob(ctx, binding.ID, 42, 7, "expert", goal)
		var validation *ValidationError
		if !errors.As(err, &validation) || validation.Field != "goal" {
			t.Fatalf("goal %s: err = %v, want goal validation error", goal, err)
		}
	}
}

func TestDeckJobWithWorker(t *testing.T) {
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111111","name":"Test"}}`),
		saveGzip: gzipJSON(t, map[string]any{
			"_player": map[string]any{"_profileId": 21111111111, "_memberCards": []any{map[string]any{"_masterId": 1}}},
		}),
	}
	worker := newFakeWorker(t, `{"status":"ok","attribution":"Deck search by ournotes-deck — https://github.com/StarMoe-org/ournotes-deck","result":{"teams":[{"power":123}]},"player":{"_private":"fixture-internal-only"}}`)
	defer worker.Close()
	cfg := testConfig(t)
	cfg.HaneokaWorkerURL = worker.URL
	svc := newTestServiceWithConfig(t, cfg, fake, fixtureGrant("21111111111", "21111111111"))

	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, binding.ID); err != nil {
		t.Fatal(err)
	}
	job, err := svc.CreateDeckJob(ctx, binding.ID, 42, 7, "expert", json.RawMessage(`{"objective":"score"}`))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		current, err := svc.DeckJob(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status == "done" {
			if !bytes.Contains(current.Result, []byte(`"power":123`)) ||
				!bytes.Contains(current.Result, []byte("Deck search by ournotes-deck")) ||
				bytes.Contains(current.Result, []byte("fixture-internal-only")) {
				t.Fatal("worker envelope lost its compact result/attribution or retained echoed inventory")
			}
			return
		}
		if current.Status == "failed" {
			t.Fatalf("job failed: %s", current.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("deck job did not finish")
}

func TestDeckJobWorkerRequestTimeoutMapsToTimeout(t *testing.T) {
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111111","name":"Test"}}`),
		saveGzip: gzipJSON(t, map[string]any{
			"_player": map[string]any{"_profileId": 21111111111, "_memberCards": []any{map[string]any{"_masterId": 1}}},
		}),
	}
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusRequestTimeout)
		_, _ = io.WriteString(w, `{"error":{"code":"request_timeout","message":"cannot read JSON body: request timed out"}}`)
	}))
	defer worker.Close()
	cfg := testConfig(t)
	cfg.HaneokaWorkerURL = worker.URL
	svc := newTestServiceWithConfig(t, cfg, fake, fixtureGrant("21111111111", "21111111111"))

	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, binding.ID); err != nil {
		t.Fatal(err)
	}
	job, err := svc.CreateDeckJob(ctx, binding.ID, 42, 7, "expert", json.RawMessage(`{"objective":"score"}`))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		current, err := svc.DeckJob(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status == "failed" {
			if current.Error != "deck worker timed out" {
				t.Fatalf("408 worker error mapped to %q, want timeout", current.Error)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("deck job did not finish")
}

func TestUpstreamErrorIsNotValidation(t *testing.T) {
	fake := &fakeProvider{err: &upstream.Error{Status: 503, Code: "unavailable", Message: "maintenance"}}
	svc, _ := newTestService(t, fake)
	_, err := svc.Profile(context.Background(), "tw", "21111111111")
	var validation *ValidationError
	if err == nil || errors.As(err, &validation) {
		t.Fatalf("expected upstream error, got %v", err)
	}
}

func TestSaveProgressionAutoImportAndExtract(t *testing.T) {
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111111","name":"Tomori"}}`),
		saveGzip: gzipJSON(t, map[string]any{
			"_player": map[string]any{
				"_profileId": 21111111111,
				"_name":      "Tomori",
				"_characters": []any{
					map[string]any{"_masterId": 10, "_exp": 1500},
				},
				"_liveMusics": []any{
					map[string]any{
						"_liveMusicId": 100001,
						"_difficulties": []any{
							map[string]any{"_difficulty": 3, "_isAllPerfect": true, "_highScore": 900000, "_highScoreRating": 120},
						},
					},
				},
				"_topHighScoreRatings": []any{
					map[string]any{"_mstLiveMusicId": 100001, "_highScoreRating": 125},
				},
				"_memberCards": []any{
					map[string]any{"_masterId": 64, "_exp": 5000, "_awakeCount": 2, "_rank": 3},
				},
				"_supportCards": []any{
					map[string]any{"_masterId": 51, "_exp": 1000, "_rank": 2},
				},
				"_arenaLeagues": []any{
					map[string]any{"_bandId": 1, "_rank": 4, "_lp": 320},
				},
				"_missionLiveStages": []any{
					map[string]any{"_bandId": 1},
					map[string]any{"_bandId": 1},
				},
			},
		}),
	}
	svc, _ := newTestService(t, fake, fixtureGrant("21111111111", "21111111111"))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	prog, err := svc.SaveProgression(ctx, binding.ID, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if fake.saveHits != 1 {
		t.Fatalf("expected 1 save fetch on autoImport, got %d", fake.saveHits)
	}
	if prog.CharacterExps["10"] != 1500 {
		t.Fatalf("unexpected characterExps: %+v", prog.CharacterExps)
	}
	if len(prog.SongProgress) != 1 || prog.SongProgress[0].Difficulty != "expert" || prog.SongProgress[0].Status != 3 {
		t.Fatalf("unexpected songProgress: %+v", prog.SongProgress)
	}
	if prog.TopHighScoreRatings["100001"] != 125 || prog.SongHighScoreRatings["100001"] != 120 {
		t.Fatalf("unexpected ratings: top=%+v song=%+v", prog.TopHighScoreRatings, prog.SongHighScoreRatings)
	}
	if prog.HighScores["100001"] != 900000 {
		t.Fatalf("nested difficulty high score was dropped: %+v", prog.HighScores)
	}
	if len(prog.MemberCards) != 1 || prog.MemberCards[0].Awake != 2 {
		t.Fatalf("unexpected memberCards: %+v", prog.MemberCards)
	}
	if !prog.ArenaPresent || prog.ArenaRanks["1"] != 4 || prog.ArenaLP["1"] != 320 {
		t.Fatalf("unexpected arena: present=%v ranks=%+v lp=%+v", prog.ArenaPresent, prog.ArenaRanks, prog.ArenaLP)
	}
	if prog.MissionStageCounts["1"] != 2 {
		t.Fatalf("unexpected missionStageCounts: %+v", prog.MissionStageCounts)
	}

	// Second call without refresh should reuse encrypted DB copy.
	if _, err := svc.SaveProgression(ctx, binding.ID, false, true); err != nil {
		t.Fatal(err)
	}
	if fake.saveHits != 1 {
		t.Fatalf("expected cached save hit count 1, got %d", fake.saveHits)
	}
}

func TestProfilesCanonicalizesAccountOrder(t *testing.T) {
	fake := &fakeProvider{}
	svc, _ := newTestService(t, fake)
	ctx := context.Background()

	if _, err := svc.Profiles(ctx, "tw", []string{"20000000002", "20000000001", "20000000002"}); err != nil {
		t.Fatal(err)
	}
	if len(fake.profileCalls) != 1 {
		t.Fatalf("upstream calls = %d, want 1", len(fake.profileCalls))
	}
	got := fake.profileCalls[0]
	if len(got) != 2 || got[0] != "20000000001" || got[1] != "20000000002" {
		t.Fatalf("upstream got %v, want [20000000001 20000000002]", got)
	}

	// A reversed request must hit the same cache entry, not call upstream again.
	if _, err := svc.Profiles(ctx, "tw", []string{"20000000001", "20000000002"}); err != nil {
		t.Fatal(err)
	}
	if len(fake.profileCalls) != 1 {
		t.Fatalf("reversed order should reuse cache, upstream calls = %d", len(fake.profileCalls))
	}
}

func TestProfilesRejectsPathTraversalAndInvalidIDs(t *testing.T) {
	fake := &fakeProvider{}
	svc, _ := newTestService(t, fake)
	ctx := context.Background()
	for _, bad := range []string{"../../../saves/intl/21111111111", "21111111111/../x", "abc", "0"} {
		_, err := svc.Profiles(ctx, "tw", []string{bad})
		var validation *ValidationError
		if !errors.As(err, &validation) || validation.Field != "accountIds" {
			t.Fatalf("accountId %q: expected validation error, got %v", bad, err)
		}
	}
	if len(fake.profileCalls) != 0 {
		t.Fatalf("invalid ids reached upstream: %v", fake.profileCalls)
	}
}

func TestPlayerIDRejectsDotSegments(t *testing.T) {
	fake := &fakeProvider{}
	svc, _ := newTestService(t, fake)
	ctx := context.Background()
	for _, bad := range []string{"..", ".", "a/b", "a%2Fb", "a\\b"} {
		if _, err := svc.Favorites(ctx, "tw", bad); err == nil {
			t.Fatalf("Favorites accepted invalid playerId %q", bad)
		}
		if _, err := svc.EventDeck(ctx, "tw", 42, bad); err == nil {
			t.Fatalf("EventDeck accepted invalid playerId %q", bad)
		}
	}
}

func TestArenaDeckTrendValidatesAndCaches(t *testing.T) {
	fake := &fakeProvider{}
	svc, _ := newTestService(t, fake)
	ctx := context.Background()

	for _, tc := range []struct {
		region   string
		seasonID int64
		musicID  int64
	}{
		{"cn", 42, 100},
		{"tw", 0, 100},
		{"tw", -1, 100},
		{"tw", 42, 0},
		{"tw", 42, -1},
	} {
		if _, err := svc.ArenaDeckTrend(ctx, tc.region, tc.seasonID, tc.musicID); err == nil {
			t.Fatalf("ArenaDeckTrend accepted %+v", tc)
		}
	}
	if fake.deckTrendHits != 0 {
		t.Fatalf("invalid input reached upstream %d times", fake.deckTrendHits)
	}
	for i := 0; i < 2; i++ {
		if _, err := svc.ArenaDeckTrend(ctx, "TW", 42, 100); err != nil {
			t.Fatal(err)
		}
	}
	if fake.deckTrendHits != 1 {
		t.Fatalf("expected cache hit on repeat, upstream calls=%d", fake.deckTrendHits)
	}
	if _, err := svc.ArenaDeckTrend(ctx, "tw", 42, 101); err != nil {
		t.Fatal(err)
	}
	if fake.deckTrendHits != 2 {
		t.Fatalf("musicId must be part of the cache key, upstream calls=%d", fake.deckTrendHits)
	}
}

func TestCircleValidatesAndCaches(t *testing.T) {
	fake := &fakeProvider{}
	svc, _ := newTestService(t, fake)
	ctx := context.Background()

	for _, bad := range []string{"", "   ", "abc", "12a", "123/4", "1234567890123456789012345"} {
		_, err := svc.Circle(ctx, "tw", bad)
		var validation *ValidationError
		if !errors.As(err, &validation) || validation.Field != "circleId" {
			t.Fatalf("Circle accepted %q: %v", bad, err)
		}
	}
	if _, err := svc.Circle(ctx, "cn", "123"); err == nil {
		t.Fatal("Circle accepted invalid region")
	}
	if fake.circleHits != 0 {
		t.Fatalf("invalid input reached upstream %d times", fake.circleHits)
	}
	for i := 0; i < 2; i++ {
		if _, err := svc.Circle(ctx, " TW ", " 123456789012345678901234 "); err != nil {
			t.Fatal(err)
		}
	}
	if fake.circleHits != 1 {
		t.Fatalf("expected cache hit on repeat, upstream calls=%d", fake.circleHits)
	}
	if _, err := svc.Circle(ctx, "tw", "123456789012345678901235"); err != nil {
		t.Fatal(err)
	}
	if fake.circleHits != 2 {
		t.Fatalf("circleId must be part of the cache key, upstream calls=%d", fake.circleHits)
	}
}

func TestCircleSearchValidatesAndCaches(t *testing.T) {
	fake := &fakeProvider{}
	svc, _ := newTestService(t, fake)
	ctx := context.Background()

	for _, bad := range []string{"", "   ", ".", "..", " .. ", "a/b", "line\nbreak", "carriage\rreturn", strings.Repeat("x", 101)} {
		_, err := svc.CircleSearch(ctx, "tw", bad)
		var validation *ValidationError
		if !errors.As(err, &validation) || validation.Field != "name" {
			t.Fatalf("CircleSearch accepted %q: %v", bad, err)
		}
	}
	if _, err := svc.CircleSearch(ctx, "cn", "MyCircle"); err == nil {
		t.Fatal("CircleSearch accepted invalid region")
	}
	if fake.circleSearchHits != 0 {
		t.Fatalf("invalid input reached upstream %d times", fake.circleSearchHits)
	}
	if _, err := svc.CircleSearch(ctx, "tw", "  My Circle  "); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CircleSearch(ctx, "tw", "My Circle"); err != nil {
		t.Fatal(err)
	}
	if fake.circleSearchHits != 1 {
		t.Fatalf("trimmed name should share cache, upstream calls=%d", fake.circleSearchHits)
	}
	if len(fake.circleSearchNames) != 1 || fake.circleSearchNames[0] != "My Circle" {
		t.Fatalf("upstream received names %v", fake.circleSearchNames)
	}
	// The documented limit is 100 characters, not 100 bytes. A 100-rune CJK
	// circle name fits even though its UTF-8 encoding is 300 bytes; 101 runes
	// must still be rejected before reaching upstream.
	cjk100 := strings.Repeat("あ", 100)
	if _, err := svc.CircleSearch(ctx, "jp", "  "+cjk100+"  "); err != nil {
		t.Fatalf("100-character CJK circle name rejected: %v", err)
	}
	if fake.circleSearchHits != 2 || len(fake.circleSearchNames) != 2 || fake.circleSearchNames[1] != cjk100 {
		t.Fatalf("upstream received names %v (hits=%d)", fake.circleSearchNames, fake.circleSearchHits)
	}
	if _, err := svc.CircleSearch(ctx, "jp", strings.Repeat("あ", 101)); err == nil {
		t.Fatal("101-character CJK circle name accepted")
	}
	if fake.circleSearchHits != 2 || len(fake.circleSearchNames) != 2 {
		t.Fatalf("overlong name reached upstream: %v", fake.circleSearchNames)
	}
}

func TestNormalizeProfileRejectsDoubleHash(t *testing.T) {
	if _, _, err := normalizeProfile("tw", "##21111111111"); err == nil {
		t.Fatal("double # must be rejected")
	}
	r, id, err := normalizeProfile("tw", " #21111111111 ")
	if err != nil || r != "tw" || id != "21111111111" {
		t.Fatalf("normalizeProfile = %q %q %v", r, id, err)
	}
}

func TestRebindingPreservesMetadataOnTransientProfileFailure(t *testing.T) {
	fake := &fakeProvider{profileJSON: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111111","name":"Tomori"}}`)}
	svc, _ := newTestService(t, fake)
	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if binding.PlayerID != "player-1" || binding.DisplayName != "Tomori" {
		t.Fatalf("initial metadata missing: %+v", binding)
	}
	fake.err = errors.New("temporary upstream failure")
	updated, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if updated.PlayerID != "player-1" || updated.DisplayName != "Tomori" {
		t.Fatalf("transient profile failure wiped metadata: %+v", updated)
	}
}

func TestCreateDeckJobValidatesBeforeOwnerVerifier(t *testing.T) {
	fake := &fakeProvider{profileJSON: []byte(`{"playerProfile":{"id":"player-1","profileId":"21111111111","name":"Test"}}`)}
	verifierCalls := 0
	verifier := fixtureVerifierFunc(func(context.Context, model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		verifierCalls++
		return model.SaveOwnerGrant{}, ErrProofRequired
	})
	svc := newFixtureService(t, testConfig(t), fake, verifier)
	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		eventID, songID int64
		difficulty      string
		goal            json.RawMessage
		field           string
	}{
		{-1, 7, "expert", nil, "eventId"},
		{42, -1, "expert", nil, "songId"},
		{42, 7, strings.Repeat("x", 33), nil, "difficulty"},
		{42, 7, "expert", json.RawMessage(`[]`), "goal"},
		{42, 7, "expert", json.RawMessage(`null`), "goal"},
		{42, 7, "expert", json.RawMessage(`{`), "goal"},
	}
	for _, tc := range cases {
		_, err := svc.CreateDeckJob(ctx, binding.ID, tc.eventID, tc.songID, tc.difficulty, tc.goal)
		var validation *ValidationError
		if !errors.As(err, &validation) || validation.Field != tc.field {
			t.Fatalf("case %+v: err=%v, want %s validation error", tc, err, tc.field)
		}
	}
	if verifierCalls != 0 {
		t.Fatalf("malformed deck request reached owner verifier %d times", verifierCalls)
	}
	if _, err := svc.CreateDeckJob(ctx, 0, -1, -1, "bad", json.RawMessage(`[]`)); !errors.Is(err, ErrProofRequired) {
		t.Fatalf("invalid bindingID should still require proof, got %v", err)
	}
}

func TestWorkerHTTPErrorBoundsUntrustedFields(t *testing.T) {
	body := []byte(`{"error":{"code":"` + strings.Repeat("c", 500) +
		`","message":"` + strings.Repeat("错", 1000) + `"}}`)
	err := workerHTTPError(http.StatusBadRequest, body)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("got %v", err)
	}
	if len(upstreamErr.Code) > 64 || len(upstreamErr.Message) > 512 {
		t.Fatalf("unbounded worker error fields: code=%d message=%d", len(upstreamErr.Code), len(upstreamErr.Message))
	}
}

func TestParsePlayerRejectsTrailingData(t *testing.T) {
	raw := gzipRaw(t, []byte(`{"_player":{"_profileId":21111111111}} trailing`))
	if _, _, err := parsePlayer(raw); !errors.Is(err, ErrSaveFormat) {
		t.Fatalf("trailing data error=%v, want ErrSaveFormat", err)
	}
}

func gzipRaw(t *testing.T, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
