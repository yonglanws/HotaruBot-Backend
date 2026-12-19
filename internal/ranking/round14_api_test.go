package ranking

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAdminTiersBoundedDecode(t *testing.T) {
	store := openTestStore(t)
	clock := newFixedClock(time.Unix(1_800_000_000, 0))
	handler := testServer(t, store, clock).Handler()

	var tooMany strings.Builder
	tooMany.WriteString(`{"ranks":[`)
	for i := 1; i <= MaxRanks+1; i++ {
		if i > 1 {
			tooMany.WriteByte(',')
		}
		fmt.Fprintf(&tooMany, "%d", i)
	}
	tooMany.WriteString(`]}`)
	rec := request(t, handler, http.MethodPut, "/v1/admin/tiers/tw", tooMany.String(), "admin-key")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "at most 100 unique ranks") {
		t.Fatalf("101 unique ranks: status %d body %s", rec.Code, rec.Body.String())
	}

	// Duplicate entries do not materialize a large slice and preserve the
	// existing deduplication semantics.
	duplicates := `{"ranks":[` + strings.Repeat("1,", 149) + `2]}`
	rec = request(t, handler, http.MethodPut, "/v1/admin/tiers/tw", duplicates, "admin-key")
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate ranks: status %d body %s", rec.Code, rec.Body.String())
	}
	tiers, err := store.Tiers(context.Background(), "tw")
	if err != nil || len(tiers) != 2 || tiers[0] != 1 || tiers[1] != 2 {
		t.Fatalf("tiers = %v, %v", tiers, err)
	}

	for name, body := range map[string]string{
		"empty":      `{"ranks":[]}`,
		"null":       `{"ranks":null}`,
		"missing":    `{}`,
		"wrong type": `{"ranks":12}`,
		"non-int":    `{"ranks":[1,"2"]}`,
		"float":      `{"ranks":[1.5]}`,
		"trailing":   `{"ranks":[1]} {}`,
	} {
		rec := request(t, handler, http.MethodPut, "/v1/admin/tiers/tw", body, "admin-key")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d body %s", name, rec.Code, rec.Body.String())
		}
	}
}
