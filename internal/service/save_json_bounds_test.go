package service

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func gzipBytesForTest(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	if _, err := writer.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestParsePlayerRejectsAmplifiedJSONShapes(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{
			name: "too deep",
			raw:  strings.Repeat("[", maxSaveJSONDepth+2) + "0" + strings.Repeat("]", maxSaveJSONDepth+2),
		},
		{
			name: "too many array items",
			raw:  `{"_player":{"_values":[` + strings.Repeat("0,", maxSaveJSONArrayItems) + "0]}}",
		},
		{
			name: "too many object fields",
			raw: func() string {
				var b strings.Builder
				b.WriteString(`{"_player":{`)
				for i := 0; i <= maxSaveJSONObjectField; i++ {
					if i > 0 {
						b.WriteByte(',')
					}
					fmt.Fprintf(&b, `"k%d":0`, i)
				}
				b.WriteString(`}}`)
				return b.String()
			}(),
		},
		{
			name: "string too long",
			raw:  `{"_player":{"_name":"` + strings.Repeat("x", maxSaveJSONStringBytes+1) + `"}}`,
		},
		{
			name: "escaped raw string too long",
			raw:  `{"_player":{"_name":"` + strings.Repeat(string([]byte{92})+"n", maxSaveJSONStringBytes) + `"}}`,
		},
		{
			name: "number too long",
			raw:  `{"_player":{"_profileId":` + strings.Repeat("9", maxSaveJSONNumberBytes+1) + `}}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, _, err := parsePlayer(gzipBytesForTest(t, []byte(test.raw)))
			if !errors.Is(err, ErrSaveFormat) {
				t.Fatalf("parsePlayer(%s) error = %v, want ErrSaveFormat", test.name, err)
			}
		})
	}
}

func TestParsePlayerAcceptsNormalSaveShape(t *testing.T) {
	payload := map[string]any{
		"version": 1,
		"_player": map[string]any{
			"_profileId": json.Number("20000000001"),
			"_name":      "Normal",
			"_characters": []any{
				map[string]any{"_masterId": 1, "_exp": 100},
			},
			"_memberCards": []any{
				map[string]any{"_masterId": 10, "_exp": 50},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	player, _, err := parsePlayer(gzipBytesForTest(t, raw))
	if err != nil {
		t.Fatalf("parsePlayer normal save: %v", err)
	}
	if player["_name"] != "Normal" {
		t.Fatalf("unexpected player: %+v", player)
	}
}

func TestMarshalSaveJSONAvoidsHTMLEscapingAndEnforcesLimit(t *testing.T) {
	player := map[string]any{"_profileId": json.Number("20000000001")}
	for i := 0; i < 7; i++ {
		player[fmt.Sprintf("_field%d", i)] = strings.Repeat("<", 1_000_000)
	}
	plain, err := marshalSaveJSON(player, maxSaveJSONBytes)
	if err != nil {
		t.Fatalf("marshal HTML-heavy player: %v", err)
	}
	if bytes.Contains(plain, []byte(`\u003c`)) {
		t.Fatal("save JSON still HTML-escapes < into larger escapes")
	}
	if len(plain) > 8<<20 {
		t.Fatalf("HTML-heavy save expanded to %d bytes", len(plain))
	}
	if _, err := decodeJSONObject(plain); err != nil {
		t.Fatalf("marshaled save is not decodable within bounds: %v", err)
	}

	huge := map[string]any{
		"_profileId": json.Number("20000000001"),
		"_payload":   strings.Repeat("a", maxSaveJSONBytes),
	}
	if _, err := marshalSaveJSON(huge, maxSaveJSONBytes); !errors.Is(err, ErrSaveFormat) {
		t.Fatalf("oversized serialized save error=%v, want ErrSaveFormat", err)
	}
}
