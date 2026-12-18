package ranking

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testServer(t *testing.T, store *Store, clock *fixedClock) *Server {
	t.Helper()
	server := NewServer(store, Config{
		APIKey:         "api-key",
		AdminKey:       "admin-key",
		SampleInterval: 60 * time.Second,
	}, discardLogger())
	server.now = clock.Now
	server.started = clock.Now()
	return server
}

func request(t *testing.T, handler http.Handler, method, path, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}

func TestAuth(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	handler := testServer(t, store, clock).Handler()

	if rec := request(t, handler, http.MethodGet, "/v1/health", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing key: %d", rec.Code)
	}
	if rec := request(t, handler, http.MethodGet, "/v1/health", "", "wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong key: %d", rec.Code)
	}
	if rec := request(t, handler, http.MethodGet, "/v1/health", "", "api-key"); rec.Code != http.StatusOK {
		t.Fatalf("api key: %d", rec.Code)
	}
	if rec := request(t, handler, http.MethodPost, "/v1/admin/events/import",
		`{"region":"tw","events":[]}`, "api-key"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("api key on admin route: %d", rec.Code)
	}
	if rec := request(t, handler, http.MethodPost, "/v1/admin/events/import",
		`{"region":"tw","events":[]}`, "admin-key"); rec.Code != http.StatusBadRequest {
		t.Fatalf("admin key: %d", rec.Code)
	}

	disabled := NewServer(store, Config{APIKey: "api-key"}, discardLogger()).Handler()
	if rec := request(t, disabled, http.MethodPost, "/v1/admin/events/import",
		`{"region":"tw","events":[]}`, "anything"); rec.Code != http.StatusForbidden {
		t.Fatalf("disabled admin: %d", rec.Code)
	}
}

