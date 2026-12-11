package store

import (
	"context"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
)

func TestCloudMemoryStoreBindingRoundTripSharesPool(t *testing.T) {
	for _, tc := range []struct{ name, dsn string }{
		{"memory", ":memory:"},
		{"memory URI", "file:cloud-contract?mode=memory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := Open(tc.dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			binding, err := st.UpsertBinding(ctx, model.Binding{
				Platform: "qq", PlatformUserID: "contract-user", Region: "tw", ProfileID: "20000000001",
			})
			if err != nil {
				t.Fatalf("upsert binding through the in-memory writer: %v", err)
			}
			if binding.ID <= 0 || binding.ProfileID != "20000000001" {
				t.Fatalf("unexpected binding after write: %+v", binding)
			}
			got, err := st.GetBinding(ctx, binding.ID)
			if err != nil || got != binding {
				t.Fatalf("read after write: got %+v, want %+v (err: %v)", got, binding, err)
			}
			if st.readDB != st.writeDB || st.writeDB.Stats().MaxOpenConnections != 1 {
				t.Fatal("in-memory reads and writes must share a single-connection pool")
			}
		})
	}
}
