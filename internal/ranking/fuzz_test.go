package ranking

import "testing"

func FuzzParseRanking(f *testing.F) {
	for _, seed := range []string{
		`{}`,
		`{"ranking":[]}`,
		`{"ranking":[{"rank":1,"point":100},{"rank":10,"point":50}]}`,
		`{"ranking":[{"rank":1,"point":123.5},{"rank":"x","point":1}]}`,
		`{"ranking":[{"rank":1,"point":-1},{"rank":2,"point":1e300}]}`,
		`{"ranking":[{"rank":9223372036854775807,"point":1}]}`,
		`not json`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 1<<16 {
			return
		}
		scores, anomalies, err := parseRanking(raw)
		if err != nil {
			if scores != nil || anomalies != nil {
				t.Fatalf("error result must be nil maps: %v %v", scores, anomalies)
			}
			return
		}
		for rank, score := range scores {
			if rank <= 0 || score < 0 {
				t.Fatalf("invalid stored point rank=%d score=%d", rank, score)
			}
		}
		for rank, anomaly := range anomalies {
			if _, ok := scores[rank]; !ok || anomaly != "rounded_point" {
				t.Fatalf("orphan/invalid anomaly rank=%d anomaly=%q", rank, anomaly)
			}
		}
	})
}

func FuzzHistoryCoverage(f *testing.F) {
	f.Add(int64(0), int64(1), int64(1))
	f.Add(int64(1), int64(300), int64(300))
	f.Add(int64(5), int64(1000), int64(100000))
	f.Fuzz(func(t *testing.T, buckets, from, to int64) {
		if buckets < 0 || from >= to || to-from > maxHistoryWindowSeconds {
			return
		}
		coverage := historyCoverage(buckets, from, to)
		if coverage < 0 || coverage > 1 {
			t.Fatalf("coverage out of range: %v (buckets=%d from=%d to=%d)", coverage, buckets, from, to)
		}
	})
}
