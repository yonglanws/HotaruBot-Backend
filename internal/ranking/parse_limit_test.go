package ranking

import (
	"strings"
	"testing"
)

func TestParseRankingRejectsExcessiveRows(t *testing.T) {
	rows := make([]string, 0, maxRankingRows+1)
	for i := 0; i < maxRankingRows+1; i++ {
		rows = append(rows, `{"rank":1,"point":100}`)
	}
	raw := []byte(`{"ranking":[` + strings.Join(rows, ",") + `]}`)
	if _, _, err := parseRanking(raw); err == nil || !strings.Contains(err.Error(), "rows") {
		t.Fatalf("expected row limit error, got %v", err)
	}
	// Missing/null ranking remain empty rather than errors.
	for _, empty := range []string{`{}`, `{"ranking":null}`, `{"ranking":[]}`} {
		scores, anomalies, err := parseRanking([]byte(empty))
		if err != nil || len(scores) != 0 || len(anomalies) != 0 {
			t.Fatalf("empty response %s: scores=%v anomalies=%v err=%v", empty, scores, anomalies, err)
		}
	}
}
