package httpapi

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"hotarubot-backend/ournotes-cloud/internal/config"
)

func TestRankingProxyPreservesUpstreamBadRequest(t *testing.T) {
	ranking := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_request","message":"Fixture input was rejected"}}`))
	}))
	defer ranking.Close()
	server, _ := newTestServer(t, &stubProvider{}, func(cfg *config.Config) {
		cfg.RankingBase = ranking.URL
		cfg.RankingAPIKey = newRequestID()
	})
	for i := 0; i < 4; i++ {
		resp, body := request(t, server.Client(), http.MethodGet,
			server.URL+"/v1/ranking/events/tw/42/line", "test-key", nil)
		if resp.StatusCode != http.StatusBadRequest || !bytes.Contains(body, []byte(`"code":"invalid_request"`)) {
			t.Fatalf("status=%d body=%s", resp.StatusCode, body)
		}
	}
}
