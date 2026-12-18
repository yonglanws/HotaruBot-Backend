package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestProfilesRejectsMoreThanHundredUniqueIDs(t *testing.T) {
	svc, _ := newTestService(t, &fakeProvider{})
	ids := make([]string, 0, 101)
	for i := 1; i <= 101; i++ {
		ids = append(ids, fmt.Sprintf("2111000%04d", i))
	}
	_, err := svc.Profiles(context.Background(), "tw", ids)
	var validation *ValidationError
	if !errors.As(err, &validation) || validation.Field != "accountIds" {
		t.Fatalf("101 unique IDs: err=%v, want accountIds validation error", err)
	}
}
