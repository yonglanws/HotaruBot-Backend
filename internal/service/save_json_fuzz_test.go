package service

import (
	"encoding/json"
	"testing"
)

func FuzzDecodeJSONObject(f *testing.F) {
	f.Add([]byte(`{"_player":{"_profileId":20000000001,"_memberCards":[]}}`))
	f.Add([]byte(`{"_player":{"_name":"fixture","_score":123}}`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`null`))
	f.Add([]byte(`{"a":`))
	f.Add([]byte(`{"_player":null}`))

	f.Fuzz(func(t *testing.T, data []byte) {
		player, err := decodeJSONObject(data)
		if err != nil {
			return
		}
		if player == nil {
			t.Fatal("decodeJSONObject returned nil map without error")
		}
		if !json.Valid(data) {
			t.Fatal("accepted invalid JSON")
		}
	})
}
