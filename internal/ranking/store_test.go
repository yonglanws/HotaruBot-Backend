package ranking

import (
	"context"
	"path/filepath"
	"testing"
)

func TestStoreMigratesIdempotently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ranking.db")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	event := Event{Region: "tw", EventID: 42, Name: "test", StartAt: 1_800_000_000,
		EndAt: 1_800_100_000, RankingEnabled: true, UpdatedAt: 1_800_000_000}
	if _, err := store.UpsertEvents(context.Background(), []Event{event}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	got, ok, err := reopened.Event(context.Background(), "tw", 42)
	if err != nil {
		t.Fatalf("event: %v", err)
	}
	if !ok || got.Name != "test" || got.EndAt != 1_800_100_000 {
		t.Fatalf("event did not survive reopen: %+v ok=%v", got, ok)
	}
}

func TestUpsertEventsAndListStatuses(t *testing.T) {
	store := openTestStore(t)
	const now = int64(1_800_000_000)
	events := []Event{
		{Region: "tw", EventID: 1, StartAt: now - 100, EndAt: now + 100, RankingEnabled: true},
		{Region: "tw", EventID: 2, StartAt: now + 100, EndAt: now + 200, RankingEnabled: true},
		{Region: "tw", EventID: 3, StartAt: now - 200, EndAt: now - 100, RankingEnabled: true},
		{Region: "tw", EventID: 4, StartAt: now - 100, EndAt: now + 100, RankingEnabled: false},
	}
	if _, err := store.UpsertEvents(context.Background(), events); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	ctx := context.Background()
	all, err := store.ListEvents(ctx, "tw", "all", now, 100)
	if err != nil || len(all) != 4 {
		t.Fatalf("all: %v %v", len(all), err)
	}
	ongoing, err := store.ListEvents(ctx, "tw", "ongoing", now, 100)
	if err != nil || len(ongoing) != 2 {
		t.Fatalf("ongoing: %v %v", len(ongoing), err)
	}
	upcoming, err := store.ListEvents(ctx, "tw", "upcoming", now, 100)
	if err != nil || len(upcoming) != 1 || upcoming[0].EventID != 2 {
		t.Fatalf("upcoming: %+v %v", upcoming, err)
	}
	ended, err := store.ListEvents(ctx, "tw", "ended", now, 100)
	if err != nil || len(ended) != 1 || ended[0].EventID != 3 {
		t.Fatalf("ended: %+v %v", ended, err)
	}
}

func TestInsertSamplesIsIdempotent(t *testing.T) {
	store := openTestStore(t)
	sample := Sample{Region: "tw", EventID: 42, Rank: 1, Score: 100,
		SampledAt: 1_800_000_000, Source: "gateway"}
	written, err := store.InsertSamples(context.Background(), []Sample{sample})
	if err != nil || written != 1 {
		t.Fatalf("first insert: %d %v", written, err)
	}
	written, err = store.InsertSamples(context.Background(), []Sample{sample})
	if err != nil || written != 0 {
		t.Fatalf("duplicate insert: %d %v", written, err)
	}
	if countSamples(t, store, "gateway") != 1 {
		t.Fatal("duplicate sample was stored")
	}
}

func TestLatestSamplesPicksNewest(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	samples := []Sample{
		{Region: "tw", EventID: 42, Rank: 1, Score: 100, SampledAt: 1_800_000_000, Source: "gateway"},
		{Region: "tw", EventID: 42, Rank: 1, Score: 120, SampledAt: 1_800_000_060, Source: "gateway"},
		{Region: "tw", EventID: 42, Rank: 10, Score: 50, SampledAt: 1_800_000_060, Source: "gateway"},
	}
	if _, err := store.InsertSamples(ctx, samples); err != nil {
		t.Fatal(err)
	}
	latest, err := store.LatestSamples(ctx, "tw", 42, []int{1, 10, 100})
	if err != nil {
		t.Fatal(err)
	}
	if latest[1].Score != 120 || latest[1].SampledAt != 1_800_000_060 {
		t.Fatalf("rank 1: %+v", latest[1])
	}
	if latest[10].Score != 50 {
		t.Fatalf("rank 10: %+v", latest[10])
	}
	if _, ok := latest[100]; ok {
		t.Fatal("rank 100 must stay missing")
	}
}

func TestSampleAtOrBefore(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if _, err := store.InsertSamples(ctx, []Sample{
		{Region: "tw", EventID: 42, Rank: 1, Score: 100, SampledAt: 1_800_000_000, Source: "gateway"},
		{Region: "tw", EventID: 42, Rank: 1, Score: 120, SampledAt: 1_800_000_060, Source: "gateway"},
	}); err != nil {
		t.Fatal(err)
	}
	sample, ok, err := store.SampleAtOrBefore(ctx, "tw", 42, 1, 1_800_000_030)
	if err != nil || !ok || sample.Score != 100 {
		t.Fatalf("got %+v ok=%v err=%v", sample, ok, err)
	}
	if _, ok, _ := store.SampleAtOrBefore(ctx, "tw", 42, 1, 1_799_999_999); ok {
		t.Fatal("expected no sample before the first one")
	}
}

