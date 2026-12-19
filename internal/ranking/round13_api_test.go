package ranking

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAdminImportEventsRejectsHugeMinimalArrayBeforeDecodingEntries(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	handler := testServer(t, store, clock).Handler()

	// Roughly 1 MiB of minimal event objects: a struct-slice decode would
	// allocate hundreds of thousands of structs before checking the limit.
	var body strings.Builder
	body.WriteString(`{"region":"tw","events":[`)
	const count = 180000
	for i := 0; i < count; i++ {
		if i > 0 {
			body.WriteByte(',')
		}
		body.WriteString(`{}`)
	}
	body.WriteString(`]}`)
	if body.Len() > maxRequestBytes {
		t.Fatalf("test body length %d exceeds request cap", body.Len())
	}
	rec := request(t, handler, http.MethodPost, "/v1/admin/events/import", body.String(), "admin-key")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized minimal events status = %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "at most 1000 entries") {
		t.Fatalf("oversized minimal events body = %s", rec.Body.String())
	}

	raw := []byte("[" + strings.Repeat("{},", 1499) + "{}]")
	_, err := decodeBoundedRawJSONArray(raw, 1000)
	if !errors.Is(err, errTooManyRankingEvents) {
		t.Fatalf("bounded array error = %v, want errTooManyRankingEvents", err)
	}
}

func TestAdminImportEventsStillValidatesItemShape(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	handler := testServer(t, store, clock).Handler()
	for name, body := range map[string]string{
		"string entry": `{"region":"tw","events":["x"]}`,
		"object body":  `{"region":"tw","events":{}}`,
		"null entry":   `{"region":"tw","events":[null]}`,
	} {
		rec := request(t, handler, http.MethodPost, "/v1/admin/events/import", body, "admin-key")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400", name, rec.Code)
		}
	}
}
