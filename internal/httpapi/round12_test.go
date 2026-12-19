package httpapi

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestPatchPrimaryRejectsWhitespaceBodies(t *testing.T) {
	srv, cfg := newTestServer(t, &stubProvider{})
	for _, tc := range []struct {
		name string
		body func() io.Reader
	}{
		{name: "declared length", body: func() io.Reader { return strings.NewReader(strings.Repeat(" ", 8)) }},
		{name: "chunked", body: func() io.Reader { return io.NopCloser(strings.NewReader(strings.Repeat(" ", 8))) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPatch, srv.URL+"/v1/bindings/1/primary", tc.body())
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
			req.Header.Set("Content-Type", "application/json")
			for name, values := range actorHeaders(testBot, "sender", "tw", "private") {
				req.Header[name] = values
			}
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			// Before the fix the wrapped io.EOF from an all-whitespace body was
			// treated as an empty optional body and reached the binding service.
			if resp.StatusCode != http.StatusBadRequest || !bytes.Contains(raw, []byte("invalid_body")) {
				t.Fatalf("whitespace PATCH body: HTTP %d %s, want 400 invalid_body", resp.StatusCode, raw)
			}
		})
	}
}
