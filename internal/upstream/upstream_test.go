package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/time/rate"
)

func TestGatewayProfilePathAndAuth(t *testing.T) {
	var gotPath, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"p","profileId":"21111111111"}}`)
	}))
	defer server.Close()

	gateway := NewGateway(server.URL, "secret-key", 5, 2, 0)
	raw, err := gateway.Profile(context.Background(), "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/tw/profile/21111111111" {
		t.Fatalf("unexpected path: %s", gotPath)
	}
	if gotAuth != "Bearer secret-key" {
		t.Fatalf("unexpected auth: %s", gotAuth)
	}
	if string(raw) == "" {
		t.Fatal("empty body")
	}
}

func TestGatewayRejectsNonJSONSuccess(t *testing.T) {
	for _, body := range []string{"<html>login</html>", ""} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, body)
		}))
		gateway := NewGateway(server.URL, "secret-key", 5, 2, 0)
		raw, err := gateway.Profile(context.Background(), "tw", "21111111111")
		server.Close()
		var upstreamErr *Error
		if raw != nil || !errors.As(err, &upstreamErr) ||
			upstreamErr.Status != http.StatusBadGateway || upstreamErr.Code != "invalid_response" {
			t.Fatalf("body=%q: got raw=%q err=%v, want 502 invalid_response", body, raw, err)
		}
	}
}

func TestGatewayRejectsNonPNGCardSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html>login</html>")
	}))
	defer server.Close()
	gateway := NewGateway(server.URL, "secret-key", 5, 2, 0)
	body, err := gateway.ProfileCard(context.Background(), "tw", "21111111111", 1)
	var upstreamErr *Error
	if body != nil || !errors.As(err, &upstreamErr) ||
		upstreamErr.Status != http.StatusBadGateway || upstreamErr.Code != "invalid_response" {
		t.Fatalf("non-PNG card body=%q err=%v, want 502 invalid_response", body, err)
	}
}

func TestHTTPClientBoundsUpstreamErrorFields(t *testing.T) {
	huge := strings.Repeat("x", 64<<10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]string{"kind": huge, "message": huge},
		})
	}))
	defer server.Close()
	gateway := NewGateway(server.URL, "secret-key", 5, 2, 0)
	_, err := gateway.Profile(context.Background(), "tw", "21111111111")
	var upstreamErr *Error
	if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusBadRequest {
		t.Fatalf("got %v, want HTTP 400 upstream error", err)
	}
	if len(upstreamErr.Code) > 64 || len(upstreamErr.Message) > 512 {
		t.Fatalf("unbounded upstream error fields: code=%d message=%d", len(upstreamErr.Code), len(upstreamErr.Message))
	}
}

func TestParseRetryAfterClampsAbsurdValues(t *testing.T) {
	for _, raw := range []string{"99999999999999999999", "999999999"} {
		if got := parseRetryAfter(raw); got != 24*time.Hour {
			t.Fatalf("parseRetryAfter(%q)=%v, want 24h", raw, got)
		}
	}
	if got := parseRetryAfter("7"); got != 7*time.Second {
		t.Fatalf("parseRetryAfter(7)=%v", got)
	}
}

func TestOpenPlatformSavePath(t *testing.T) {
	var gotPath, gotAccept string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write([]byte("gzip-bytes"))
	}))
	defer server.Close()

	client := NewOpenPlatform(server.URL, "sm_live_test", 5, 2, 0)
	raw, err := client.Save(context.Background(), "intl", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/saves/intl/21111111111" {
		t.Fatalf("unexpected path: %s", gotPath)
	}
	if gotAccept != "application/gzip" {
		t.Fatalf("unexpected accept: %s", gotAccept)
	}
	if string(raw) != "gzip-bytes" {
		t.Fatalf("unexpected body: %s", raw)
	}
}

func TestGatewayClassifiesMaintenance(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"kind":"maintenance"}}`)
	}))
	defer server.Close()

	gateway := NewGateway(server.URL, "secret-key", 5, 2, 0)
	_, err := gateway.Profile(context.Background(), "tw", "21111111111")
	var upstreamErr *Error
	if !asError(err, &upstreamErr) {
		t.Fatalf("expected upstream error, got %v", err)
	}
	if upstreamErr.Status != http.StatusServiceUnavailable || upstreamErr.Code != "maintenance" {
		t.Fatalf("unexpected error: %+v", upstreamErr)
	}
	if upstreamErr.Message == "" {
		t.Fatal("expected a default message")
	}
	if !IsRetryable(err) {
		t.Fatal("503 should be retryable")
	}
}

func TestOpenPlatformNotFoundMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not_found"}`)
	}))
	defer server.Close()

	client := NewOpenPlatform(server.URL, "sm_live_test", 5, 2, 0)
	_, err := client.Save(context.Background(), "intl", "21111111111")
	var upstreamErr *Error
	if !asError(err, &upstreamErr) {
		t.Fatalf("expected upstream error, got %v", err)
	}
	if upstreamErr.Code != "not_found" || upstreamErr.Message != "not found" {
		t.Fatalf("unexpected error: %+v", upstreamErr)
	}
}

func TestRouterFallsBackOnRetryable(t *testing.T) {
	gatewayCalls, openCalls := 0, 0
	gatewayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayCalls++
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"kind":"maintenance"}}`)
	}))
	defer gatewayServer.Close()
	openServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"from-open"}}`)
	}))
	defer openServer.Close()

	router := NewRouter("hybrid", NewGateway(gatewayServer.URL, "gw", 5, 2, 0), NewOpenPlatform(openServer.URL, "op", 5, 2, 0))
	raw, err := router.Profile(context.Background(), "tw", "21111111111")
	if err != nil {
		t.Fatal(err)
	}
	if gatewayCalls != 1 || openCalls != 1 {
		t.Fatalf("unexpected calls gateway=%d open=%d", gatewayCalls, openCalls)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["playerProfile"].(map[string]any)["id"] != "from-open" {
		t.Fatalf("unexpected payload: %s", raw)
	}
}

func TestRouterDoesNotFallBackOnNotFound(t *testing.T) {
	gatewayCalls, openCalls := 0, 0
	gatewayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayCalls++
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"kind":"not_found"}}`)
	}))
	defer gatewayServer.Close()
	openServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openCalls++
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"from-open"}}`)
	}))
	defer openServer.Close()

	router := NewRouter("hybrid", NewGateway(gatewayServer.URL, "gw", 5, 2, 0), NewOpenPlatform(openServer.URL, "op", 5, 2, 0))
	_, err := router.Profile(context.Background(), "tw", "21111111111")
	if !IsNotFound(err) {
		t.Fatalf("expected 404, got %v", err)
	}
	if gatewayCalls != 1 || openCalls != 0 {
		t.Fatalf("404 must not fall back: gateway=%d open=%d", gatewayCalls, openCalls)
	}
}

func TestGatewayHasNoSave(t *testing.T) {
	gateway := NewGateway("http://127.0.0.1:1", "gw", 1, 1, 0)
	_, err := gateway.Save(context.Background(), "intl", "1")
	var upstreamErr *Error
	if !asError(err, &upstreamErr) || upstreamErr.Code != "unsupported" {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRouterCircuitBreakerOpensAndRecovers(t *testing.T) {
	gatewayHealthy := false
	gatewayCalls, openCalls := 0, 0
	gatewayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayCalls++
		if !gatewayHealthy {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"kind":"maintenance"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"from-gateway"}}`)
	}))
	defer gatewayServer.Close()
	openServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"from-open"}}`)
	}))
	defer openServer.Close()

	router := NewRouter("hybrid", NewGateway(gatewayServer.URL, "gw", 5, 2, 0), NewOpenPlatform(openServer.URL, "op", 5, 2, 0))
	router.breaker = newCircuitBreaker(2, 40*time.Millisecond)

	for i := 0; i < 2; i++ {
		if _, err := router.Profile(context.Background(), "tw", "1"); err != nil {
			t.Fatal(err)
		}
	}
	if gatewayCalls != 2 || openCalls != 2 {
		t.Fatalf("expected 2 failures before open, got gateway=%d open=%d", gatewayCalls, openCalls)
	}
	if !router.Stats().GatewayCircuitOpen {
		t.Fatal("expected gateway circuit to be open")
	}

	// While circuit is open, gateway must be skipped.
	if _, err := router.Profile(context.Background(), "tw", "1"); err != nil {
		t.Fatal(err)
	}
	if gatewayCalls != 2 || openCalls != 3 || router.Stats().CircuitSkips != 1 {
		t.Fatalf("expected circuit skip, got gateway=%d open=%d skips=%d", gatewayCalls, openCalls, router.Stats().CircuitSkips)
	}

	// After cooldown and recovery, half-open probe restores closed state.
	gatewayHealthy = true
	time.Sleep(60 * time.Millisecond)
	raw, err := router.Profile(context.Background(), "tw", "1")
	if err != nil {
		t.Fatal(err)
	}
	if gatewayCalls != 3 || router.Stats().GatewayCircuitOpen {
		t.Fatalf("expected half-open probe recovery, stats=%+v", router.Stats())
	}
	if !strings.Contains(string(raw), "from-gateway") {
		t.Fatalf("expected gateway payload after recovery, got %s", raw)
	}
}

