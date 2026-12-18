package httpapi

import (
	"strings"
	"testing"
)

func TestParseRanksRejectsHugeInputWithoutReflection(t *testing.T) {
	_, err := parseRanks(strings.Repeat("x", 100000))
	if err == nil {
		t.Fatal("oversized ranks token must be rejected")
	}
	if len(err.Error()) > 200 || strings.Contains(err.Error(), "xxxx") {
		t.Fatalf("rank error reflected input: %v", err)
	}
	if _, err := parseRanks("1,abc"); err == nil || strings.Contains(err.Error(), `"abc"`) {
		t.Fatalf("invalid rank error should be fixed text: %v", err)
	}
}

func TestParseAccountIDsBoundsRawInput(t *testing.T) {
	if _, err := parseAccountIDs(strings.Repeat("1,", 3000)); err == nil {
		t.Fatal("oversized accountIds query must be rejected")
	}
	ids, err := parseAccountIDs("21111111111, 21111111116 ")
	if err != nil || len(ids) != 2 {
		t.Fatalf("valid ids = %v err=%v", ids, err)
	}
}
