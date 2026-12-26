package rankingclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRound15ClientTransportDisablesEnvProxyAndBoundsIdleConns(t *testing.T) {
	c := New("http://127.0.0.1:8083", "k", "ak", time.Second)
	if c.http.Transport == nil {
		t.Fatal("http.Client.Transport is nil (uses global DefaultTransport with env Proxy and default pooling)")
	}
	tr, ok := c.http.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", c.http.Transport)
	}
	if tr == http.DefaultTransport {
		t.Fatal("must not mutate/share http.DefaultTransport directly")
	}
	if tr.Proxy != nil {
		t.Fatal("transport must not honor ambient HTTP_PROXY/HTTPS_PROXY which could leak internal ranking bearer keys")
	}
	if tr.MaxIdleConnsPerHost < 16 {
		t.Fatalf("MaxIdleConnsPerHost = %d, want >= 16 for pooled calls", tr.MaxIdleConnsPerHost)
	}
}

func TestRound15ClientRejectsUnsafePathsBeforeRequest(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	c := New(srv.URL, "k", "ak", time.Second)
	bad := []string{
		"", "   ", "v1/events/tw", "/v1/events/tw?limit=1", "/v1/events/tw#frag",
		"/v1/../admin", "/v1/./x", "/v1/a\\b", "/v1/\x00", "/v1/a%2f..%2fb",
		"/other/v1/x",
	}
	// Note: %2f.. path segment encoded traversal must also be rejected after unescaping check.
	for _, p := range bad {
		if _, err := c.Get(context.Background(), p, nil); err == nil {
			t.Fatalf("Get accepted unsafe path %q", p)
		}
		if _, err := c.PostAdmin(context.Background(), p, []byte(`{}`)); err == nil {
			t.Fatalf("PostAdmin accepted unsafe path %q", p)
		}
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("unsafe paths still reached upstream HTTP server %d times", got)
	}

	if _, err := c.Get(context.Background(), "/v1/events/tw", url.Values{"limit": {"5"}}); err != nil {
		t.Fatalf("valid Get rejected: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 upstream request for valid path, got %d", hits.Load())
	}
}

func TestRound15BoundErrorCodeAndTruncateUTF8(t *testing.T) {
	if got := boundErrorCode("  " + strings.Repeat("c", 200)); len(got) != 64 || got != strings.Repeat("c", 64) {
		t.Fatalf("boundErrorCode length/content wrong: %q", got)
	}
	if got := boundErrorCode(""); got != "" {
		t.Fatalf("boundErrorCode empty = %q", got)
	}
	// Multi-byte UTF-8 truncation must never split a rune mid-sequence.
	s := strings.Repeat("错", 200) // 3 bytes per rune
	got := truncateUTF8(s, 100)
	if !utf8.ValidString(got) || len(got) > 100 || got != strings.Repeat("错", 33) {
		t.Fatalf("truncateUTF8 produced invalid boundary: bytes=%d valid=%v", len(got), utf8.ValidString(got))
	}
	if got := truncateUTF8("abc", 0); got != "" {
		t.Fatalf("limit 0 = %q", got)
	}
	if got := truncateUTF8("abc", -5); got != "" {
		t.Fatalf("negative limit = %q", got)
	}
	if got := truncateUTF8("abc", 50); got != "abc" {
		t.Fatalf("short input altered: %q", got)
	}

	// HTTP error responses map to fixed whitelist codes/messages, not upstream text.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":"custom_internal_leak_code","message":"secret internal detail"}}`))
	}))
	defer srv.Close()
	c := New(srv.URL, "k", "ak", time.Second)
	_, err := c.Get(context.Background(), "/v1/events/tw", nil)
	if err == nil || strings.Contains(err.Error(), "secret internal detail") || strings.Contains(err.Error(), "custom_internal_leak_code") {
		t.Fatalf("error leaked raw upstream code/message: %v", err)
	}
}