func asError(err error, target **Error) bool {
	value, ok := err.(*Error)
	if ok {
		*target = value
	}
	return ok
}

func TestLimiterIsNilWhenDisabled(t *testing.T) {
	if NewGateway("http://127.0.0.1:1", "gw", 1, 1, 0).limiter != nil {
		t.Fatal("expected no limiter when requestsPerSecond is 0")
	}
	if NewOpenPlatform("http://127.0.0.1:1", "op", 1, 1, 0).limiter != nil {
		t.Fatal("expected no limiter when requestsPerSecond is 0")
	}
}

func TestLimiterIsConfiguredWhenEnabled(t *testing.T) {
	gateway := NewGateway("http://127.0.0.1:1", "gw", 1, 1, 4)
	if gateway.limiter == nil {
		t.Fatal("expected a limiter when requestsPerSecond is positive")
	}
	if got := gateway.limiter.Limit(); got != 4 {
		t.Fatalf("unexpected limit: %v", got)
	}
	if got := gateway.limiter.Burst(); got != 1 {
		t.Fatalf("unexpected burst: %d", got)
	}
}

func TestLimiterSpacesRequests(t *testing.T) {
	const rps = 20.0
	var mu sync.Mutex
	var stamps []time.Time
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		stamps = append(stamps, time.Now())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"p"}}`)
	}))
	defer server.Close()

	gateway := NewGateway(server.URL, "gw", 5, 4, rps)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := gateway.Profile(ctx, "tw", "21111111111"); err != nil {
			t.Fatal(err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(stamps) != 3 {
		t.Fatalf("expected 3 requests, got %d", len(stamps))
	}
	minGap := time.Duration(float64(time.Second) / rps)
	// Allow a small scheduling slack below the theoretical interval.
	slack := 15 * time.Millisecond
	for i := 1; i < len(stamps); i++ {
		gap := stamps[i].Sub(stamps[i-1])
		if gap < minGap-slack {
			t.Fatalf("request %d arrived after %v, want at least %v", i, gap, minGap)
		}
	}
}

func TestLimiterRespectsContextCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"p"}}`)
	}))
	defer server.Close()

	gateway := NewGateway(server.URL, "gw", 5, 4, 0.5)
	// Consume the single burst token.
	if _, err := gateway.Profile(context.Background(), "tw", "21111111111"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := gateway.Profile(ctx, "tw", "21111111111"); err == nil {
		t.Fatal("expected the limiter wait to fail on a cancelled context")
	}
}

