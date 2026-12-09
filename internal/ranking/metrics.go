package ranking

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// Emit only this fixed set, not arbitrary values from the calendar or provider.
var metricRegions = [...]string{"en", "jp", "kr", "tw"}

const pollGapPeriods = 3

type metricResults struct {
	ok, failed atomic.Uint64
}

func (r *metricResults) record(ok bool) {
	if ok {
		r.ok.Add(1)
	} else {
		r.failed.Add(1)
	}
}

type regionCounters struct {
	polls, upstream           metricResults
	changes, heartbeats, gaps atomic.Uint64
}

type samplerMetrics [len(metricRegions)]regionCounters

func metricRegionIndex(region string) int {
	for i, allowed := range metricRegions {
		if region == allowed {
			return i
		}
	}
	return -1
}

func (m *samplerMetrics) forRegion(region string) *regionCounters {
	if m != nil {
		if i := metricRegionIndex(region); i >= 0 {
			return &m[i]
		}
	}
	return nil
}

// NewMetricsHandler serves only GET /metrics on a separate private listener.
// EnableMetrics must be set on a running sampler to collect counters. A nil
// sampler represents history-only operation (no lag alerts).
func NewMetricsHandler(store *Store, sampler *Sampler) http.Handler {
	return newMetricsHandler(store, sampler, time.Now)
}

func newMetricsHandler(store *Store, sampler *Sampler, now func() time.Time) http.Handler {
	h := metricsHandler{store: store, sampler: sampler, now: now, startedAt: now().Unix()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", h.serve)
	return mux
}

type metricsHandler struct {
	store     *Store
	sampler   *Sampler
	now       func() time.Time
	startedAt int64
}

type samplerLag struct {
	seconds int64
	periods float64
	gaps    int64
}

func (h metricsHandler) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	var size int64
	err := h.store.readDB.QueryRowContext(ctx,
		`SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()`).Scan(&size)
	if err != nil {
		http.Error(w, "ranking metrics unavailable", http.StatusServiceUnavailable)
		return
	}
	lag, err := h.lag(ctx, h.now().Unix())
	if err != nil {
		http.Error(w, "ranking metrics unavailable", http.StatusServiceUnavailable)
		return
	}
	var zero samplerMetrics
	counters := &zero
	if h.sampler != nil && h.sampler.metrics != nil {
		counters = h.sampler.metrics
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = io.WriteString(w, formatMetrics(counters, lag, size))
}

func (h metricsHandler) lag(ctx context.Context, now int64) ([len(metricRegions)]samplerLag, error) {
	var out [len(metricRegions)]samplerLag
	if h.sampler == nil {
		return out, nil
	}
	// An enabled calendar event is expected from the scheduler's lead time
	// through its end, even during retry backoff. The final sampling tail is
	// best effort and must not cause an alert for a completed event. A manual
	// event without a calendar first contributes when due, then stays visible
	// between polls (including backoff) until explicitly stopped.
	rows, err := h.store.readDB.QueryContext(ctx, `
SELECT e.region, e.end_at, e.start_at - ?, COALESCE(st.last_success_at, 0), COALESCE(st.interval_seconds, 0)
FROM ranking_events e
LEFT JOIN ranking_sampler_state st ON st.region = e.region AND st.event_id = e.event_id
WHERE e.ranking_enabled = 1 AND e.start_at <= ? AND e.end_at >= ?
  AND COALESCE(st.next_due_at, 0) <> ?
UNION ALL
SELECT st.region, 0, CASE
    WHEN st.last_success_at > 0 THEN 0
    WHEN st.last_attempt_at = 0 THEN st.next_due_at
    ELSE COALESCE((SELECT MIN(p.polled_at) FROM ranking_poll_log p
         WHERE p.region = st.region AND p.event_id = st.event_id), st.last_attempt_at)
  END, st.last_success_at, st.interval_seconds
FROM ranking_sampler_state st
WHERE (st.next_due_at <= ? OR st.last_attempt_at > 0) AND st.next_due_at <> ?
  AND NOT EXISTS (SELECT 1 FROM ranking_events e WHERE e.region = st.region AND e.event_id = st.event_id)`,
		samplingLeadSeconds, now+samplingLeadSeconds, now, stopSamplingAt, now, stopSamplingAt)
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var region string
		var end, eligibleAt, success, interval int64
		if err := rows.Scan(&region, &end, &eligibleAt, &success, &interval); err != nil {
			return out, err
		}
		i := metricRegionIndex(region)
		if i < 0 {
			continue
		}
		if interval <= 0 {
			interval = max(1, int64(NextInterval(end, now, 0, h.sampler.cfg)/time.Second))
		}
		baseline := success
		if success <= 0 {
			// No Unix-epoch lag and no carry-over of never-sampled waiting
			// time from a previous process. A persisted success still survives
			// restarts. Ignore retry rescheduling as a clock reset.
			baseline = max(h.startedAt, eligibleAt)
		}
		seconds := max(0, now-baseline)
		periods := float64(seconds) / float64(interval)
		// The two maxima can come from different events in this region.
		out[i].seconds = max(out[i].seconds, seconds)
		out[i].periods = max(out[i].periods, periods)
		if periods > pollGapPeriods {
			out[i].gaps++
		}
	}
	return out, rows.Err()
}

