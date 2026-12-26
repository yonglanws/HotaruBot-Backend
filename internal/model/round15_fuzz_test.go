package model

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzRegionInferAndSenderValidation(f *testing.F) {
	seeds := []string{
		"", "2", "20000000001", "30000000001", "40000000001", "#20000000001", " #20000000001 ",
		"2100000000a", "200000000011", "10000000001", "00000000001", "２０００００００００１",
		"tw", "TW", " jp ", "jp\n", "en", "kr", "xx",
		"user_1", "default", ".", "..", "a/b", "a\\b", "a%b", "a?b", "a#b", "a,b",
		" leading", "trailing ", "a\tb", "a\x00b", string([]byte{0xff, 0xfe}),
		"openid-0123456789abcdef", strings.Repeat("a", 128), strings.Repeat("a", 129),
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		// ValidSenderID invariants.
		if ok := ValidSenderID(s); ok {
			if s == "" || s == "default" || len(s) > 128 || !utf8.ValidString(s) || strings.TrimSpace(s) != s {
				t.Fatalf("ValidSenderID accepted invalid base string %q", s)
			}
			if strings.ContainsAny(s, "/\\%?#,") {
				t.Fatalf("ValidSenderID accepted forbidden char in %q", s)
			}
			for _, r := range s {
				if r < 0x20 || r == 0x7f {
					t.Fatalf("ValidSenderID accepted ASCII control %q in %q", r, s)
				}
			}
		}

		// InferRegion invariants + cross-check with ValidateProfileID.
		region, ok := InferRegion(s)
		if !ok {
			if region != "" {
				t.Fatalf("InferRegion non-empty region on false: %q", region)
			}
			return
		}
		if region != "tw" && region != "en" && region != "kr" {
			t.Fatalf("InferRegion unexpected region %q", region)
		}
		clean := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "#"))
		if len(clean) != 11 {
			t.Fatalf("InferRegion accepted non-11-byte id %q", clean)
		}
		if !ValidateProfileID(region, clean) {
			t.Fatalf("InferRegion result inconsistent with ValidateProfileID: region=%q id=%q", region, clean)
		}

		// NormalizeRegion idempotence.
		if norm, nok := NormalizeRegion(s); nok {
			if norm != strings.ToLower(strings.TrimSpace(s)) || !ValidRegion(norm) {
				t.Fatalf("NormalizeRegion bad result %q for %q", norm, s)
			}
			if norm2, ok2 := NormalizeRegion(norm); !ok2 || norm2 != norm {
				t.Fatalf("NormalizeRegion not idempotent for %q", s)
			}
		}
	})
}