func TestRouterPreCanceledRequestNeverDispatchesAcrossModes(t *testing.T) {
	for _, mode := range []string{"gateway", "openplatform", "hybrid"} {
		t.Run(mode, func(t *testing.T) {
			noDispatch := func(*http.Request) (*http.Response, error) {
				t.Error("a pre-canceled request reached transport")
				return testResponse(http.StatusOK, `{}`), nil
			}
			r := testRouter(t, mode, noDispatch, noDispatch)
			if mode == "hybrid" {
				r.breaker.state = circuitOpen
				r.breaker.openUntil = time.Now().Add(time.Minute)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := r.Profile(ctx, "tw", "1"); !errors.Is(err, context.Canceled) || IsRetryable(err) {
				t.Errorf("pre-canceled profile = %v, want local cancellation", err)
			}
			if _, err := r.Save(ctx, "intl", "synthetic"); !errors.Is(err, context.Canceled) || IsRetryable(err) {
				t.Errorf("pre-canceled open-only route = %v, want local cancellation", err)
			}
			stats := r.Stats()
			if stats.GatewayRequests != 0 || stats.GatewayErrors != 0 || stats.OpenRequests != 0 || stats.OpenErrors != 0 || stats.Fallbacks != 0 || stats.CircuitSkips != 0 {
				t.Errorf("pre-canceled request changed upstream metrics: %+v", stats)
			}
		})
	}
}

func TestRouterLocalWaitDoesNotModifyCircuit(t *testing.T) {
	for _, stage := range []string{"semaphore", "limiter"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := testRouter(t, "hybrid", func(*http.Request) (*http.Response, error) {
					return testResponse(http.StatusServiceUnavailable, `{}`), nil
				}, openTestResponse)
				r.breaker = newCircuitBreaker(2, time.Minute)
				if _, err := r.Profile(t.Context(), "tw", "1"); err != nil {
					t.Fatalf("real gateway failure did not fall back: %v", err)
				}

				switch stage {
				case "semaphore":
					r.gateway.sem <- struct{}{}
				case "limiter":
					r.gateway.limiter = rate.NewLimiter(0.01, 1)
					r.gateway.limiter.Allow() // consume the burst token
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				pending := startProfile(r, ctx, "2")
				synctest.Wait()
				cancel()
				synctest.Wait()
				select {
				case err := <-pending:
					if !errors.Is(err, context.Canceled) || IsRetryable(err) {
						t.Errorf("wait error = %v, want non-retryable cancellation", err)
					}
				default:
					t.Error("upstream admission still blocked after cancellation")
				}
				if stage == "semaphore" {
					<-r.gateway.sem
				} else {
					r.gateway.limiter = nil
				}
				stats := r.Stats()
				if stats.GatewayRequests != 1 || stats.GatewayErrors != 1 || stats.GatewayResponses != 1 || stats.OpenRequests != 1 || stats.OpenErrors != 0 || stats.Fallbacks != 1 || stats.GatewayCircuitOpen {
					t.Errorf("local wait changed provider/circuit accounting: %+v", stats)
				}
				if _, err := r.Profile(t.Context(), "tw", "1"); err != nil || !r.Stats().GatewayCircuitOpen {
					t.Errorf("local cancellation reset the genuine failure streak: stats=%+v, err=%v", r.Stats(), err)
				}
			})
		})
	}
}

func TestRouterLocalFallbackRejectionIsNotCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := testRouter(t, "hybrid", func(*http.Request) (*http.Response, error) {
			return testResponse(http.StatusServiceUnavailable, `{}`), nil
		}, func(*http.Request) (*http.Response, error) {
			t.Error("limiter rejection reached Open Platform transport")
			return testResponse(http.StatusOK, `{}`), nil
		})
		r.open.limiter = rate.NewLimiter(0.01, 1)
		r.open.limiter.Allow()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := r.Profile(ctx, "tw", "1"); !errors.Is(err, context.DeadlineExceeded) || IsRetryable(err) || ctx.Err() != nil {
			t.Errorf("deadline rejection = %v (ctx.Err=%v), want local rejection before the deadline", err, ctx.Err())
		}
		stats := r.Stats()
		if stats.GatewayRequests != 1 || stats.GatewayErrors != 1 || stats.OpenRequests != 0 || stats.OpenErrors != 0 || stats.Fallbacks != 0 {
			t.Errorf("local rejection was counted as a fallback/provider call: %+v", stats)
		}
	})
}

