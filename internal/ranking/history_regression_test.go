package ranking

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestSamplerHistoryFailedPollsDoNotBridgeGap(t *testing.T) {
	st := openTestStore(t)
	ctx := t.Context()
	base := time.Unix(1_800_000_000, 0).UTC() // Aligned to a five-minute coverage bucket.
	now := base
	initial := rankingJSON(map[int]int64{1: 100, 10: 40})
	bad := []byte(`{"ranking":{}}`)
	provider := &fakeRankingProvider{responses: [][]byte{
		initial, initial, bad, bad, bad,
		[]byte(`{"ranking":[{"rank":10,"point":40},{"rank":1,"point":90.2}]}`),
	}}
	sampler := NewSampler(st, provider, SamplerConfig{Tiers: []int{1, 10, 100}, Heartbeat: 30 * time.Minute}, discardLogger())
	sampler.now = func() time.Time { return now }
	event := Event{Region: "tw", EventID: 42, StartAt: base.Unix(), EndAt: base.Add(12 * time.Hour).Unix(), RankingEnabled: true}
	mustUpsertEvent(t, st, event)

	// If either errors or sparse change-only samples were mistaken for successful
	// poll timestamps, the gap would disappear or start at the wrong time.
	for _, offset := range []time.Duration{0, 60, 120, 300, 480, 600} {
		now = base.Add(offset * time.Second)
		wantFailure := offset >= 120 && offset <= 480
		if err := sampler.SampleEvent(ctx, event); (err != nil) != wantFailure {
			t.Fatalf("poll at +%ds: error = %v, want failure = %t", offset, err, wantFailure)
		}
	}
	logs, err := st.PollLogs(ctx, "tw", 42, base.Unix(), now.Unix())
	if err != nil || len(logs) != 6 {
		t.Fatalf("poll logs: count = %d, err = %v, want 6 rows", len(logs), err)
	}
	for _, i := range []int{2, 3, 4} {
		if log := logs[i]; log.Result != "error" || log.ErrorCode != "parse" {
			t.Fatalf("malformed poll logged as %+v", log)
		}
	}
	latest, err := st.LatestSamples(ctx, "tw", 42, []int{1, 10})
	if err != nil {
		t.Fatal(err)
	}
	if latest[1].Anomaly != "rounded_point,score_drop" || latest[10].SampledAt != base.Unix() {
		t.Fatalf("score drop or unchanged tier incorrectly stored: %+v", latest)
	}
	state, found, err := st.State(ctx, "tw", 42)
	if err != nil || !found || state.ConsecutiveFailures != 0 || state.LastSuccessAt != now.Unix() {
		t.Fatalf("state did not recover after successful poll: %+v, found=%t, err=%v", state, found, err)
	}

	now = base.Add(900 * time.Second)
	key := t.Name()
	server := NewServer(st, Config{APIKey: key}, discardLogger())
	server.now = sampler.now
	getHistory := func(from, to int64) HistoryResponse {
		t.Helper()
		path := fmt.Sprintf("/v1/events/tw/42/history?ranks=100,10,1,10&step=raw&from=%d&to=%d", from, to)
		rec := request(t, server.Handler(), http.MethodGet, path, "", key)
		if rec.Code != http.StatusOK {
			t.Fatalf("history: HTTP %d: %s", rec.Code, rec.Body)
		}
		var body HistoryResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}

	body := getHistory(base.Unix(), now.Unix())
	wantGaps := []Gap{{From: base.Unix() + 60, To: base.Unix() + 600}}
	if !body.GapsAvailable || !reflect.DeepEqual(body.Gaps, wantGaps) || body.Coverage != 2.0/3.0 {
		t.Fatalf("coverage = %v, gaps = %+v, available = %t; want 2/3 and %+v", body.Coverage, body.Gaps, body.GapsAvailable, wantGaps)
	}
	wantSeries := []HistorySeries{
		{Rank: 1, Points: []HistoryPoint{{T: base.Unix(), Score: 100}, {T: base.Unix() + 600, Score: 90}}},
		{Rank: 10, Points: []HistoryPoint{{T: base.Unix(), Score: 40}}},
		{Rank: 100, Points: []HistoryPoint{}},
	}
	if !reflect.DeepEqual(body.Series, wantSeries) {
		t.Fatalf("history series = %+v, want canonical ranks and change-only samples %+v", body.Series, wantSeries)
	}

	from, to := base.Unix()+100, base.Unix()+500
	failed := getHistory(from, to)
	if !failed.GapsAvailable || failed.Coverage != 0 || !reflect.DeepEqual(failed.Gaps, []Gap{{From: from, To: to}}) {
		t.Fatalf("failed-polls-only window must report zero coverage and one full gap: %+v", failed)
	}
}
