package secret

import (
	"bytes"
	"path/filepath"
	"testing"
)

func BenchmarkRound15SecretRoundTrip64KiB(b *testing.B) {
	box, err := New("", filepath.Join(b.TempDir(), "key"))
	if err != nil {
		b.Fatal(err)
	}
	plain := bytes.Repeat([]byte("player-save-json-"), 4096) // 64 KiB
	b.SetBytes(int64(len(plain)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sealed, err := box.Encrypt(plain)
		if err != nil {
			b.Fatal(err)
		}
		opened, err := box.Decrypt(sealed)
		if err != nil {
			b.Fatal(err)
		}
		if !bytes.Equal(opened, plain) {
			b.Fatal("roundtrip mismatch")
		}
	}
}
