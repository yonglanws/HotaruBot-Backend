package service

import (
	"errors"
	"strings"
	"testing"
)

func TestDeckGoalValidationBoundsTree(t *testing.T) {
	valid := []string{
		`{}`,
		`{"kind":"score","musicIds":[1,2,3],"nested":{"x":[true,false,null,1.5]}}`,
		`{"x":[` + repeatJSON("0", maxDeckGoalArrayItems) + `]}`,
		strings.Repeat(`{"a":`, 12) + `0` + strings.Repeat(`}`, 12),
	}
	for _, raw := range valid {
		if err := validateDeckGoalJSON([]byte(raw)); err != nil {
			t.Fatalf("valid goal rejected: %.60s: %v", raw, err)
		}
	}

	invalid := map[string]string{
		"array root":      `[]`,
		"string root":     `"score"`,
		"null root":       `null`,
		"number root":     `12`,
		"truncated":       `{"kind":`,
		"trailing":        `{}{}`,
		"too many items":  `{"x":[` + repeatJSON("0", maxDeckGoalArrayItems+1) + `]}`,
		"too deep":        strings.Repeat(`{"a":`, maxDeckGoalDepth+2) + `0` + strings.Repeat(`}`, maxDeckGoalDepth+2),
		"too long string": `{"s":"` + strings.Repeat("x", maxDeckGoalStringBytes+1) + `"}`,
		"too long number": `{"n":` + strings.Repeat("9", maxDeckGoalNumberBytes+1) + `}`,
	}
	for name, raw := range invalid {
		if err := validateDeckGoalJSON([]byte(raw)); err == nil {
			t.Fatalf("%s: invalid goal accepted", name)
		}
	}
	if err := validateDeckGoalJSON([]byte(`[]`)); !errors.Is(err, errDeckGoalNotObject) {
		t.Fatalf("array root error = %v, want errDeckGoalNotObject", err)
	}

	var tooManyFields strings.Builder
	tooManyFields.WriteString(`{"`)
	for i := 0; i <= maxDeckGoalObjectFields; i++ {
		if i > 0 {
			tooManyFields.WriteString(`,"`)
		}
		tooManyFields.WriteString("k")
		tooManyFields.WriteByte('"')
		tooManyFields.WriteString(`:0`)
	}
	tooManyFields.WriteByte('}')
	if err := validateDeckGoalJSON([]byte(tooManyFields.String())); err == nil {
		t.Fatal("object with too many fields was accepted")
	}
}
