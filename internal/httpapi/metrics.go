package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Counters stay available when SQLite is down; readiness uses the same probe
// as /readyz. Only bounded status/provider/mode labels leave this endpoint.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	status := s.svc.RuntimeStatus()
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	ready := s.svc.Ready(ctx) == nil

	var b strings.Builder
	family := func(name, help, kind string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	}
	sample := func(name, labels string, value any) {
		fmt.Fprintf(&b, "%s%s %v\n", name, labels, value)
	}
	metric := func(name, help, kind string, value any) {
		family(name, help, kind)
		sample(name, "", value)
	}

	metric("hotarubot_ready", "Whether the cloud SQLite readiness check succeeds.", "gauge", flag(ready))
	metric("hotarubot_cache_memory_hits_total", "L1 cache hits.", "counter", status.Cache.MemoryHits)
	metric("hotarubot_cache_store_hits_total", "L2 cache hits.", "counter", status.Cache.StoreHits)
	metric("hotarubot_cache_misses_total", "Cache misses.", "counter", status.Cache.Misses)
	metric("hotarubot_cache_entries", "Entries currently held in L1.", "gauge", status.Cache.MemoryEntries)
	metric("hotarubot_cache_memory_bytes", "Bytes currently held in L1.", "gauge", status.Cache.MemoryBytes)
	metric("hotarubot_deck_queue_depth", "Deck jobs waiting in the queue.", "gauge", status.DeckQueueDepth)
	metric("hotarubot_deck_queue_capacity", "Deck queue capacity.", "gauge", status.DeckQueueCap)
	metric("hotarubot_deck_active", "Deck jobs currently running.", "gauge", status.DeckActive)
	metric("hotarubot_deck_failed_total", "Deck jobs marked failed.", "counter", status.DeckFailed)
	family("hotarubot_deck_run_duration_seconds", "Time spent running deck jobs, excluding queue wait.", "summary")
	sample("hotarubot_deck_run_duration_seconds_sum", "", status.DeckRunSeconds)
	sample("hotarubot_deck_run_duration_seconds_count", "", status.DeckRuns)

	if up := status.Upstream; up != nil {
		mode := status.UpstreamMode
		switch mode {
		case "gateway", "openplatform", "hybrid":
		default:
			mode = "unknown"
		}
		gateway := fmt.Sprintf(`{upstream="gateway",mode=%q}`, mode)
		open := fmt.Sprintf(`{upstream="openplatform",mode=%q}`, mode)
		modeLabel := fmt.Sprintf(`{mode=%q}`, mode)
		family("hotarubot_upstream_requests_total", "Calls to upstream providers.", "counter")
		sample("hotarubot_upstream_requests_total", gateway, up.GatewayRequests)
		sample("hotarubot_upstream_requests_total", open, up.OpenRequests)
		family("hotarubot_upstream_errors_total", "Errors from upstream provider calls, including definitive responses.", "counter")
		sample("hotarubot_upstream_errors_total", gateway, up.GatewayErrors)
		sample("hotarubot_upstream_errors_total", open, up.OpenErrors)
		family("hotarubot_upstream_responses_total", "HTTP responses received from upstream providers.", "counter")
		sample("hotarubot_upstream_responses_total", gateway, up.GatewayResponses)
		sample("hotarubot_upstream_responses_total", open, up.OpenResponses)
		family("hotarubot_upstream_rate_limited_total", "Upstream HTTP 429 responses.", "counter")
		sample("hotarubot_upstream_rate_limited_total", gateway, up.GatewayRateLimited)
		sample("hotarubot_upstream_rate_limited_total", open, up.OpenRateLimited)
		family("hotarubot_upstream_fallbacks_total", "Gateway to Open Platform fallbacks after an error.", "counter")
		sample("hotarubot_upstream_fallbacks_total", modeLabel, up.Fallbacks)
		family("hotarubot_upstream_circuit_skips_total", "Gateway calls skipped because the circuit was open.", "counter")
		sample("hotarubot_upstream_circuit_skips_total", modeLabel, up.CircuitSkips)
		family("hotarubot_upstream_circuit_open", "Gateway circuit state (1 = open).", "gauge")
		sample("hotarubot_upstream_circuit_open", gateway, flag(up.GatewayCircuitOpen))
	}
	if ranking := status.Ranking; ranking != nil {
		metric("hotarubot_ranking_requests_total", "Ranking proxy calls.", "counter", ranking.Requests)
		metric("hotarubot_ranking_errors_total", "Ranking proxy errors.", "counter", ranking.Errors)
		metric("hotarubot_ranking_circuit_skips_total", "Ranking calls skipped while the circuit was open.", "counter", ranking.CircuitSkips)
		metric("hotarubot_ranking_circuit_open", "Ranking circuit state (1 = open).", "gauge", flag(ranking.CircuitOpen))
	}

	counts := s.snapshotStatusCounts()
	codes := make([]int, 0, len(counts))
	for code := range counts {
		codes = append(codes, code)
	}
	sort.Ints(codes)
	family("hotarubot_http_requests_total", "HTTP responses by status code.", "counter")
	for _, code := range codes {
		sample("hotarubot_http_requests_total", fmt.Sprintf(`{status="%d"}`, code), counts[code])
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(b.String()))
}

func flag(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (s *Server) recordStatus(status int) {
	if status < 100 || status > 599 {
		return
	}
	s.metricsMu.Lock()
	s.statusCounts[status]++
	s.metricsMu.Unlock()
}

func (s *Server) snapshotStatusCounts() map[int]uint64 {
	s.metricsMu.Lock()
	defer s.metricsMu.Unlock()
	out := make(map[int]uint64, len(s.statusCounts))
	for code, count := range s.statusCounts {
		out[code] = count
	}
	return out
}
