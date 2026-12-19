package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

func TestGroupProgressionRejectsRefreshAndAutoImport(t *testing.T) {
	const profileID = "21111111111"
	firstGzip, firstDigest := saveArchive(t, "First", 101)
	secondGzip, secondDigest := saveArchive(t, "Second", 202)
	fake := &fakeProvider{saveGzip: firstGzip}
	grant := fixtureGrant(profileID, "51")
	grant.SaveVersion = firstDigest
	svc := newFixtureService(t, testConfig(t), fake, fixtureVerifierFunc(func(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		if subject != grant.Subject {
			return model.SaveOwnerGrant{}, ErrProofRequired
		}
		return grant, nil
	}))
	privateCtx := WithRequestScope(t.Context(), fixtureScope)
	groupCtx := WithRequestScope(t.Context(), model.RequestScope{
		Platform: fixtureBot, Sender: fixtureSender, Region: "tw", Audience: "group",
	})
	binding, err := svc.CreateBinding(privateCtx, fixtureBot, fixtureSender, "tw", profileID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(privateCtx, binding.ID); err != nil {
		t.Fatal(err)
	}
	// Read-only group access to the current snapshot remains allowed.
	if _, err := svc.SaveProgression(groupCtx, binding.ID, false, false); err != nil {
		t.Fatalf("group read-only progression: %v", err)
	}
	fake.saveGzip = secondGzip
	grant.SaveVersion = secondDigest
	for _, tc := range []struct{ refresh, auto bool }{{true, false}, {false, true}, {true, true}} {
		if _, err := svc.SaveProgression(groupCtx, binding.ID, tc.refresh, tc.auto); !errors.Is(err, ErrProofRequired) {
			t.Fatalf("group progression refresh=%v auto=%v: err=%v, want ErrProofRequired", tc.refresh, tc.auto, err)
		}
	}
	if fake.saveHits != 1 {
		t.Fatalf("group progression downloaded save %d times, want 1", fake.saveHits)
	}
}

func TestDeckCatalogMapsWorkerTimeoutAndInvalidURL(t *testing.T) {
	hanging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer hanging.Close()
	cfg := testConfig(t)
	cfg.HaneokaWorkerURL = hanging.URL
	svc := newTestServiceWithConfig(t, cfg, &fakeProvider{})
	svc.worker.Timeout = 25 * time.Millisecond
	_, err := svc.DeckCatalog(t.Context(), "tw")
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusGatewayTimeout || upstreamErr.Code != "worker_timeout" {
		t.Fatalf("timeout catalog error = %#v (%v), want 504 worker_timeout", upstreamErr, err)
	}

	badCfg := testConfig(t)
	badCfg.HaneokaWorkerURL = "http://[::1"
	badSvc := newTestServiceWithConfig(t, badCfg, &fakeProvider{})
	_, err = badSvc.DeckCatalog(t.Context(), "tw")
	upstreamErr = nil
	if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusBadGateway || upstreamErr.Code != "invalid_worker_url" {
		t.Fatalf("invalid URL catalog error = %#v (%v), want 502 invalid_worker_url", upstreamErr, err)
	}
}

func TestArenaPlayerRejectsExcessiveWindowRowsBeforeNormalizing(t *testing.T) {
	var rows strings.Builder
	rows.WriteString(`{"region":"tw","seasonId":"2","bandId":"1","start":1,"end":100,"maxRank":100,"observedAtMs":1000,"rows":[`)
	for i := 0; i < maxArenaWindowRows+1; i++ {
		if i > 0 {
			rows.WriteByte(',')
		}
		rows.WriteString(arenaRowJSON((i%99)+1, 1000, "21111111111", "p"))
	}
	rows.WriteString(`]}`)
	lookup := &fakeArenaLookup{
		searchJSON: `{"region":"tw","seasonId":"2","bandId":"1","profileId":"21111111111","observedAtMs":1000,"row":` +
			arenaRowJSON(50, 950, "21111111111", "self") + `}`,
		windowJSON: rows.String(),
	}
	svc, _ := newTestService(t, &fakeProvider{})
	svc.SetArenaLookup(lookup)
	_, err := svc.ArenaPlayer(context.Background(), "tw", 2, 1, "21111111111", 49)
	var upstreamErr *upstream.Error
	if !errors.As(err, &upstreamErr) || upstreamErr.Code != "arena_lookup_invalid_response" {
		t.Fatalf("excessive arena rows err = %#v (%v), want arena_lookup_invalid_response", upstreamErr, err)
	}
}
