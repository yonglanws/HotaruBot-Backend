package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestLeaderboardProviderPaths(t *testing.T) {
	zero, band := int64(0), int64(3)
	for _, kind := range []string{"gateway", "openplatform"} {
		t.Run(kind, func(t *testing.T) {
			var gotPath, gotQuery, gotAccept string
			const payload = `{"ranking":[{"rank":8,"point":12},{"rank":3}],"maxRank":"9007199254740993"}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath, gotQuery, gotAccept = r.URL.Path, r.URL.RawQuery, r.Header.Get("Accept")
				if r.Header.Get("Authorization") == "" {
					t.Error("missing authentication header")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, payload)
			}))
			defer server.Close()
			var provider Provider
			prefix := "/v1/jp"
			if kind == "gateway" {
				provider = NewGateway(server.URL, "change-me", 5, 2, 0)
			} else {
				provider = NewOpenPlatform(server.URL, "change-me", 5, 2, 0)
				prefix = "/moenotes/jp"
			}
			for _, tc := range []struct {
				name string
				path string
				call func() (json.RawMessage, error)
			}{
				{"music", "/music/42/ranking", func() (json.RawMessage, error) { return provider.MusicRanking(context.Background(), "jp", 42) }},
				{"challenge", "/event/challenge/7/ranking", func() (json.RawMessage, error) { return provider.ChallengeRanking(context.Background(), "jp", 7) }},
				{"challenge total", "/event/9/challenge-total-ranking", func() (json.RawMessage, error) { return provider.ChallengeTotalRanking(context.Background(), "jp", 9) }},
				{"arena omitted", "/arena/7/ranking/1/100", func() (json.RawMessage, error) {
					return provider.ArenaRanking(context.Background(), "jp", 7, 1, 100, nil)
				}},
				{"arena zero", "/arena/7/ranking/1/100/band/0", func() (json.RawMessage, error) {
					return provider.ArenaRanking(context.Background(), "jp", 7, 1, 100, &zero)
				}},
				{"arena band", "/arena/7/ranking/1/100/band/3", func() (json.RawMessage, error) {
					return provider.ArenaRanking(context.Background(), "jp", 7, 1, 100, &band)
				}},
				{"arena deck trend", "/arena/7/music/42/deck-trend", func() (json.RawMessage, error) {
					return provider.ArenaDeckTrend(context.Background(), "jp", 7, 42)
				}},
				{"circle", "/circle/123456789012345678901234", func() (json.RawMessage, error) {
					return provider.Circle(context.Background(), "jp", "123456789012345678901234")
				}},
				{"circle search", "/circles/search/MyCircle", func() (json.RawMessage, error) {
					return provider.CircleSearch(context.Background(), "jp", "MyCircle")
				}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					raw, err := tc.call()
					if err != nil {
						t.Fatal(err)
					}
					if gotPath != prefix+tc.path || gotQuery != "" || gotAccept != "application/json" {
						t.Fatalf("path=%s query=%s accept=%s", gotPath, gotQuery, gotAccept)
					}
					if string(raw) != payload {
						t.Fatalf("payload changed: %s", raw)
					}
				})
			}
		})
	}
}

func TestCircleSearchEscapesName(t *testing.T) {
	for _, kind := range []string{"gateway", "openplatform"} {
		t.Run(kind, func(t *testing.T) {
			var gotEscaped string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotEscaped = r.URL.EscapedPath()
				_, _ = io.WriteString(w, `{}`)
			}))
			defer server.Close()
			var provider Provider
			prefix := "/v1/jp"
			if kind == "gateway" {
				provider = NewGateway(server.URL, "change-me", 5, 2, 0)
			} else {
				provider = NewOpenPlatform(server.URL, "change-me", 5, 2, 0)
				prefix = "/moenotes/jp"
			}
			if _, err := provider.CircleSearch(context.Background(), "jp", "My Circle テスト"); err != nil {
				t.Fatal(err)
			}
			want := prefix + "/circles/search/My%20Circle%20%E3%83%86%E3%82%B9%E3%83%88"
			if gotEscaped != want {
				t.Fatalf("escaped path=%s, want %s", gotEscaped, want)
			}
		})
	}
}

func TestLeaderboardRouterFallback(t *testing.T) {
	for _, kind := range []string{"music", "arena", "challenge", "challenge-total", "arena-deck-trend", "circle", "circle-search"} {
		for _, status := range []int{http.StatusServiceUnavailable, http.StatusTooManyRequests, http.StatusNotFound} {
			t.Run(kind+"/"+http.StatusText(status), func(t *testing.T) {
				var gatewayHits, openHits atomic.Int32
				gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					gatewayHits.Add(1)
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `{"error":{"kind":"test_failure"}}`)
				}))
				defer gateway.Close()
				open := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					openHits.Add(1)
					_, _ = io.WriteString(w, `{"source":"openplatform"}`)
				}))
				defer open.Close()
				router := NewRouter("hybrid", NewGateway(gateway.URL, "change-me", 5, 2, 0), NewOpenPlatform(open.URL, "change-me", 5, 2, 0))
				var raw json.RawMessage
				var err error
				switch kind {
				case "music":
					raw, err = router.MusicRanking(context.Background(), "tw", 42)
				case "challenge":
					raw, err = router.ChallengeRanking(context.Background(), "tw", 7)
				case "challenge-total":
					raw, err = router.ChallengeTotalRanking(context.Background(), "tw", 9)
				case "arena-deck-trend":
					raw, err = router.ArenaDeckTrend(context.Background(), "tw", 42, 100)
				case "circle":
					raw, err = router.Circle(context.Background(), "tw", "123456789012345678901234")
				case "circle-search":
					raw, err = router.CircleSearch(context.Background(), "tw", "MyCircle")
				default:
					raw, err = router.ArenaRanking(context.Background(), "tw", 42, 1, 10, nil)
				}
				if status == http.StatusNotFound {
					var detail *Error
					if !errors.As(err, &detail) || detail.Status != status || openHits.Load() != 0 {
						t.Fatalf("404 should not fall back: err=%v open calls=%d", err, openHits.Load())
					}
				} else if err != nil || string(raw) != `{"source":"openplatform"}` || openHits.Load() != 1 {
					t.Fatalf("fallback failed: err=%v body=%s open calls=%d", err, raw, openHits.Load())
				}
				if gatewayHits.Load() != 1 {
					t.Fatalf("gateway calls=%d", gatewayHits.Load())
				}
			})
		}
	}
}
