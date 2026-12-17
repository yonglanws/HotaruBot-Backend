package store

import (
	"errors"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

func TestBindingLinkLifecycle(t *testing.T) {
	ctx := t.Context()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	scope := model.RequestScope{Platform: "bot:0123456789abcdef0123456789ab", Sender: "one", Audience: "private"}
	b := model.Binding{Platform: scope.Platform, PlatformUserID: scope.Sender, Region: "jp", ProfileID: "123"}
	end := time.Now().Add(time.Minute)
	for _, key := range []string{"first", "next"} {
		if err := st.BeginBindingLink(ctx, scope, key, end); err != nil {
			t.Fatal(err)
		}
	}
	if started, err := st.BindingLinkStartedAt(ctx, scope); err != nil || time.Since(started) > time.Minute {
		t.Fatalf("started_at not recorded: %v err=%v", started, err)
	}
	if _, err := st.BindingLink(ctx, scope, "first"); !errors.Is(err, ErrNotFound) {
		t.Fatal("old link was not invalidated")
	}
	other := scope
	other.Sender = "two"
	if _, err := st.BindingLink(ctx, other, "next"); !errors.Is(err, ErrNotFound) {
		t.Fatal("wrong actor saw link")
	}
	if _, err := st.UpsertLinkedBinding(ctx, b, 5, "first"); !errors.Is(err, ErrNotFound) {
		t.Fatal("cancelled link created a bookmark")
	}
	created, err := st.UpsertLinkedBinding(ctx, b, 5, "next")
	if err != nil {
		t.Fatal(err)
	}
	results := []model.BindingLinkResult{{Region: b.Region, ProfileID: b.ProfileID, Status: "imported"}}
	if err := st.FinishBindingLink(ctx, scope, "next", results); err != nil {
		t.Fatal(err)
	}
	if state, _, err := st.BindingLinkLast(ctx, scope); err != nil || state != "completed" {
		t.Fatalf("completed state not recorded: state=%q err=%v", state, err)
	}
	if err := st.FinishBindingLink(ctx, scope, "next", nil); !errors.Is(err, ErrNotFound) {
		t.Fatal("completed link was writable")
	}
	got, err := st.BindingLink(ctx, scope, "next")
	if err != nil || got.State != "completed" || len(got.Results) != 1 || got.Results[0] != results[0] {
		t.Fatal("completion receipt was lost", err)
	}
	if err := st.BeginBindingLink(ctx, scope, "third", end); err != nil {
		t.Fatal(err)
	}
	scope.Region = b.Region
	if err := st.DeleteBinding(ctx, created.ID, &scope); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertLinkedBinding(ctx, b, 5, "third"); !errors.Is(err, ErrNotFound) {
		t.Fatal("late approval recreated a deleted binding")
	}
	if _, err := st.BindingLinkStartedAt(ctx, scope); !errors.Is(err, ErrNotFound) {
		t.Fatal("unbind must clear the pairing start timestamp")
	}
	if err := st.BeginBindingLink(ctx, scope, "past", time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.BindingLink(ctx, scope, "past"); !errors.Is(err, ErrNotFound) {
		t.Fatal("expired ticket accessible")
	}
	if err := st.PurgeBindingLinks(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := st.DB().QueryRow("SELECT count(*) FROM binding_links").Scan(&count); err != nil || count != 0 {
		t.Fatal("obsolete links not removed", err)
	}
}

func TestBindingLinkLastTreatsExpiredPendingAsExpired(t *testing.T) {
	ctx := t.Context()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	scope := model.RequestScope{Platform: "qq", Sender: "1000000001", Audience: "private"}
	if err := st.BeginBindingLink(ctx, scope, "past", time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	state, _, err := st.BindingLinkLast(ctx, scope)
	if err != nil || state != "expired" {
		t.Fatalf("state=%q err=%v, want expired", state, err)
	}
}

func TestCompleteBindingLinkRollsBackWhenTicketExpired(t *testing.T) {
	ctx := t.Context()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	scope := model.RequestScope{Platform: "qq", Sender: "1000000001", Audience: "private"}
	if err := st.BeginBindingLink(ctx, scope, "past", time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	commit := model.BindingLinkCommit{
		Result:        model.BindingLinkResult{Region: "tw", ProfileID: "20000000001", Status: "bound"},
		Binding:       model.Binding{Platform: scope.Platform, PlatformUserID: scope.Sender, Region: "tw", ProfileID: "20000000001"},
		ProofPlatform: scope.Platform,
	}
	if _, err := st.CompleteBindingLink(ctx, scope, "past", 5, []model.BindingLinkCommit{commit}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired completion error=%v, want ErrNotFound", err)
	}
	if rows, err := st.ListBindingsByRegion(ctx, scope.Platform, scope.Sender, "tw"); err != nil || len(rows) != 0 {
		t.Fatalf("expired completion left bindings: %+v err=%v", rows, err)
	}
}
