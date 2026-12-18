package ranking

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// MaxRanks is the contract limit for a single ranks parameter.
const MaxRanks = 100

// DefaultTiers is the fixed 34-tier ladder used by the sampler.
// The sampler requests all of them in one upstream call.
var DefaultTiers = []int{
	1, 2, 3, 4, 5, 6, 7, 8, 9, 10,
	20, 30, 40, 50,
	100, 200, 300, 400, 500,
	1000, 1500, 2000, 2500, 3000, 4000, 5000,
	10000, 20000, 30000, 40000, 50000, 100000,
	200000, 300000,
}

// ParseRanks parses a comma- or whitespace-separated rank list, sorts it,
// removes duplicates and rejects anything outside 1..limit values. It never
// mutates the caller's slice.
func ParseRanks(raw string, limit int) ([]int, error) {
	if limit <= 0 || limit > MaxRanks {
		limit = MaxRanks
	}
	if len(raw) > 4096 {
		return nil, fmt.Errorf("ranks must be at most 4096 bytes")
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	if len(fields) == 0 {
		return nil, fmt.Errorf("ranks must not be empty")
	}
	seen := make(map[int]struct{}, min(len(fields), limit))
	out := make([]int, 0, min(len(fields), limit))
	for _, field := range fields {
		if len(field) > 32 {
			return nil, fmt.Errorf("invalid ranks: ranks must be positive integers")
		}
		value, err := strconv.Atoi(field)
		if err != nil || value <= 0 {
			return nil, fmt.Errorf("invalid ranks: ranks must be positive integers")
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Ints(out)
	if len(out) > limit {
		return nil, fmt.Errorf("too many ranks: %d > %d", len(out), limit)
	}
	return out, nil
}

// NormalizeRanks sorts and de-duplicates a rank slice without touching the
// input. It is used for admin-provided tier ladders.
func NormalizeRanks(ranks []int, limit int) ([]int, error) {
	if len(ranks) == 0 {
		return nil, fmt.Errorf("ranks must not be empty")
	}
	parts := make([]string, 0, len(ranks))
	for _, rank := range ranks {
		if rank <= 0 {
			return nil, fmt.Errorf("invalid rank %d: ranks must be positive integers", rank)
		}
		parts = append(parts, strconv.Itoa(rank))
	}
	return ParseRanks(strings.Join(parts, ","), limit)
}

// CopyRanks returns a copy so callers cannot mutate a shared default ladder.
func CopyRanks(ranks []int) []int {
	out := make([]int, len(ranks))
	copy(out, ranks)
	return out
}
