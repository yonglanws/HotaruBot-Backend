package model

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRound15InferRegionRequiresDigits(t *testing.T) {
	valid := []struct{ in, want string }{
		{"20000000001", "tw"},
		{"#31111111111", "en"},
		{" 41111111111 ", "kr"},
	}
	for _, tc := range valid {
		got, ok := InferRegion(tc.in)
		if !ok || got != tc.want {
			t.Fatalf("InferRegion(%q) = (%q,%v), want (%q,true)", tc.in, got, ok, tc.want)
		}
	}
	invalid := []string{
		"2abcdefghij", "2!!!!!!aaaa", "3 111111111", "11111111111", "00000000000",
		"2000000000", "200000000001", "", "#", "2abcdefghij",
	}
	if got, ok := InferRegion("20000000001\n"); !ok || got != "tw" {
		t.Fatalf("InferRegion should trim surrounding whitespace: got (%q,%v)", got, ok)
	}
	for _, in := range invalid {
		if got, ok := InferRegion(in); ok {
			t.Fatalf("InferRegion(%q) unexpectedly succeeded with region %q", in, got)
		}
	}
}

func TestRound15ValidSenderIDRejectsURLDelimiters(t *testing.T) {
	valid := []string{"123456789", "openid-abc_123", "user.name@host", "Bot~Sender"}
	for _, s := range valid {
		if !ValidSenderID(s) {
			t.Fatalf("ValidSenderID(%q) = false, want true", s)
		}
	}
	invalid := []string{
		"", "default", ".", "..", "a/b", `a\b`, "abc%2fdef", "%2e%2e", "a?b", "a#b",
		" a", "a ", "a,b", "a\x00b", "a\nb", strings.Repeat("x", 129),
	}
	for _, s := range invalid {
		if ValidSenderID(s) {
			t.Fatalf("ValidSenderID(%q) = true, want false", s)
		}
	}
}

func TestRound15FlexibleInt64Boundaries(t *testing.T) {
	var v FlexibleInt64
	cases := []struct {
		raw  string
		want int64
		ok   bool
	}{
		{`123`, 123, true},
		{`" 456 "`, 456, true},
		{`"9223372036854775807"`, 9223372036854775807, true},
		{`"-9223372036854775808"`, -9223372036854775808, true},
		{`null`, 0, true},
		{`"9223372036854775808"`, 0, false},
		{`"1.5"`, 0, false},
		{`1.5`, 0, false},
		{`""`, 0, false},
	}
	for _, tc := range cases {
		v = 42
		err := json.Unmarshal([]byte(tc.raw), &v)
		if tc.ok {
			if err != nil || int64(v) != tc.want {
				t.Fatalf("UnmarshalJSON(%s): v=%d err=%v, want %d", tc.raw, v, err, tc.want)
			}
		} else {
			if err == nil {
				t.Fatalf("UnmarshalJSON(%s) unexpectedly succeeded", tc.raw)
			}
			if int64(v) != 42 {
				t.Fatalf("failed UnmarshalJSON(%s) mutated receiver to %d", tc.raw, v)
			}
		}
	}
	b, err := json.Marshal(FlexibleInt64(9223372036854775807))
	if err != nil || string(b) != "9223372036854775807" {
		t.Fatalf("MarshalJSON = %s, %v", string(b), err)
	}
}

func TestRound15RegionAndProfileValidation(t *testing.T) {
	for in, want := range map[string]string{"TW": "tw", " jp ": "jp", "en": "en", "kr": "kr"} {
		r, ok := NormalizeRegion(in)
		if !ok || r != want {
			t.Fatalf("NormalizeRegion(%q) = (%q,%v)", in, r, ok)
		}
	}
	for _, bad := range []string{"cn", "asia", "", "us"} {
		if _, ok := NormalizeRegion(bad); ok {
			t.Fatalf("NormalizeRegion(%q) unexpectedly valid", bad)
		}
	}
	cases := []struct {
		region, id string
		ok         bool
	}{
		{"tw", "21111111111", true}, {"tw", "31111111111", false}, {"tw", "2111111111", false},
		{"en", "31111111111", true}, {"kr", "41111111111", true},
		{"jp", "1", true}, {"jp", "9223372036854775807", true}, {"jp", "9223372036854775808", false},
		{"jp", "0123456789012345678", false}, {"us", "21111111111", false},
	}
	for _, tc := range cases {
		if got := ValidateProfileID(tc.region, tc.id); got != tc.ok {
			t.Fatalf("ValidateProfileID(%q,%q) = %v, want %v", tc.region, tc.id, got, tc.ok)
		}
	}
	for _, good := range []string{"abc-123_X~", "player.1"} {
		if !ValidPlayerID(good) {
			t.Fatalf("ValidPlayerID(%q) = false", good)
		}
	}
	for _, bad := range []string{"a..b", "..", ".", "%2f", "a/b", `a\b`, "", strings.Repeat("a", 129)} {
		if ValidPlayerID(bad) {
			t.Fatalf("ValidPlayerID(%q) = true", bad)
		}
	}
}

func TestRound15RequestScopeAndIdentitySemantics(t *testing.T) {
	const hexBot = "bot:0123456789abcdef0123456789ab"
	sc := RequestScope{Platform: "qq", Sender: "12345", Region: "tw", Audience: "private"}
	if !sc.Valid() || !sc.Private() || !sc.Deck() || !sc.DeckLookup() {
		t.Fatal("valid private scoped RequestScope rejected")
	}
	sc.Audience = "group"
	if sc.Private() || !sc.Deck() || !sc.DeckLookup() {
		t.Fatal("group RequestScope methods mismatch")
	}
	sc.Region = ""
	if !sc.DeckLookup() || sc.Deck() {
		t.Fatal("regionless group scope should allow DeckLookup only")
	}
	sc = RequestScope{Platform: hexBot, Sender: "abc", Region: "", Audience: "public"}
	if !sc.Valid() || sc.DeckLookup() || sc.Private() {
		t.Fatal("public scope should be valid but not DeckLookup")
	}
	for _, bad := range []string{"bot:xyz", "BOT:0123456789abcdef0123456789ab", "bot:0123456789abcdef0123456789a"} {
		s := RequestScope{Platform: bad, Sender: "abc"}
		if s.Valid() {
			t.Fatalf("bad platform %q accepted", bad)
		}
	}
	sUpper := RequestScope{Platform: "qq", Sender: "a", Region: "TW"}
	if sUpper.Valid() {
		t.Fatal("non-normalized uppercase Region must fail RequestScope.Valid")
	}

	g1 := SaveOwnerGrant{Subject: SaveOwnerSubject{AppID: "app", Platform: "qq", Sender: "u", Region: "tw", ProfileID: "21111111111"}, DownloadAccountID: "d", ProofVersion: "p", SaveVersion: "s", UploadedAt: 10}
	g2 := g1
	g2.UploadedAt = 999
	if !g1.SameIdentity(g2) {
		t.Fatal("UploadedAt diagnostic change must not change grant identity")
	}
	g2.SaveVersion = "s2"
	if g1.SameIdentity(g2) {
		t.Fatal("SaveVersion change must change grant identity")
	}
	snap1 := SaveSnapshot{BindingID: 1, Generation: 2, Grant: g1, Version: 3, SourceVersion: "s"}
	snap2 := snap1
	snap2.Grant.UploadedAt = time.Now().UnixMilli()
	if !snap1.Same(snap2) {
		t.Fatal("UploadedAt change must not change snapshot selector")
	}
	snap2.SourceVersion = "other"
	if snap1.Same(snap2) {
		t.Fatal("SourceVersion change must change snapshot selector")
	}
}
