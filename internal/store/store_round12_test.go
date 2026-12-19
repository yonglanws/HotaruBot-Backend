package store

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/secret"
)

func TestEncryptPlaintextSummariesMigratesAcrossBatches(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "ournotes.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	const total = 135 // > one 128-row migration batch
	const platform = "bot:0123456789abcdef0123456789ab"
	ids := make([]int64, 0, total)
	for i := 0; i < total; i++ {
		binding, err := st.UpsertBinding(ctx, model.Binding{
			Platform: platform, PlatformUserID: fmt.Sprintf("sender-%03d", i), Region: "tw",
			ProfileID: fmt.Sprintf("2111%07d", i),
		})
		if err != nil {
			t.Fatal(err)
		}
		subject := model.SaveOwnerSubject{AppID: "fixture-app", Platform: platform, Sender: fmt.Sprintf("sender-%03d", i),
			Region: "tw", ProfileID: binding.ProfileID}
		snapshot := model.SaveSnapshot{BindingID: binding.ID, Generation: binding.Generation,
			Grant: model.SaveOwnerGrant{Subject: subject, DownloadAccountID: "12345678901", ProofVersion: "fixture-1"}}
		summary := model.InventorySummary{AccountID: "12345678901", Name: fmt.Sprintf("Player %03d", i), SHA256: "first", ImportedAt: time.Now().UTC()}
		if snapshot.Version, err = st.UpsertSaveImport(ctx, snapshot, 0, []byte{1}, summary); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, binding.ID)
	}

	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	box, err := secret.New(key, "")
	if err != nil {
		t.Fatal(err)
	}
	st.SetSummaryCipher(box)
	migrated, err := st.EncryptPlaintextSummaries(ctx)
	if err != nil || migrated != total {
		t.Fatalf("migrated=%d err=%v, want %d", migrated, err, total)
	}
	var plaintext int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM save_imports
WHERE summary_json NOT LIKE 'enc:v1:%'`).Scan(&plaintext); err != nil {
		t.Fatal(err)
	}
	if plaintext != 0 {
		t.Fatalf("plaintext summaries left after migration: %d", plaintext)
	}
	var stored string
	if err := st.DB().QueryRowContext(ctx, `SELECT summary_json FROM save_imports WHERE binding_id=?`, ids[0]).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored, encryptedSummaryPrefix) || strings.Contains(stored, "Player 000") {
		t.Fatalf("first summary was not encrypted: %q", stored[:min(len(stored), 24)])
	}
	if again, err := st.EncryptPlaintextSummaries(ctx); err != nil || again != 0 {
		t.Fatalf("second migration count=%d err=%v", again, err)
	}
}
