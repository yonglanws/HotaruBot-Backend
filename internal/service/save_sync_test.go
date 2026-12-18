package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/store"
)

func saveJSONDigest(t *testing.T, archive []byte) string {
	t.Helper()
	reader, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func saveArchive(t *testing.T, name string, cardID int) ([]byte, string) {
	t.Helper()
	archive := gzipJSON(t, map[string]any{
		"_player": map[string]any{
			"_profileId":   51,
			"_name":        name,
			"_memberCards": []any{map[string]any{"_masterId": cardID}},
		},
	})
	return archive, saveJSONDigest(t, archive)
}

func TestSaveVersionDetectsStaleAndAutoRefreshes(t *testing.T) {
	const profileID = "21111111111"
	firstGzip, firstDigest := saveArchive(t, "First", 101)
	secondGzip, secondDigest := saveArchive(t, "Second", 202)
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"public-player","name":"Public"}}`),
		saveGzip:    firstGzip,
	}
	grant := fixtureGrant(profileID, "51")
	grant.SaveVersion = firstDigest
	grant.UploadedAt = 1000
	svc := newFixtureService(t, testConfig(t), fake, fixtureVerifierFunc(func(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		if subject != grant.Subject {
			return model.SaveOwnerGrant{}, ErrProofRequired
		}
		return grant, nil
	}))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", profileID)
	if err != nil {
		t.Fatal(err)
	}

	summary, err := svc.ImportSave(ctx, binding.ID)
	if err != nil || summary.SHA256 != firstDigest || summary.Name != "First" {
		t.Fatalf("initial import: %+v err=%v", summary, err)
	}
	if fake.saveHits != 1 {
		t.Fatalf("initial import downloaded %d times", fake.saveHits)
	}
	access, err := svc.SaveAccess(ctx, binding.ID)
	if err != nil || access.Stale || access.SaveVersion != firstDigest || access.SnapshotVersion != 1 || access.ProofVersion != "fixture-1" {
		t.Fatalf("fresh save access: %+v err=%v", access, err)
	}
	st := svc.store.(*store.Store)
	readSource := func() (string, int64) {
		t.Helper()
		var version string
		var uploadedAt int64
		if err := st.DB().QueryRowContext(ctx, `SELECT source_version, source_uploaded_at FROM save_imports WHERE binding_id=?`, binding.ID).
			Scan(&version, &uploadedAt); err != nil {
			t.Fatal(err)
		}
		return version, uploadedAt
	}
	if version, uploadedAt := readSource(); version != firstDigest || uploadedAt != 1000 {
		t.Fatalf("stored source version=%q uploadedAt=%d", version, uploadedAt)
	}

	// The same holder uploaded new content: the proof stays valid but the
	// cached snapshot is now stale.
	fake.saveGzip = secondGzip
	grant.SaveVersion = secondDigest
	grant.UploadedAt = 2000
	access, err = svc.SaveAccess(ctx, binding.ID)
	if err != nil || !access.Stale || access.SaveVersion != secondDigest || access.SnapshotVersion != 1 {
		t.Fatalf("stale save access: %+v err=%v", access, err)
	}
	if fake.saveHits != 1 {
		t.Fatal("save-access downloaded a save")
	}
	if _, err := svc.SaveProgression(ctx, binding.ID, false, false); !errors.Is(err, ErrProofRequired) {
		t.Fatalf("stale progression was served: %v", err)
	}
	if fake.saveHits != 1 {
		t.Fatal("stale read downloaded a save without autoImport")
	}

	progression, err := svc.SaveProgression(ctx, binding.ID, false, true)
	if err != nil || progression.SHA256 != secondDigest || progression.SnapshotVersion != 2 ||
		len(progression.MemberCards) != 1 || progression.MemberCards[0].MasterID != 202 {
		t.Fatalf("auto-refreshed progression: %+v err=%v", progression, err)
	}
	if fake.saveHits != 2 {
		t.Fatalf("auto refresh downloaded %d times, want 2 total", fake.saveHits)
	}
	if version, uploadedAt := readSource(); version != secondDigest || uploadedAt != 2000 {
		t.Fatalf("refreshed source version=%q uploadedAt=%d", version, uploadedAt)
	}
	if _, err := svc.SaveProgression(ctx, binding.ID, false, true); err != nil {
		t.Fatal(err)
	}
	if fake.saveHits != 2 {
		t.Fatal("unchanged version was downloaded again")
	}
	access, err = svc.SaveAccess(ctx, binding.ID)
	if err != nil || access.Stale || access.SaveVersion != secondDigest || access.SnapshotVersion != 2 {
		t.Fatalf("refreshed save access: %+v err=%v", access, err)
	}
}

func TestSaveVersionAutoRefreshesOnInventoryAndDeck(t *testing.T) {
	const profileID = "21111111111"
	firstGzip, firstDigest := saveArchive(t, "First", 101)
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"public-player","name":"Public"}}`),
		saveGzip:    firstGzip,
	}
	grant := fixtureGrant(profileID, "51")
	grant.SaveVersion = firstDigest
	grant.UploadedAt = 1000
	svc := newFixtureService(t, testConfig(t), fake, fixtureVerifierFunc(func(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		if subject != grant.Subject {
			return model.SaveOwnerGrant{}, ErrProofRequired
		}
		return grant, nil
	}))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	groupCtx := WithRequestScope(t.Context(), model.RequestScope{
		Platform: fixtureBot, Sender: fixtureSender, Region: "tw", Audience: "group",
	})
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", profileID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, binding.ID); err != nil {
		t.Fatal(err)
	}
	if fake.saveHits != 1 {
		t.Fatalf("initial import downloaded %d times", fake.saveHits)
	}

	update := func(name string, cardID int, uploadedAt int64) string {
		t.Helper()
		archive, digest := saveArchive(t, name, cardID)
		fake.saveGzip = archive
		grant.SaveVersion = digest
		grant.UploadedAt = uploadedAt
		return digest
	}

	digest := update("Second", 202, 2000)
	inventory, err := svc.Inventory(ctx, binding.ID)
	if err != nil || inventory.SHA256 != digest || inventory.SnapshotVersion != 2 || fake.saveHits != 2 {
		t.Fatalf("inventory auto refresh: %+v err=%v hits=%d", inventory, err, fake.saveHits)
	}

	digest = update("Third", 303, 3000)
	job, err := svc.CreateDeckJob(ctx, binding.ID, 42, 0, "expert", nil)
	if err != nil || job.SnapshotVersion != 3 || job.SaveRevision.ProofVersion != "fixture-1" || fake.saveHits != 3 {
		t.Fatalf("private deck auto refresh: %+v err=%v hits=%d", job, err, fake.saveHits)
	}

	digest = update("Fourth", 404, 4000)
	groupJob, err := svc.CreateDeckJob(groupCtx, binding.ID, 42, 0, "expert", nil)
	if err != nil || groupJob.SnapshotVersion != 4 || fake.saveHits != 4 {
		t.Fatalf("group deck auto refresh: %+v err=%v hits=%d", groupJob, err, fake.saveHits)
	}

	// Once the save changes again, an old pinned job is no longer current and
	// must not be served or downloaded implicitly by lookup.
	digest = update("Fifth", 505, 5000)
	if _, err := svc.DeckJob(ctx, groupJob.ID); !errors.Is(err, ErrProofRequired) {
		t.Fatalf("stale deck job was served: %v", err)
	}
	if fake.saveHits != 4 {
		t.Fatal("deck job lookup downloaded a save")
	}
	job, err = svc.CreateDeckJob(ctx, binding.ID, 42, 0, "expert", nil)
	if err != nil || job.SnapshotVersion != 5 || fake.saveHits != 5 {
		t.Fatalf("next deck job did not refresh: %+v err=%v hits=%d", job, err, fake.saveHits)
	}
	access, err := svc.SaveAccess(ctx, binding.ID)
	if err != nil || access.Stale || access.SaveVersion != digest || access.SnapshotVersion != 5 {
		t.Fatalf("deck refreshed access: %+v err=%v", access, err)
	}
}