func TestSetTiersReplacesTheLadder(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if tiers, err := store.Tiers(ctx, "tw"); err != nil || len(tiers) != 0 {
		t.Fatalf("fresh region should have no override: %v %v", tiers, err)
	}
	if err := store.SetTiers(ctx, "tw", []int{1, 100}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetTiers(ctx, "tw", []int{10, 20}); err != nil {
		t.Fatal(err)
	}
	tiers, err := store.Tiers(ctx, "tw")
	if err != nil || len(tiers) != 2 || tiers[0] != 10 || tiers[1] != 20 {
		t.Fatalf("tiers: %v %v", tiers, err)
	}
}

func TestActiveEventsIncludesManualState(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const now = int64(1_800_000_000)
	if err := store.SaveState(ctx, State{Region: "tw", EventID: 99, NextDueAt: now, IntervalSecond: 60}); err != nil {
		t.Fatal(err)
	}
	events, err := store.ActiveEvents(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].EventID != 99 || events[0].Source != "manual" {
		t.Fatalf("manual event: %+v", events)
	}
	if err := store.SaveState(ctx, State{Region: "tw", EventID: 99, NextDueAt: stopSamplingAt, IntervalSecond: 60}); err != nil {
		t.Fatal(err)
	}
	events, err = store.ActiveEvents(ctx, now)
	if err != nil || len(events) != 0 {
		t.Fatalf("stopped event must not be active: %+v %v", events, err)
	}
}

func TestHealthCounts(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const now = int64(1_800_000_000)
	mustUpsertEvent(t, store, Event{Region: "tw", EventID: 1, StartAt: now - 100,
		EndAt: now + 100, RankingEnabled: true})
	if err := store.SaveState(ctx, State{Region: "tw", EventID: 1,
		LastAttemptAt: now - 10, LastSuccessAt: now - 10, NextDueAt: now + 50, IntervalSecond: 60}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveState(ctx, State{Region: "tw", EventID: 2,
		LastAttemptAt: now - 10, ConsecutiveFailures: 3, NextDueAt: now + 50, IntervalSecond: 60}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveState(ctx, State{Region: "tw", EventID: 3,
		LastAttemptAt: now - 10, ConsecutiveFailures: 3, NextDueAt: stopSamplingAt, IntervalSecond: 60}); err != nil {
		t.Fatal(err)
	}
	// Disabled, ended and not-yet-started calendar rows must not contribute
	// health counts even when a leftover scheduler state row exists.
	for _, event := range []Event{
		{Region: "tw", EventID: 4, StartAt: now - 100, EndAt: now + 100, RankingEnabled: false},
		{Region: "tw", EventID: 5, StartAt: now - 300, EndAt: now - 100, RankingEnabled: true},
		{Region: "tw", EventID: 6, StartAt: now + 100, EndAt: now + 300, RankingEnabled: true},
	} {
		mustUpsertEvent(t, store, event)
		if err := store.SaveState(ctx, State{Region: event.Region, EventID: event.EventID,
			LastAttemptAt: now - 10, LastSuccessAt: now - 5, ConsecutiveFailures: 9,
			NextDueAt: now + 50, IntervalSecond: 60}); err != nil {
			t.Fatal(err)
		}
	}
	counts, err := store.HealthCounts(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Known != 4 || counts.Active != 1 {
		t.Fatalf("events: %+v", counts)
	}
	if counts.Sampling != 2 || counts.Stale != 1 || counts.Degraded != 1 {
		t.Fatalf("sampler: %+v", counts)
	}
	if counts.LastSuccessAt != now-10 || counts.MaxFailures != 3 || counts.TrackedEvents != 2 {
		t.Fatalf("aggregate: %+v", counts)
	}
}

func TestInMemoryStoreUsesOnePool(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = store.Close() }()
	if store.readDB != store.writeDB {
		t.Fatal("in-memory store must share one *sql.DB between reads and writes")
	}
	ctx := context.Background()
	if err := store.SaveState(ctx, State{Region: "tw", EventID: 1, NextDueAt: 10, IntervalSecond: 60}); err != nil {
		t.Fatal(err)
	}
	state, ok, err := store.State(ctx, "tw", 1)
	if err != nil || !ok || state.NextDueAt != 10 {
		t.Fatalf("read after write: %+v ok=%v err=%v", state, ok, err)
	}
}

func TestPrune(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if _, err := store.InsertSamples(ctx, []Sample{
		{Region: "tw", EventID: 42, Rank: 1, Score: 1, SampledAt: 100, Source: "gateway"},
		{Region: "tw", EventID: 42, Rank: 1, Score: 2, SampledAt: 200, Source: "gateway"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertPollLog(ctx, PollLog{Region: "tw", EventID: 42, PolledAt: 100,
		IntervalSecond: 60, Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertPollLog(ctx, PollLog{Region: "tw", EventID: 42, PolledAt: 200,
		IntervalSecond: 60, Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	deleted, err := store.PruneSamples(ctx, 150)
	if err != nil || deleted != 1 {
		t.Fatalf("prune samples: %d %v", deleted, err)
	}
	deleted, err = store.PrunePollLog(ctx, 150)
	if err != nil || deleted != 1 {
		t.Fatalf("prune poll log: %d %v", deleted, err)
	}
}

func TestSamplesAtOrBeforeBatch(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if _, err := store.InsertSamples(ctx, []Sample{
		{Region: "tw", EventID: 42, Rank: 1, Score: 100, SampledAt: 1000, Source: "gateway"},
		{Region: "tw", EventID: 42, Rank: 1, Score: 150, SampledAt: 2000, Source: "gateway"},
		{Region: "tw", EventID: 42, Rank: 10, Score: 50, SampledAt: 1500, Source: "gateway"},
		{Region: "tw", EventID: 42, Rank: 10, Score: 90, SampledAt: 5000, Source: "gateway"},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := store.SamplesAtOrBeforeBatch(ctx, "tw", 42, map[int]int64{
		1:  1500,
		10: 5000,
		99: 5000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].Score != 100 || got[10].Score != 90 {
		t.Fatalf("unexpected batch samples: %+v", got)
	}
}