func TestRouterCanceledCallReleasesOnlyItsOwnHalfOpenProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := testRouter(t, "hybrid", func(req *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(req.URL.Path, "/stale"):
				resp := testResponse(http.StatusOK, "")
				resp.Body = canceledResponseBody{req.Context()}
				return resp, nil
			case strings.HasSuffix(req.URL.Path, "/probe"):
				<-req.Context().Done()
				return nil, req.Context().Err()
			case strings.HasSuffix(req.URL.Path, "/fail"):
				return testResponse(http.StatusServiceUnavailable, `{}`), nil
			default:
				return testResponse(http.StatusOK, `{"via":"gateway"}`), nil
			}
		}, openTestResponse)
		r.gateway.sem = make(chan struct{}, 3)
		r.breaker = newCircuitBreaker(1, time.Second)
		staleCtx, cancelStale := context.WithCancel(t.Context())
		defer cancelStale()
		stale := startProfile(r, staleCtx, "stale")
		synctest.Wait()
		if _, err := r.Profile(t.Context(), "tw", "fail"); err != nil || !r.Stats().GatewayCircuitOpen {
			t.Fatalf("real provider failure did not open the circuit: stats=%+v, err=%v", r.Stats(), err)
		}

		time.Sleep(time.Second)
		probeCtx, cancelProbe := context.WithCancel(t.Context())
		defer cancelProbe()
		probe := startProfile(r, probeCtx, "probe")
		synctest.Wait()
		cancelStale()
		if err := <-stale; !errors.Is(err, context.Canceled) || IsRetryable(err) {
			t.Errorf("canceled response read = %v, want local cancellation", err)
		}
		if got, err := r.Profile(t.Context(), "tw", "during-probe"); err != nil || string(got) != `{"via":"open"}` {
			t.Errorf("stale cancellation freed the current permit: got %s, err=%v", got, err)
		}

		cancelProbe()
		if err := <-probe; !errors.Is(err, context.Canceled) || IsRetryable(err) {
			t.Errorf("canceled probe = %v, want local cancellation", err)
		}
		if got, err := r.Profile(t.Context(), "tw", "replacement"); err != nil || string(got) != `{"via":"gateway"}` {
			t.Errorf("canceled probe did not release the permit without cooldown: got %s, err=%v", got, err)
		}
		stats := r.Stats()
		if stats.GatewayRequests != 4 || stats.GatewayResponses != 3 || stats.GatewayErrors != 1 || stats.OpenRequests != 2 || stats.OpenErrors != 0 || stats.Fallbacks != 1 || stats.CircuitSkips != 1 || stats.GatewayCircuitOpen {
			t.Errorf("canceled gateway calls disturbed circuit/accounting: %+v", stats)
		}
	})
}

func TestRouterConfiguredProviderTimeoutStillFallsBack(t *testing.T) {
	for _, phase := range []string{"sending", "reading response"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := testRouter(t, "hybrid", func(req *http.Request) (*http.Response, error) {
					if phase == "reading response" {
						resp := testResponse(http.StatusOK, "")
						resp.Body = canceledResponseBody{req.Context()}
						return resp, nil
					}
					<-req.Context().Done()
					return nil, req.Context().Err()
				}, openTestResponse)
				r.gateway.client.Timeout = 2 * time.Second
				r.breaker = newCircuitBreaker(1, time.Minute)
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				started := time.Now()
				got, err := r.Profile(ctx, "tw", "1")
				if err != nil || string(got) != `{"via":"open"}` || ctx.Err() != nil || time.Since(started) != 2*time.Second {
					t.Errorf("configured HTTP timeout did not lead to fallback at 2s: got %s, err=%v, elapsed=%v", got, err, time.Since(started))
				}
				stats := r.Stats()
				if stats.GatewayRequests != 1 || stats.GatewayErrors != 1 || stats.OpenRequests != 1 || stats.Fallbacks != 1 || !stats.GatewayCircuitOpen {
					t.Errorf("configured HTTP timeout was not attributed to gateway: %+v", stats)
				}
			})
		})
	}
}

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func testRouter(t *testing.T, mode string, primary, secondary testTransport) *Router {
	t.Helper()
	const neverDial = "http://127.0.0.1:1"
	gateway := NewGateway(neverDial, t.Name(), 10, 1, 0)
	open := NewOpenPlatform(neverDial, t.Name(), 10, 1, 0)
	gateway.client.Transport = primary
	open.client.Transport = secondary
	return NewRouter(mode, gateway, open)
}

func testResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func openTestResponse(*http.Request) (*http.Response, error) {
	return testResponse(http.StatusOK, `{"via":"open"}`), nil
}

func startProfile(r *Router, ctx context.Context, id string) <-chan error {
	result := make(chan error, 1)
	go func() {
		_, err := r.Profile(ctx, "tw", id)
		result <- err
	}()
	return result
}

type canceledResponseBody struct{ ctx context.Context }

func (b canceledResponseBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (canceledResponseBody) Close() error { return nil }