func TestLineMissingDoesNotBorrowNeighbour(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	ctx := context.Background()
	if _, err := store.InsertSamples(ctx, []Sample{
		{Region: "tw", EventID: 42, Rank: 1, Score: 100, SampledAt: clock.Unix(), Source: "gateway"},
		{Region: "tw", EventID: 42, Rank: 10, Score: 50, SampledAt: clock.Unix(), Source: "gateway"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveState(ctx, State{Region: "tw", EventID: 42,
		LastAttemptAt: clock.Unix(), LastSuccessAt: clock.Unix(),
		NextDueAt: clock.Unix() + 60, IntervalSecond: 60}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(10 * time.Second)
	rec := request(t, testServer(t, store, clock).Handler(), http.MethodGet,
		"/v1/events/tw/42/line?ranks=1,10,100", "", "api-key")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var response LineResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.WindowKnown || response.Stale {
		t.Fatalf("window/stale: %+v", response)
	}
	if len(response.Tiers) != 3 {
		t.Fatalf("tiers: %+v", response.Tiers)
	}
	if response.Tiers[2].Rank != 100 || !response.Tiers[2].Missing || response.Tiers[2].Score != nil {
		t.Fatalf("missing tier borrowed a neighbour: %+v", response.Tiers[2])
	}
	if response.Tiers[0].Score == nil || *response.Tiers[0].Score != 100 {
		t.Fatalf("rank 1: %+v", response.Tiers[0])
	}
}

func TestLineDeltaAndSpeed(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	ctx := context.Background()
	base := clock.Unix()
	if _, err := store.InsertSamples(ctx, []Sample{
		{Region: "tw", EventID: 42, Rank: 1, Score: 100, SampledAt: base, Source: "gateway"},
		{Region: "tw", EventID: 42, Rank: 1, Score: 150, SampledAt: base + 3600, Source: "gateway"},
	}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(3610 * time.Second)
	rec := request(t, testServer(t, store, clock).Handler(), http.MethodGet,
		"/v1/events/tw/42/line?ranks=1", "", "api-key")
	var response LineResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	tier := response.Tiers[0]
	if tier.Score == nil || *tier.Score != 150 {
		t.Fatalf("score: %+v", tier)
	}
	if tier.PrevScore == nil || *tier.PrevScore != 100 {
		t.Fatalf("prev: %+v", tier)
	}
	if tier.Delta == nil || *tier.Delta != 50 {
		t.Fatalf("delta: %+v", tier)
	}
	if tier.SpeedPerHour == nil || *tier.SpeedPerHour != 50 {
		t.Fatalf("speed: %+v", tier)
	}
	if response.SampledAt != base+3600 {
		t.Fatalf("sampledAt: %d", response.SampledAt)
	}
}

func TestLineStale(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	ctx := context.Background()
	if _, err := store.InsertSamples(ctx, []Sample{
		{Region: "tw", EventID: 42, Rank: 1, Score: 100, SampledAt: clock.Unix(), Source: "gateway"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveState(ctx, State{Region: "tw", EventID: 42,
		LastAttemptAt: clock.Unix(), LastSuccessAt: clock.Unix(),
		NextDueAt: clock.Unix() + 60, IntervalSecond: 60}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(1000 * time.Second)
	rec := request(t, testServer(t, store, clock).Handler(), http.MethodGet,
		"/v1/events/tw/42/line?ranks=1", "", "api-key")
	var response LineResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.Stale || response.StaleSeconds != 1000 {
		t.Fatalf("stale: %+v", response)
	}
}

func TestHistoryGapsFromPollLog(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	ctx := context.Background()
	base := clock.Unix()
	for _, at := range []int64{base, base + 60, base + 660} {
		if err := store.InsertPollLog(ctx, PollLog{Region: "tw", EventID: 42,
			PolledAt: at, IntervalSecond: 60, Result: "ok"}); err != nil {
			t.Fatal(err)
		}
	}
	clock.Advance(700 * time.Second)
	path := "/v1/events/tw/42/history?ranks=1&step=raw&from=" +
		strconv.FormatInt(base, 10) + "&to=" + strconv.FormatInt(base+660, 10)
	rec := request(t, testServer(t, store, clock).Handler(), http.MethodGet, path, "", "api-key")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var response HistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.GapsAvailable {
		t.Fatal("gaps must be available when the poll log has rows")
	}
	if len(response.Gaps) != 1 || response.Gaps[0].From != base+60 || response.Gaps[0].To != base+660 {
		t.Fatalf("gaps: %+v", response.Gaps)
	}
	if response.Coverage < 0.66 || response.Coverage > 0.67 {
		t.Fatalf("coverage: %v", response.Coverage)
	}
	if response.GapsTruncated {
		t.Fatal("normal gap list must not be marked truncated")
	}
}

func TestPollLogStatsAndStream(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	base := int64(1_800_000_000)
	for _, entry := range []PollLog{
		{Region: "tw", EventID: 42, PolledAt: base, IntervalSecond: 60, Result: "ok"},
		{Region: "tw", EventID: 42, PolledAt: base + 30, IntervalSecond: 60, Result: "error", ErrorCode: "parse"},
		{Region: "tw", EventID: 42, PolledAt: base + 60, IntervalSecond: 60, Result: "ok"},
		{Region: "tw", EventID: 42, PolledAt: base + 90, IntervalSecond: 60, Result: "error", ErrorCode: "timeout"},
		{Region: "tw", EventID: 42, PolledAt: base + 300, IntervalSecond: 60, Result: "ok"},
	} {
		if err := store.InsertPollLog(ctx, entry); err != nil {
			t.Fatal(err)
		}
	}
	total, buckets, err := store.PollLogStats(ctx, "tw", 42, base, base+300)
	if err != nil || total != 5 || buckets != 2 {
		t.Fatalf("poll stats total=%d buckets=%d err=%v", total, buckets, err)
	}
	var streamed []PollLog
	if err := store.StreamSuccessfulPolls(ctx, "tw", 42, base, base+300, func(entry PollLog) {
		streamed = append(streamed, entry)
	}); err != nil {
		t.Fatal(err)
	}
	if len(streamed) != 3 || streamed[0].PolledAt != base ||
		streamed[1].PolledAt != base+60 || streamed[2].PolledAt != base+300 {
		t.Fatalf("streamed=%+v", streamed)
	}
	for _, entry := range streamed {
		if entry.Result != "ok" || entry.Region != "tw" || entry.EventID != 42 {
			t.Fatalf("unexpected streamed row: %+v", entry)
		}
	}
	if coverage := historyCoverage(buckets, base, base+600); coverage != 1 {
		t.Fatalf("coverage=%v, want 1", coverage)
	}
}

func TestGapCollectorCapsAndFlagsTruncation(t *testing.T) {
	collector := gapCollector{}
	base := int64(1_800_000_000)
	count := maxHistoryGaps + 3
	for i := 0; i < count; i++ {
		collector.add(PollLog{Region: "tw", EventID: 42,
			PolledAt: base + int64(i)*300, IntervalSecond: 60, Result: "ok"})
	}
	if collector.seen != count || len(collector.gaps) != maxHistoryGaps || !collector.truncated {
		t.Fatalf("seen=%d gaps=%d truncated=%v", collector.seen, len(collector.gaps), collector.truncated)
	}
	last := collector.gaps[len(collector.gaps)-1]
	if last.From != base+int64(maxHistoryGaps-1)*300 || last.To != base+int64(maxHistoryGaps)*300 {
		t.Fatalf("last gap=%+v", last)
	}
}

func TestHistoryCapsGapList(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	ctx := context.Background()
	base := clock.Unix()
	count := maxHistoryGaps + 3
	tx, err := store.writeDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO ranking_poll_log
	  (region, event_id, polled_at, interval_seconds, result) VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < count; i++ {
		if _, err := stmt.ExecContext(ctx, "tw", 42, base+int64(i)*300, 60, "ok"); err != nil {
			_ = stmt.Close()
			t.Fatal(err)
		}
	}
	if err := stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	to := base + int64(count-1)*300
	clock.Advance(time.Duration(to-base+300) * time.Second)
	path := "/v1/events/tw/42/history?ranks=1&step=raw&from=" +
		strconv.FormatInt(base, 10) + "&to=" + strconv.FormatInt(to, 10)
	rec := request(t, testServer(t, store, clock).Handler(), http.MethodGet, path, "", "api-key")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var response HistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.GapsAvailable || !response.GapsTruncated || len(response.Gaps) != maxHistoryGaps {
		t.Fatalf("available=%v truncated=%v gaps=%d",
			response.GapsAvailable, response.GapsTruncated, len(response.Gaps))
	}
	if response.Coverage != 1 {
		t.Fatalf("coverage=%v, want 1", response.Coverage)
	}
	if response.Gaps[0].From != base || response.Gaps[0].To != base+300 {
		t.Fatalf("first gap=%+v", response.Gaps[0])
	}
}

func TestHistoryWithoutPollLogMarksGapsUnavailable(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	rec := request(t, testServer(t, store, clock).Handler(), http.MethodGet,
		"/v1/events/tw/42/history?ranks=1&step=raw", "", "api-key")
	var response HistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.GapsAvailable {
		t.Fatal("gaps must be unavailable without a poll log")
	}
	if response.Gaps == nil || len(response.Gaps) != 0 {
		t.Fatalf("gaps: %+v", response.Gaps)
	}
}

func TestHistoryBuckets(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	ctx := context.Background()
	base := clock.Unix() // 1_800_000_000 is hour aligned
	if _, err := store.InsertSamples(ctx, []Sample{
		{Region: "tw", EventID: 42, Rank: 1, Score: 100, SampledAt: base, Source: "gateway"},
		{Region: "tw", EventID: 42, Rank: 1, Score: 110, SampledAt: base + 60, Source: "gateway"},
		{Region: "tw", EventID: 42, Rank: 1, Score: 130, SampledAt: base + 3600, Source: "gateway"},
	}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(3700 * time.Second)
	path := "/v1/events/tw/42/history?ranks=1&step=1h&from=" +
		strconv.FormatInt(base, 10) + "&to=" + strconv.FormatInt(base+3600, 10)
	rec := request(t, testServer(t, store, clock).Handler(), http.MethodGet, path, "", "api-key")
	var response HistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	points := response.Series[0].Points
	if len(points) != 2 {
		t.Fatalf("points: %+v", points)
	}
	if points[0].T != base || points[0].Score != 110 {
		t.Fatalf("first bucket must keep the last score: %+v", points[0])
	}
	if points[1].T != base+3600 || points[1].Score != 130 {
		t.Fatalf("second bucket: %+v", points[1])
	}
}

func TestEventsStatusFilter(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	now := clock.Unix()
	mustUpsertEvent(t, store, Event{Region: "tw", EventID: 1, Name: "ongoing",
		StartAt: now - 100, EndAt: now + 100, RankingEnabled: true})
	mustUpsertEvent(t, store, Event{Region: "tw", EventID: 2, Name: "ended",
		StartAt: now - 200, EndAt: now - 100, RankingEnabled: true})
	handler := testServer(t, store, clock).Handler()
	rec := request(t, handler, http.MethodGet, "/v1/events/tw?status=ongoing", "", "api-key")
	var response struct {
		Region string  `json:"region"`
		Events []Event `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Events) != 1 || response.Events[0].EventID != 1 {
		t.Fatalf("events: %+v", response.Events)
	}
	if rec := request(t, handler, http.MethodGet, "/v1/events/tw?status=bogus", "", "api-key"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad status: %d", rec.Code)
	}
	if rec := request(t, handler, http.MethodGet, "/v1/events/cn", "", "api-key"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad region: %d", rec.Code)
	}
}

func TestHealth(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	rec := request(t, testServer(t, store, clock).Handler(), http.MethodGet, "/v1/health", "", "api-key")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var response struct {
		Status   string `json:"status"`
		Version  string `json:"version"`
		Database string `json:"database"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Status != "ok" || response.Database != "ok" || response.Version != Version {
		t.Fatalf("health: %+v", response)
	}
	ready := request(t, testServer(t, store, clock).Handler(), http.MethodGet, "/readyz", "", "")
	if ready.Code != http.StatusOK || !strings.Contains(ready.Body.String(), `"ready"`) {
		t.Fatalf("readyz: %d %s", ready.Code, ready.Body.String())
	}
}

func TestAdminImportEvents(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	handler := testServer(t, store, clock).Handler()
	body := `{"region":"tw","source":"plugin-masterdata","events":[
		{"eventId":42,"name":"x","eventType":1,"startAt":1790000000,"endAt":1790600000,
		 "displayEndAt":1790800000,"rankingEnabled":true}]}`
	rec := request(t, handler, http.MethodPost, "/v1/admin/events/import", body, "admin-key")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	event, ok, err := store.Event(context.Background(), "tw", 42)
	if err != nil || !ok || event.EndAt != 1790600000 {
		t.Fatalf("event: %+v ok=%v err=%v", event, ok, err)
	}
	bad := `{"region":"tw","events":[{"eventId":1,"startAt":100,"endAt":100}]}`
	if rec := request(t, handler, http.MethodPost, "/v1/admin/events/import", bad, "admin-key"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad window: %d", rec.Code)
	}
	badRegion := `{"region":"cn","events":[]}`
	if rec := request(t, handler, http.MethodPost, "/v1/admin/events/import", badRegion, "admin-key"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad region: %d", rec.Code)
	}
	trailing := `{"region":"tw","events":[{"eventId":43,"startAt":1790000000,"endAt":1790600000}]}{}`
	if rec := request(t, handler, http.MethodPost, "/v1/admin/events/import", trailing, "admin-key"); rec.Code != http.StatusBadRequest {
		t.Fatalf("trailing JSON: %d", rec.Code)
	}
}

func TestAdminTiers(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	handler := testServer(t, store, clock).Handler()
	rec := request(t, handler, http.MethodPut, "/v1/admin/tiers/tw",
		`{"ranks":[100,1,1]}`, "admin-key")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	tiers, err := store.Tiers(context.Background(), "tw")
	if err != nil || len(tiers) != 2 || tiers[0] != 1 || tiers[1] != 100 {
		t.Fatalf("tiers: %v %v", tiers, err)
	}
	if rec := request(t, handler, http.MethodPut, "/v1/admin/tiers/tw", `{"ranks":[]}`, "admin-key"); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty tiers: %d", rec.Code)
	}
}

func TestAdminSampling(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	handler := testServer(t, store, clock).Handler()
	ctx := context.Background()
	rec := request(t, handler, http.MethodPost, "/v1/admin/sampling/tw/99",
		`{"action":"start","intervalSeconds":60}`, "admin-key")
	if rec.Code != http.StatusOK {
		t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
	}
	events, err := store.ActiveEvents(ctx, clock.Unix())
	if err != nil || len(events) != 1 || events[0].EventID != 99 {
		t.Fatalf("active after start: %+v %v", events, err)
	}
	if rec := request(t, handler, http.MethodPost, "/v1/admin/sampling/tw/99",
		`{"action":"stop"}`, "admin-key"); rec.Code != http.StatusOK {
		t.Fatalf("stop: %d", rec.Code)
	}
	events, err = store.ActiveEvents(ctx, clock.Unix())
	if err != nil || len(events) != 0 {
		t.Fatalf("active after stop: %+v %v", events, err)
	}
	if rec := request(t, handler, http.MethodPost, "/v1/admin/sampling/tw/99",
		`{"action":"nope"}`, "admin-key"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad action: %d", rec.Code)
	}
	for _, interval := range []string{"-1", "86401"} {
		if rec := request(t, handler, http.MethodPost, "/v1/admin/sampling/tw/99",
			`{"action":"start","intervalSeconds":`+interval+`}`, "admin-key"); rec.Code != http.StatusBadRequest {
			t.Fatalf("interval %s: status %d", interval, rec.Code)
		}
	}
	if rec := request(t, handler, http.MethodPost, "/v1/admin/sampling/tw/99",
		`{"action":"start","intervalSeconds":0}`, "admin-key"); rec.Code != http.StatusOK {
		t.Fatalf("zero interval should keep current: %d %s", rec.Code, rec.Body.String())
	}
	state, found, err := store.State(ctx, "tw", 99)
	if err != nil || !found || state.IntervalSecond != 60 {
		t.Fatalf("state after zero interval: %+v found=%v err=%v", state, found, err)
	}
}

func TestLineSpeedAndDeltaDoNotOverflow(t *testing.T) {
	delta, speed, hasSpeed, ok := lineDeltaAndSpeed(500, 400, 60)
	if !ok || !hasSpeed || delta != 100 || speed != 6000 {
		t.Fatalf("normal delta=%d speed=%d hasSpeed=%v ok=%v", delta, speed, hasSpeed, ok)
	}
	if _, _, _, ok := lineDeltaAndSpeed(math.MinInt64, 1, 60); ok {
		t.Fatal("overflowing delta was accepted")
	}
	speed, ok = speedPerHour(math.MaxInt64, 7200)
	if !ok || speed != math.MaxInt64/2 {
		t.Fatalf("large speed=%d ok=%v", speed, ok)
	}
}

func TestRanksLimitInQuery(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	parts := make([]string, 0, MaxRanks+1)
	for i := 1; i <= MaxRanks+1; i++ {
		parts = append(parts, strconv.Itoa(i))
	}
	path := "/v1/events/tw/42/line?ranks=" + strings.Join(parts, ",")
	rec := request(t, testServer(t, store, clock).Handler(), http.MethodGet, path, "", "api-key")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestHandlerRecoversFromPanic(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	srv := testServer(t, store, clock)
	srv.mux.HandleFunc("GET /v1/panic-test", func(http.ResponseWriter, *http.Request) {
		panic("boom")
	})
	rec := request(t, srv.Handler(), http.MethodGet, "/v1/panic-test", "", "api-key")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on panic, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"internal"`) {
		t.Fatalf("expected structured internal JSON error, got %s", rec.Body.String())
	}
}

func TestHistoryPointLimitCapsTotalPoints(t *testing.T) {
	if got := historyPointLimit(1); got != 5000 {
		t.Fatalf("single rank limit = %d", got)
	}
	if got := historyPointLimit(3); got != 5000 {
		t.Fatalf("three rank limit = %d", got)
	}
	if got := historyPointLimit(100); got != 200 {
		t.Fatalf("100 rank limit = %d, want 200 (<= 20000 total)", got)
	}
}

func TestBucketedHistoryIsAlsoDownsampled(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	const buckets = 201
	const ranks = 100
	base := clock.Unix()
	samples := make([]Sample, 0, buckets*ranks)
	for rank := 1; rank <= ranks; rank++ {
		for i := 0; i < buckets; i++ {
			samples = append(samples, Sample{
				Region: "tw", EventID: 42, Rank: rank,
				Score: int64(rank*1000 + i), SampledAt: base + int64(i*300), Source: "gateway",
			})
		}
	}
	if _, err := store.InsertSamples(context.Background(), samples); err != nil {
		t.Fatal(err)
	}
	rankList := make([]string, ranks)
	for i := range rankList {
		rankList[i] = strconv.Itoa(i + 1)
	}
	path := "/v1/events/tw/42/history?ranks=" + strings.Join(rankList, ",") +
		"&step=5m&from=" + strconv.FormatInt(base, 10) + "&to=" + strconv.FormatInt(base+int64(buckets*300), 10)
	rec := request(t, testServer(t, store, clock).Handler(), http.MethodGet, path, "", "api-key")
	if rec.Code != http.StatusOK {
		t.Fatalf("history status %d: %s", rec.Code, rec.Body.String())
	}
	var response HistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.Downsampled {
		t.Fatal("bucketed history over the total point cap was not downsampled")
	}
	total := 0
	for _, series := range response.Series {
		if len(series.Points) > 200 {
			t.Fatalf("rank %d has %d points, want <= 200", series.Rank, len(series.Points))
		}
		if len(series.Points) == 0 || series.Points[len(series.Points)-1].T != base+int64(buckets-1)*300 {
			t.Fatalf("rank %d does not retain the newest bucket: %+v", series.Rank, series.Points)
		}
		if series.Points[len(series.Points)-1].Score != int64(series.Rank*1000+buckets-1) {
			t.Fatalf("rank %d newest score = %d", series.Rank, series.Points[len(series.Points)-1].Score)
		}
		total += len(series.Points)
	}
	if total == 0 || total > maxHistoryPoints {
		t.Fatalf("total history points = %d, want within (0, %d]", total, maxHistoryPoints)
	}
}

func TestHistoryStreamMatchesLegacyDownsample(t *testing.T) {
	base := int64(1_800_000_000)
	for _, width := range []int64{0, 300, 3600, 86400} {
		for _, count := range []int{0, 1, 5, 199, 200, 201, 401, 1001} {
			for _, limit := range []int{1, 3, 200, 5000} {
				samples := make([]Sample, 0, count)
				for i := 0; i < count; i++ {
					samples = append(samples, Sample{
						Region: "tw", EventID: 42, Rank: 1,
						Score: int64(i*2 + 1), SampledAt: base + int64(i)*60,
					})
				}
				var legacy []HistoryPoint
				if width <= 0 {
					for _, sample := range samples {
						legacy = append(legacy, HistoryPoint{T: sample.SampledAt, Score: sample.Score})
					}
				} else {
					legacy = bucketize(samples, width)[1]
				}
				expected, expectedDownsampled := downsample(legacy, limit)
				if expected == nil {
					expected = []HistoryPoint{}
				}
				stride := 1
				if len(legacy) > limit {
					stride = (len(legacy) + limit - 1) / limit
				}
				stream := &historyStream{stride: stride, limit: limit}
				for _, sample := range samples {
					stream.add(sample, width)
				}
				got := stream.finish()
				if got == nil {
					got = []HistoryPoint{}
				}
				if !reflect.DeepEqual(got, expected) || stream.downsampled != expectedDownsampled {
					t.Fatalf("width=%d count=%d limit=%d: got=%v ds=%t want=%v ds=%t",
						width, count, limit, got, stream.downsampled, expected, expectedDownsampled)
				}
			}
		}
	}
}

func TestHistoryRawDownsamplesManyRanksAndKeepsNewest(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	ctx := context.Background()
	base := clock.Unix()
	const ranks = 100 // historyPointLimit(100) = 200
	samples := make([]Sample, 0, 201)
	for i := 0; i < 201; i++ {
		samples = append(samples, Sample{
			Region: "tw", EventID: 42, Rank: 1, Score: int64(1000 + i),
			SampledAt: base + int64(i), Source: "gateway",
		})
	}
	if _, err := store.InsertSamples(ctx, samples); err != nil {
		t.Fatal(err)
	}
	rankList := make([]string, ranks)
	for i := range rankList {
		rankList[i] = strconv.Itoa(i + 1)
	}
	path := "/v1/events/tw/42/history?ranks=" + strings.Join(rankList, ",") +
		"&step=raw&from=" + strconv.FormatInt(base, 10) + "&to=" + strconv.FormatInt(base+200, 10)
	rec := request(t, testServer(t, store, clock).Handler(), http.MethodGet, path, "", "api-key")
	if rec.Code != http.StatusOK {
		t.Fatalf("history status %d: %s", rec.Code, rec.Body.String())
	}
	var response HistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.Downsampled {
		t.Fatal("raw history over the per-rank cap was not marked downsampled")
	}
	if len(response.Series) != ranks {
		t.Fatalf("series = %d, want %d", len(response.Series), ranks)
	}
	points := response.Series[0].Points
	if len(points) != 101 {
		t.Fatalf("points = %d, want 101 (stride 2 over 201 samples)", len(points))
	}
	if points[0].T != base || points[0].Score != 1000 {
		t.Fatalf("first point = %+v", points[0])
	}
	if points[len(points)-1].T != base+200 || points[len(points)-1].Score != 1200 {
		t.Fatalf("newest point = %+v", points[len(points)-1])
	}
	for i := 1; i < len(points)-1; i++ {
		if points[i].T != base+int64(i*2) {
			t.Fatalf("point %d = %+v, want stride 2", i, points[i])
		}
	}
}

func TestHistoryRejectsUnboundedWindow(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	path := "/v1/events/tw/42/history?ranks=1&step=raw&from=1&to=9223372036854775807"
	rec := request(t, testServer(t, store, clock).Handler(), http.MethodGet, path, "", "api-key")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unbounded window status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

func TestDatabaseFailuresReturn503(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	handler := testServer(t, store, clock).Handler()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/events/tw", "/v1/health"} {
		rec := request(t, handler, http.MethodGet, path, "", "api-key")
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"database_unavailable"`) {
			t.Fatalf("%s with closed database: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	rec := httptest.NewRecorder()
	writeServerError(rec, httptest.NewRequest(http.MethodGet, "/v1/events/tw", nil), errors.New("unexpected scan bug"))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"internal"`) {
		t.Fatalf("non-database error = %d %s", rec.Code, rec.Body.String())
	}
}

func TestWriteHistoryStoreErrorMapsDeadlineToGatewayTimeout(t *testing.T) {
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/events/tw/42/history", nil)
	writeHistoryStoreError(recorder, req, context.DeadlineExceeded)
	if recorder.Code != http.StatusGatewayTimeout || !strings.Contains(recorder.Body.String(), `"timeout"`) {
		t.Fatalf("deadline response: HTTP %d %s", recorder.Code, recorder.Body.String())
	}

	recorder = httptest.NewRecorder()
	writeHistoryStoreError(recorder, req, errors.New("database is closed"))
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "database_unavailable") {
		t.Fatalf("closed database response: HTTP %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestWriteServerErrorMapsDeadlineAndDatabaseFailures(t *testing.T) {
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/events/tw", nil)
	writeServerError(recorder, req, context.DeadlineExceeded)
	if recorder.Code != http.StatusGatewayTimeout || !strings.Contains(recorder.Body.String(), `"timeout"`) {
		t.Fatalf("deadline response: HTTP %d %s", recorder.Code, recorder.Body.String())
	}

	recorder = httptest.NewRecorder()
	writeServerError(recorder, req, errors.New("database is closed"))
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "database_unavailable") {
		t.Fatalf("database response: HTTP %d %s", recorder.Code, recorder.Body.String())
	}
}
