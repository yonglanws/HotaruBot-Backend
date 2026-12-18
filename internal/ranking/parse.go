package ranking

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
)

// rankingEnvelope is the only part of the upstream response the sampler reads.
// profile (player names/IDs) is deliberately ignored.
type rankingEnvelope struct {
	Ranking []struct {
		Rank  json.Number `json:"rank"`
		Point json.Number `json:"point"`
	} `json:"ranking"`
}

// parseRanking extracts rank -> score. A decimal point is rounded and recorded
// as the rounded_point anomaly; an unparseable or absent point leaves that rank
// missing instead of borrowing a neighbour.
func parseRanking(raw []byte) (map[int]int64, map[int]string, error) {
	var envelope rankingEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, nil, fmt.Errorf("decode ranking response: %w", err)
	}
	scores := make(map[int]int64, len(envelope.Ranking))
	anomalies := make(map[int]string)
	for _, item := range envelope.Ranking {
		rankValue, err := item.Rank.Int64()
		if err != nil || rankValue <= 0 {
			continue
		}
		rank := int(rankValue)
		if int64(rank) != rankValue || rank <= 0 {
			continue
		}
		text := item.Point.String()
		if text == "" {
			continue
		}
		if score, err := item.Point.Int64(); err == nil {
			if score >= 0 {
				scores[rank] = score
			}
			continue
		}
		value, err := item.Point.Float64()
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
			continue
		}
		rounded := math.Round(value)
		if rounded < 0 || rounded >= 9223372036854775808.0 {
			continue
		}
		scores[rank] = int64(rounded)
		anomalies[rank] = "rounded_point"
	}
	return scores, anomalies, nil
}

// sortedRanks returns the keys of scores in ascending order.
func sortedRanks(scores map[int]int64) []int {
	ranks := make([]int, 0, len(scores))
	for rank := range scores {
		ranks = append(ranks, rank)
	}
	sort.Ints(ranks)
	return ranks
}