func TestStaleInventoryDoesNotDoubleVerify(t *testing.T) {
	const profileID = "21111111111"
	firstGzip, firstDigest := saveArchive(t, "First", 101)
	secondGzip, secondDigest := saveArchive(t, "Second", 202)
	fake := &fakeProvider{saveGzip: firstGzip}
	grant := fixtureGrant(profileID, "51")
	grant.SaveVersion = firstDigest
	var calls int
	svc := newFixtureService(t, testConfig(t), fake, fixtureVerifierFunc(func(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		calls++
		if subject != grant.Subject {
			return model.SaveOwnerGrant{}, ErrProofRequired
		}
		return grant, nil
	}))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", profileID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, binding.ID); err != nil {
		t.Fatal(err)
	}
	calls = 0
	fake.saveGzip = secondGzip
	grant.SaveVersion = secondDigest
	summary, err := svc.Inventory(ctx, binding.ID)
	if err != nil || summary.SHA256 != secondDigest || summary.SnapshotVersion != 2 || fake.saveHits != 2 {
		t.Fatalf("stale inventory refresh: %+v err=%v hits=%d", summary, err, fake.saveHits)
	}
	// authorizeSave + singleflight pre-download + singleflight post-download +
	// readInventory's final snapshot check: four verifier calls, no duplicate
	// pre-read verification.
	if calls != 4 {
		t.Fatalf("stale inventory verify-owner calls = %d, want 4", calls)
	}
}

