package ranking

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAdminImportEventsRejectsUnboundedOrInvalidMetadata(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	handler := testServer(t, store, clock).Handler()
	post := func(body string) int {
		return request(t, handler, http.MethodPost, "/v1/admin/events/import", body, "admin-key").Code
	}
	valid := `{"region":"tw","events":[{"eventId":42,"name":"x","startAt":1790000000,"endAt":1790600000,"displayEndAt":0}]}`
	if code := post(valid); code != http.StatusOK {
		t.Fatalf("baseline import status = %d", code)
	}

	var many strings.Builder
	many.WriteString(`{"region":"tw","events":[`)
	for i := 0; i <= 1000; i++ {
		if i > 0 {
			many.WriteByte(',')
		}
		many.WriteString(`{"eventId":` + strconv.Itoa(i+1) + `,"startAt":100,"endAt":200}`)
	}
	many.WriteString(`]}`)
	if code := post(many.String()); code != http.StatusBadRequest {
		t.Fatalf("1001 events status = %d, want 400", code)
	}

	cases := map[string]string{
		"long source":           `{"region":"tw","source":"` + strings.Repeat("s", 65) + `","events":[{"eventId":1,"startAt":100,"endAt":200}]}`,
		"source newline":        `{"region":"tw","source":"a\nb","events":[{"eventId":1,"startAt":100,"endAt":200}]}`,
		"source NUL":            `{"region":"tw","source":"a\u0000b","events":[{"eventId":1,"startAt":100,"endAt":200}]}`,
		"name 257 bytes":        `{"region":"tw","events":[{"eventId":1,"name":"` + strings.Repeat("n", 257) + `","startAt":100,"endAt":200}]}`,
		"name NUL":              `{"region":"tw","events":[{"eventId":1,"name":"a\u0000b","startAt":100,"endAt":200}]}`,
		"negative displayEndAt": `{"region":"tw","events":[{"eventId":1,"startAt":100,"endAt":200,"displayEndAt":-1}]}`,
		"displayEndAt < endAt":  `{"region":"tw","events":[{"eventId":1,"startAt":100,"endAt":200,"displayEndAt":199}]}`,
	}
	for name, body := range cases {
		if code := post(body); code != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400", name, code)
		}
	}
}