func formatMetrics(counters *samplerMetrics, lag [len(metricRegions)]samplerLag, size int64) string {
	var b strings.Builder
	header := func(name, kind, help string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	}
	pair := func(name, help, label, first, second string, read func(*regionCounters) (uint64, uint64)) {
		header(name, "counter", help)
		for i, region := range metricRegions {
			a, bValue := read(&counters[i])
			fmt.Fprintf(&b, "%s{region=%q,%s=%q} %d\n", name, region, label, first, a)
			fmt.Fprintf(&b, "%s{region=%q,%s=%q} %d\n", name, region, label, second, bValue)
		}
	}
	regional := func(name, kind, help string, read func(int) any) {
		header(name, kind, help)
		for i, region := range metricRegions {
			fmt.Fprintf(&b, "%s{region=%q} %v\n", name, region, read(i))
		}
	}
	pair("ranking_polls_total", "Completed sampling polls by fetch and parse result, excluding internal retries.",
		"result", "ok", "error", func(c *regionCounters) (uint64, uint64) { return c.polls.ok.Load(), c.polls.failed.Load() })
	pair("ranking_upstream_requests_total", "Completed gateway calls, including dispatched retry attempts.",
		"result", "ok", "error", func(c *regionCounters) (uint64, uint64) { return c.upstream.ok.Load(), c.upstream.failed.Load() })
	pair("ranking_samples_written_total", "Sample rows committed by the sampler.",
		"kind", "change", "heartbeat", func(c *regionCounters) (uint64, uint64) { return c.changes.Load(), c.heartbeats.Load() })
	regional("ranking_sampler_lag_seconds", "gauge", "Maximum seconds since the last success or startup eligibility among events expected to sample.",
		func(i int) any { return lag[i].seconds })
	regional("ranking_sampler_lag_periods", "gauge", "Maximum lag divided by each event's expected sampling interval among events expected to sample.",
		func(i int) any { return lag[i].periods })
	regional("ranking_sampler_gap_events", "gauge", "Events expected to sample with lag greater than three sampling periods.",
		func(i int) any { return lag[i].gaps })
	regional("ranking_poll_gaps_total", "counter", "Gaps detected between successive successful poll log entries while this process was running.",
		func(i int) any { return counters[i].gaps.Load() })
	header("ranking_db_size_bytes", "gauge", "Logical SQLite database size in bytes, excluding WAL and ancillary files.")
	fmt.Fprintf(&b, "ranking_db_size_bytes %d\n", size)
	return b.String()
}