func TestSaveUploadedAtDoesNotInvalidateSnapshot(t *testing.T) {
	const profileID = "21111111111"
	firstGzip, firstDigest := saveArchive(t, "First", 101)
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"public-player","name":"Public"}}`),
		saveGzip:    firstGzip,
	}
	grant := fixtureGrant(profileID, "51")
	grant.SaveVersion = firstDigest
	grant.UploadedAt = 1000
	svc := newFixtureService(t, testConfig(t), fake, fixtureVerifierFunc(func(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		if subject != grant.Subject {
			return model.SaveOwnerGrant{}, ErrProofRequired
		}
		return grant, nil
	}))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", profileID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, binding.ID); err != nil {
		t.Fatal(err)
	}
	if fake.saveHits != 1 {
		t.Fatalf("initial import downloaded %d times", fake.saveHits)
	}

	// uploadedAt is diagnostic: the same content hash stays fresh even if the
	// verifier reports a different timestamp.
	grant.UploadedAt = 9999
	access, err := svc.SaveAccess(ctx, binding.ID)
	if err != nil || access.Stale || access.SaveVersion != firstDigest || access.SnapshotVersion != 1 {
		t.Fatalf("save access: %+v err=%v", access, err)
	}
	progression, err := svc.SaveProgression(ctx, binding.ID, false, false)
	if err != nil || progression.SHA256 != firstDigest || fake.saveHits != 1 {
		t.Fatalf("same version progression: %+v err=%v hits=%d", progression, err, fake.saveHits)
	}
}

func TestSaveVersionMismatchIsRejected(t *testing.T) {
	const profileID = "21111111111"
	firstGzip, firstDigest := saveArchive(t, "First", 101)
	secondGzip, _ := saveArchive(t, "Second", 202)
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"public-player","name":"Public"}}`),
		saveGzip:    firstGzip,
	}
	grant := fixtureGrant(profileID, "51")
	grant.SaveVersion = firstDigest
	grant.UploadedAt = 1000
	svc := newFixtureService(t, testConfig(t), fake, fixtureVerifierFunc(func(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		if subject != grant.Subject {
			return model.SaveOwnerGrant{}, ErrProofRequired
		}
		return grant, nil
	}))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", profileID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportSave(ctx, binding.ID); err != nil {
		t.Fatal(err)
	}

	fake.saveGzip = secondGzip
	grant.SaveVersion = strings.Repeat("a", 64)
	grant.UploadedAt = 2000
	if _, err := svc.ImportSave(ctx, binding.ID); !errors.Is(err, ErrProofRequired) {
		t.Fatalf("version mismatch was imported: %v", err)
	}
	access, err := svc.SaveAccess(ctx, binding.ID)
	if err != nil || !access.Stale || access.SnapshotVersion != 1 {
		t.Fatalf("mismatched import replaced the snapshot: %+v err=%v", access, err)
	}
	var version int64
	var sourceVersion string
	st := svc.store.(*store.Store)
	if err := st.DB().QueryRowContext(ctx, `SELECT snapshot_version, source_version FROM save_imports WHERE binding_id=?`, binding.ID).
		Scan(&version, &sourceVersion); err != nil || version != 1 || sourceVersion != firstDigest {
		t.Fatalf("stored snapshot version=%d source=%q err=%v", version, sourceVersion, err)
	}
}

