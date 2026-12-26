package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func decodeFuzzObjectUseNumber(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

func FuzzClampDeckTimeLimitPreservesFieldsAndBounds(f *testing.F) {
	seeds := []string{
		``,
		`{}`,
		`{"timeLimitMs":500}`,
		`{"timeLimitMs":" 2500 "}`,
		`{"n":9007199254740993,"timeLimitMs":9007199254740993}`,
		`{"n":-9223372036854775808,"timeLimitMs":-1e400}`,
		`{"timeLimitMs":1e400,"other":"1e400","list":[9007199254740993,1.25e5]}`,
		`{"timeLimitMs":0}`,
		`{"timeLimitMs":null}`,
		`{"timeLimitMs":true}`,
		`{"timeLimitMs":"abc"}`,
		`{"timeLimitMs":1500.99}`,
		`{"timeLimitMs":"1e3"}`,
		`{"timeLimitMs":NaN}`,
		`{"a":"</script><x>","html":"<>&"}`,
		`[1,2,3]`,
		`null`,
		`"str"`,
		`{"a":`,
		`{"timeLimitMs":"NaN"}`,
		`{"timeLimitMs":"+Inf"}`,
		`{"timeLimitMs":"-Inf"}`,
		`{"timeLimitMs":"9223372036854775807"}`,
		`{"timeLimitMs":"-9223372036854775808"}`,
	}
	for _, s := range seeds {
		f.Add(s, false)
		f.Add(s, true)
	}
	f.Fuzz(func(t *testing.T, raw string, forceAllMax bool) {
		goal := json.RawMessage(raw)
		out, err := clampDeckTimeLimit(goal, forceAllMax)
		if err != nil {
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("expected ValidationError, got %T: %v", err, err)
			}
			if out != nil {
				t.Fatalf("non-nil output on error: %s", out)
			}
			return
		}
		if !json.Valid(out) {
			t.Fatalf("output is not valid JSON: %q", out)
		}
		if len(out) > maxDeckGoalBytes {
			t.Fatalf("output exceeds maxDeckGoalBytes: %d", len(out))
		}
		outMap, derr := decodeFuzzObjectUseNumber(out)
		if derr != nil {
			t.Fatalf("decode output map: %v", derr)
		}
		limitNum, ok := outMap["timeLimitMs"].(json.Number)
		if !ok {
			t.Fatalf("timeLimitMs missing or not number: %#v", outMap["timeLimitMs"])
		}
		iv, ierr := strconv.Atoi(limitNum.String())
		if ierr != nil || iv < minDeckTimeLimitMs || iv > maxDeckTimeLimitMs {
			t.Fatalf("clamped timeLimitMs out of range: %q", limitNum.String())
		}
		if forceAllMax {
			if rp, _ := outMap["rosterPreset"].(string); rp != "allMax" {
				t.Fatalf("forceAllMax did not set rosterPreset=allMax: %#v", outMap["rosterPreset"])
			}
		}
		// Non-target fields from a valid JSON object must survive unchanged
		// (including integers larger than 2^53 via json.Number precision).
		if inMap, ierr := decodeFuzzObjectUseNumber(goal); ierr == nil {
			for k, v := range inMap {
				if k == "timeLimitMs" || (forceAllMax && k == "rosterPreset") {
					continue
				}
				if !reflect.DeepEqual(outMap[k], v) {
					t.Fatalf("unrelated field %q mutated: in=%#v out=%#v", k, v, outMap[k])
				}
			}
			if _, had := inMap["timeLimitMs"]; !had {
				// Absent timeLimitMs defaults to maxDeckTimeLimitMs.
				if iv != maxDeckTimeLimitMs {
					t.Fatalf("absent timeLimitMs default got %d, want %d", iv, maxDeckTimeLimitMs)
				}
			}
		}
	})
}

func FuzzParseClampedTimeLimitBoundsAndMonotonic(f *testing.F) {
	seeds := []string{
		"", "0", "-0", "-1", "999", "1000", "1001", "10000", "10001", "10000.5", "1999.7",
		"1e3", "1e4", "1e5", "1e-5", "1e400", "-1e400", "1e309", "NaN", "+Inf", "-Inf", "Infinity",
		" 2500 ", "9007199254740993", "-9223372036854775808", "9223372036854775807",
		"abc", "0x10", "10ms", "1_000", "００１", "\x00", "+500", "1e+4", "1E4",
	}
	for _, s := range seeds {
		f.Add(s, "10000")
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		// First: single-string output domain and no panics.
		ra, oka := parseClampedTimeLimit(strings.TrimSpace(a))
		if oka && (ra < minDeckTimeLimitMs || ra > maxDeckTimeLimitMs) {
			t.Fatalf("out of range result %d for %q", ra, a)
		}
		// Second: monotonicity over plain decimal numeric strings (no underscores).
		if strings.Contains(a, "_") || strings.Contains(b, "_") {
			return
		}
		fa, ea := strconv.ParseFloat(strings.TrimSpace(a), 64)
		fb, eb := strconv.ParseFloat(strings.TrimSpace(b), 64)
		if ea != nil || eb != nil {
			return
		}
		if fa != fa || fb != fb { // NaN inputs are rejected by domain rule anyway.
			return
		}
		if fa > fb {
			return
		}
		rb, okb := parseClampedTimeLimit(strings.TrimSpace(b))
		if oka && okb && ra > rb {
			t.Fatalf("non-monotonic clamp: a=%q (f=%v)->%d > b=%q (f=%v)->%d", a, fa, ra, b, fb, rb)
		}
	})
}
