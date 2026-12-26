package service

import (
	"encoding/json"
	"testing"
)

func BenchmarkRound15ClampDeckTimeLimit(b *testing.B) {
	goal := json.RawMessage(`{"kind":"score","timeLimitMs":"4500","songId":100001,"big":9007199254740993}`)
	b.ReportAllocs()
	b.SetBytes(int64(len(goal)))
	for i := 0; i < b.N; i++ {
		out, err := clampDeckTimeLimit(goal, false)
		if err != nil {
			b.Fatal(err)
		}
		if len(out) == 0 {
			b.Fatal("empty output")
		}
	}
}