func TestImportSaveSingleflightSurvivesFirstWaiterCancel(t *testing.T) {
	const profileID = "21111111111"
	firstGzip, firstDigest := saveArchive(t, "SharedSave", 101)
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"public-player","name":"Public"}}`),
		saveHook: func(ctx context.Context, _, _ string) ([]byte, error) {
			startedOnce.Do(func() { close(started) })
			select {
			case <-release:
				return firstGzip, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}
	grant := fixtureGrant(profileID, "51")
	grant.SaveVersion = firstDigest
	grant.UploadedAt = 1000
	svc := newFixtureService(t, testConfig(t), fake, fixtureVerifierFunc(func(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		if subject != grant.Subject {
			return model.SaveOwnerGrant{}, ErrProofRequired
		}
		return grant, nil
	}))
	baseCtx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(baseCtx, fixtureBot, fixtureSender, "tw", profileID)
	if err != nil {
		t.Fatal(err)
	}

	firstCtx, cancelFirst := context.WithCancel(baseCtx)
	firstErrCh := make(chan error, 1)
	go func() {
		_, err := svc.ImportSave(firstCtx, binding.ID)
		firstErrCh <- err
	}()
	<-started

	secondResCh := make(chan error, 1)
	go func() {
		snap, err := svc.ImportSave(baseCtx, binding.ID)
		if err == nil && snap.BindingID != binding.ID {
			err = errors.New("unexpected binding id")
		}
		secondResCh <- err
	}()

	cancelFirst()
	if err := <-firstErrCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled error for first waiter, got %v", err)
	}
	close(release)
	if err := <-secondResCh; err != nil {
		t.Fatalf("second waiter failed after first waiter canceled: %v", err)
	}
}

func TestImportSaveFlightCancelsWhenLastWaiterLeaves(t *testing.T) {
	const profileID = "21111111111"
	_, digest := saveArchive(t, "CancelFlight", 101)
	started := make(chan struct{})
	canceled := make(chan struct{})
	var startedOnce, canceledOnce sync.Once
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"public-player","name":"Public"}}`),
		saveHook: func(ctx context.Context, _, _ string) ([]byte, error) {
			startedOnce.Do(func() { close(started) })
			<-ctx.Done()
			canceledOnce.Do(func() { close(canceled) })
			return nil, ctx.Err()
		},
	}
	grant := fixtureGrant(profileID, "51")
	grant.SaveVersion = digest
	grant.UploadedAt = 1000
	svc := newFixtureService(t, testConfig(t), fake, fixtureVerifierFunc(func(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		if subject != grant.Subject {
			return model.SaveOwnerGrant{}, ErrProofRequired
		}
		return grant, nil
	}))
	baseCtx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(baseCtx, fixtureBot, fixtureSender, "tw", profileID)
	if err != nil {
		t.Fatal(err)
	}
	callerCtx, cancel := context.WithCancel(baseCtx)
	errCh := make(chan error, 1)
	go func() {
		_, err := svc.ImportSave(callerCtx, binding.ID)
		errCh <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("save download did not start")
	}
	cancel()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("save download was not canceled after the last waiter left")
	}
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ImportSave returned %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ImportSave did not return after cancellation")
	}
}

func TestServiceCloseWaitsForSharedFlight(t *testing.T) {
	const profileID = "21111111111"
	archive, digest := saveArchive(t, "CloseWait", 101)
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	fake := &fakeProvider{
		profileJSON: []byte(`{"playerProfile":{"id":"public-player","name":"Public"}}`),
		saveHook: func(_ context.Context, _, _ string) ([]byte, error) {
			startedOnce.Do(func() { close(started) })
			<-release
			return archive, nil
		},
	}
	grant := fixtureGrant(profileID, "51")
	grant.SaveVersion = digest
	grant.UploadedAt = 1000
	svc := newFixtureService(t, testConfig(t), fake, fixtureVerifierFunc(func(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
		if subject != grant.Subject {
			return model.SaveOwnerGrant{}, ErrProofRequired
		}
		return grant, nil
	}))
	ctx := WithRequestScope(t.Context(), fixtureScope)
	binding, err := svc.CreateBinding(ctx, fixtureBot, fixtureSender, "tw", profileID)
	if err != nil {
		t.Fatal(err)
	}
	flightDone := make(chan error, 1)
	go func() {
		_, err := svc.ImportSave(ctx, binding.ID)
		flightDone <- err
	}()
	<-started

	closed := make(chan struct{})
	go func() {
		svc.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("Service.Close returned while a shared flight was still running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Service.Close did not return after the shared flight ended")
	}
	select {
	case <-flightDone:
	case <-time.After(2 * time.Second):
		t.Fatal("shared flight caller did not return after close")
	}
}
