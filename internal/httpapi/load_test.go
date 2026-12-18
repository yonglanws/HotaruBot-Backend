package httpapi

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/ranking"
	"hotarubot-backend/ournotes-cloud/internal/secret"
	"hotarubot-backend/ournotes-cloud/internal/service"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

// TestLocalCapacity is opt-in because the offered load runs for one minute.
// Every destination is started here on an ephemeral loopback port.
func TestLocalCapacity(t *testing.T) {
	if os.Getenv("HOTARUBOT_LOCAL_LOAD") != "1" {
		t.Skip("run bash scripts/loadtest.sh to measure local capacity")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	previous := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(previous) })

	ctx := t.Context()
	dir := t.TempDir()
	gatewayCalls, samplerCalls := new(atomic.Uint64), new(atomic.Uint64)
	gateway := localDependency(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(25 * time.Millisecond)
		switch {
		case strings.HasSuffix(r.URL.Path, "/ranking/1,10,100"):
			count := samplerCalls.Add(1)
			_, _ = fmt.Fprintf(w, `{"ranking":[{"rank":1,"point":%d},{"rank":10,"point":110},{"rank":100,"point":100}]}`, 200+count)
		case strings.Contains(r.URL.Path, "/profile/"):
			gatewayCalls.Add(1)
			id := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
			_, _ = fmt.Fprintf(w, `{"playerProfile":{"profileId":%q,"name":"Synthetic"}}`, id)
		default:
			http.NotFound(w, r)
		}
	})
	workerGate := atomic.Pointer[chan struct{}]{}
	worker := localDependency(t, func(w http.ResponseWriter, r *http.Request) {
		if gate := workerGate.Load(); gate != nil {
			select {
			case <-*gate:
			case <-r.Context().Done():
				return
			}
		}
		time.Sleep(120 * time.Millisecond)
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	})

	rankStore, err := ranking.Open(filepath.Join(dir, "ranking.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rankStore.Close() })
	now := time.Now().Unix()
	if _, err := rankStore.UpsertEvents(ctx, []ranking.Event{{Region: "tw", EventID: 42, Name: "Synthetic",
		StartAt: now - 7200, EndAt: now + 3600, RankingEnabled: true, UpdatedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if _, err := rankStore.InsertSamples(ctx, []ranking.Sample{{Region: "tw", EventID: 42, Rank: 1,
		Score: 180, SampledAt: now - 3601, Source: "manual"}, {Region: "tw", EventID: 42, Rank: 1,
		Score: 200, SampledAt: now, Source: "manual"}}); err != nil {
		t.Fatal(err)
	}
	rankingKey := newRequestID()
	rankAPI := httptest.NewServer(ranking.NewServer(rankStore, ranking.Config{APIKey: rankingKey}, logger).Handler())
	t.Cleanup(rankAPI.Close)
	sampler := ranking.NewSampler(rankStore, upstream.NewGateway(gateway.URL, newRequestID(), 3, 1, 0), ranking.SamplerConfig{
		DefaultInterval: 15 * time.Second, FastInterval: 15 * time.Second, FinalInterval: 15 * time.Second,
		MinInterval: 15 * time.Second, MaxInterval: 15 * time.Second, MaxRPS: 0.25, Workers: 1,
		Tiers: []int{1, 10, 100}, Heartbeat: time.Minute,
	}, logger)
	samplingCtx, stopSampling := context.WithCancel(ctx)
	samplingDone := make(chan struct{})
	go func() { defer close(samplingDone); sampler.Run(samplingCtx) }()
	t.Cleanup(func() { stopSampling(); <-samplingDone })

	st, err := store.Open(filepath.Join(dir, "cloud.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	box, err := secret.New("", filepath.Join(dir, "save.key"))
	if err != nil {
		t.Fatal(err)
	}
	const profileID, account = "20000000000", "synthetic"
	subject := model.SaveOwnerSubject{AppID: "capacity-fixture", Platform: testBot, Sender: "synthetic", Region: "tw", ProfileID: profileID}
	binding, err := st.UpsertBinding(ctx, model.Binding{Region: subject.Region, ProfileID: subject.ProfileID,
		Platform: subject.Platform, PlatformUserID: subject.Sender})
	if err != nil {
		t.Fatal(err)
	}
	blob, err := box.Encrypt([]byte(`{"_profileId":"synthetic"}`))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := model.SaveSnapshot{BindingID: binding.ID, Generation: binding.Generation,
		Grant: model.SaveOwnerGrant{Subject: subject, DownloadAccountID: account, ProofVersion: "fixture-1"}}
	if _, err := st.UpsertSaveImport(ctx, snapshot, 0, blob, model.InventorySummary{AccountID: account, SHA256: "synthetic", ImportedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{APIKey: newRequestID(), AdminKey: newRequestID(), UpstreamMode: "gateway", OpenPlatformClientID: subject.AppID,
		CacheTTLProfile: 10 * time.Minute, RankingBase: rankAPI.URL, RankingAPIKey: rankingKey,
		RankingCacheTTLLine: 10 * time.Second, RankingCacheTTLHistory: time.Minute,
		HaneokaWorkerURL: worker.URL, DeckQueueSize: 4, DeckMaxConcurrent: 1, DeckMaxPendingPerUser: 16}
	router := upstream.NewRouter(cfg.UpstreamMode, upstream.NewGateway(gateway.URL, newRequestID(), 4, 8, 1), nil)
	svc := service.NewWithSaveOwnerVerifier(cfg, st, cache.New(st), box, router, fixedSaveGrant(subject, account))
	t.Cleanup(svc.Close)
	cloud := httptest.NewServer(New(cfg, svc).Handler())
	t.Cleanup(cloud.Close)
	client := cloud.Client()
	client.Timeout = 4 * time.Second
	call := func(path, body, bearer string) (code int, retryAfter string, err error) {
		method := http.MethodGet
		if body != "" {
			method = http.MethodPost
		}
		req, err := http.NewRequestWithContext(ctx, method, cloud.URL+path, strings.NewReader(body))
		if err != nil {
			return 0, "", err
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		if path == "/v1/deck/jobs" {
			for name, values := range actorHeaders(subject.Platform, subject.Sender, subject.Region, "private") {
				req.Header[name] = values
			}
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		_, err = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, resp.Header.Get("Retry-After"), err
	}

	const hot = "/v1/profile/tw/20000000000"
	const line = "/v1/ranking/events/tw/42/line?ranks=1,10,100"
	const history = "/v1/ranking/events/tw/42/history?ranks=1&step=1h"
	const jobs = "/v1/deck/jobs"
	job := fmt.Sprintf(`{"bindingId":%d,"eventId":42,"songId":7,"difficulty":"expert","goal":{"kind":"power"}}`, binding.ID)
	for _, path := range []string{hot, line, history} {
		if code, _, err := call(path, "", cfg.APIKey); err != nil || code != http.StatusOK {
			t.Fatalf("warmup %s: HTTP %d (%v)", path, code, err)
		}
	}
	initial := svc.RuntimeStatus()
	gatewayWarm, samplerWarm := gatewayCalls.Load(), samplerCalls.Load()

	const total = 288 // 60 seconds at 2 × the 2.4-QPS upper peak estimate.
	const period = 5 * time.Second / 24
	type sample struct {
		elapsed time.Duration
		code    int
		failed  bool
		depth   int
	}
	results := make(chan sample, total)
	slots := make(chan struct{}, 8)
	started := time.Now()
	for i := range total {
		due := started.Add(time.Duration(i) * period)
		time.Sleep(time.Until(due))
		path, body, want := hot, "", http.StatusOK
		switch i % 5 {
		case 0:
			path = fmt.Sprintf("/v1/profile/tw/%d", 20_000_000_001+i)
		case 2:
			path = line
		case 3:
			path = history
		}
		if i%48 == 4 {
			path, body, want = jobs, job, http.StatusAccepted
		}
		select {
		case slots <- struct{}{}:
			go func() {
				code, _, err := call(path, body, cfg.APIKey)
				results <- sample{time.Since(due), code, err != nil || code != want, svc.RuntimeStatus().DeckQueueDepth}
				<-slots
			}()
		default:
			results <- sample{time.Since(due), 0, true, svc.RuntimeStatus().DeckQueueDepth}
		}
	}
	latencies := make([]time.Duration, 0, total)
	failures, limited, unserved, queueHigh := 0, 0, 0, 0
	for range total {
		result := <-results
		latencies = append(latencies, result.elapsed)
		queueHigh = max(queueHigh, result.depth)
		if result.failed {
			failures++
		}
		if result.code == http.StatusTooManyRequests {
			limited++
		}
		if result.code == 0 {
			unserved++
		}
	}
	wall := time.Since(started)
	settled := waitForDeck(t, svc, func(s service.Status) bool { return s.DeckQueueDepth == 0 && s.DeckActive == 0 })
	slices.Sort(latencies)
	percentile := func(p int) float64 {
		return float64(latencies[(p*len(latencies)+99)/100-1]) / float64(time.Millisecond)
	}
	hits := settled.Cache.MemoryHits - initial.Cache.MemoryHits + settled.Cache.StoreHits - initial.Cache.StoreHits
	misses := settled.Cache.Misses - initial.Cache.Misses
	pct := func(n int) float64 { return 100 * float64(n) / total }
	t.Logf("2x peak: offered=%d target_qps=4.8 elapsed=%.2fs actual_qps=%.2f p50=%.2fms p95=%.2fms p99=%.2fms errors=%d (%.2f%%) http_429=%d (%.2f%%) unserved=%d",
		total, wall.Seconds(), float64(total)/wall.Seconds(), percentile(50), percentile(95), percentile(99), failures, pct(failures), limited, pct(limited), unserved)
	t.Logf("2x peak: queue_peak=%d/%d final_depth=%d active=%d failed_jobs=%d completed_runs=%d hits=%d misses=%d hit_rate=%.2f%% cloud_gateway=%d sampler_gateway=%d",
		queueHigh, settled.DeckQueueCap, settled.DeckQueueDepth, settled.DeckActive, settled.DeckFailed, settled.DeckRuns, hits, misses,
		100*float64(hits)/float64(hits+misses), gatewayCalls.Load()-gatewayWarm, samplerCalls.Load()-samplerWarm)
	polls, err := rankStore.PollLogs(ctx, "tw", 42, started.Unix(), time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	var successfulPolls int
	for _, poll := range polls {
		if poll.Result == "ok" {
			successfulPolls++
		}
	}
	latest, err := rankStore.LatestSamples(ctx, "tw", 42, []int{1})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("2x peak: persisted_successful_polls=%d/%d latest_rank_1_score=%d", successfulPolls, len(polls), latest[1].Score)
	if failures != 0 || queueHigh >= settled.DeckQueueCap || settled.DeckFailed != 0 || settled.DeckRuns != 6 ||
		percentile(99) > 1500 || successfulPolls < 3 || successfulPolls != len(polls) || latest[1].Score <= 200 {
		t.Fatal("sustained peak workload did not meet latency, queue recovery or sampling gates")
	}

	// Park the active worker, fill exactly four queue slots, then verify that
	// deliberate overload rejects only deck submissions and drains on release.
	gate := make(chan struct{})
	workerGate.Store(&gate)
	burst429 := func() int {
		defer close(gate)
		if code, _, err := call(jobs, job, cfg.APIKey); err != nil || code != http.StatusAccepted {
			t.Fatalf("start blocked deck job: HTTP %d (%v)", code, err)
		}
		waitForDeck(t, svc, func(s service.Status) bool { return s.DeckActive == 1 })
		rejected := 0
		for i := range 8 {
			code, retry, err := call(jobs, job, cfg.APIKey)
			if err != nil || (i < cfg.DeckQueueSize && code != http.StatusAccepted) ||
				(i >= cfg.DeckQueueSize && (code != http.StatusTooManyRequests || retry != "5")) {
				t.Fatalf("burst submit %d: HTTP %d, retry-after %q (%v)", i, code, retry, err)
			}
			if code == http.StatusTooManyRequests {
				rejected++
			}
		}
		if code, _, err := call(hot, "", cfg.APIKey); err != nil || code != http.StatusOK {
			t.Fatalf("cache-hit query during full deck queue: HTTP %d (%v)", code, err)
		}
		if depth := svc.RuntimeStatus().DeckQueueDepth; depth != cfg.DeckQueueSize {
			t.Fatalf("burst queue depth %d, want %d", depth, cfg.DeckQueueSize)
		}
		return rejected
	}()
	recovered := waitForDeck(t, svc, func(s service.Status) bool { return s.DeckQueueDepth == 0 && s.DeckActive == 0 })
	t.Logf("deck overload: peak_depth=%d/%d http_429=%d/9 cache_hit_http=200 final_depth=%d active=%d completed_runs=%d failed_jobs=%d",
		cfg.DeckQueueSize, cfg.DeckQueueSize, burst429, recovered.DeckQueueDepth, recovered.DeckActive,
		recovered.DeckRuns-settled.DeckRuns, recovered.DeckFailed-settled.DeckFailed)
	if recovered.DeckFailed-settled.DeckFailed != uint64(burst429) || recovered.DeckRuns-settled.DeckRuns != 5 {
		t.Fatal("overload counters did not match rejected and completed jobs")
	}
}

func localDependency(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func waitForDeck(t *testing.T, svc *service.Service, done func(service.Status) bool) service.Status {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		status := svc.RuntimeStatus()
		if done(status) {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("deck queue did not settle: depth=%d active=%d", status.DeckQueueDepth, status.DeckActive)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
