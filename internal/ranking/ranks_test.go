package ranking

import (
	"strconv"
	"testing"
)

func TestParseRanks(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    []int
		wantErr bool
	}{
		{"sorted and deduped", "10,1,100,10", []int{1, 10, 100}, false},
		{"whitespace", " 1 10\t100 ", []int{1, 10, 100}, false},
		{"fullwidth comma", "1，10，100", []int{1, 10, 100}, false},
		{"empty", "", nil, true},
		{"zero", "0", nil, true},
		{"negative", "-1", nil, true},
		{"not a number", "abc", nil, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := ParseRanks(test.input, MaxRanks)
			if test.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got %v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != len(test.want) {
				t.Fatalf("got %v, want %v", got, test.want)
			}
			for i := range got {
				if got[i] != test.want[i] {
					t.Fatalf("got %v, want %v", got, test.want)
				}
			}
		})
	}
}

func TestParseRanksEnforcesLimit(t *testing.T) {
	raw := ""
	for i := 1; i <= MaxRanks; i++ {
		if i > 1 {
			raw += ","
		}
		raw += strconv.Itoa(i)
	}
	if _, err := ParseRanks(raw, MaxRanks); err != nil {
		t.Fatalf("100 ranks must be accepted: %v", err)
	}
	if _, err := ParseRanks(raw+",101", MaxRanks); err == nil {
		t.Fatal("101 ranks must be rejected")
	}
}

func TestNormalizeRanksDoesNotMutateInput(t *testing.T) {
	input := []int{100, 1, 1, 10}
	got, err := NormalizeRanks(input, MaxRanks)
	if err != nil {
		t.Fatal(err)
	}
	want := []int{1, 10, 100}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if input[0] != 100 || input[1] != 1 || input[2] != 1 || input[3] != 10 {
		t.Fatalf("input was mutated: %v", input)
	}
}
