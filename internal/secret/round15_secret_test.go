package secret

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestRound15ConcurrentFirstKeyCreationProducesSingleKey(t *testing.T) {
	const workers = 32
	for round := 0; round < 8; round++ {
		dir := t.TempDir()
		keyPath := filepath.Join(dir, "nested", "save.key")
		start := make(chan struct{})
		boxes := make([]*Box, workers)
		errs := make([]error, workers)

		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				boxes[idx], errs[idx] = New("", keyPath)
			}(i)
		}
		close(start)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d worker %d New error: %v", round, i, err)
			}
		}
		msg := []byte("cross-instance encrypted summary consistency check")
		blob, err := boxes[0].Encrypt(msg)
		if err != nil {
			t.Fatal(err)
		}
		for i := 1; i < workers; i++ {
			got, decErr := boxes[i].Decrypt(blob)
			if decErr != nil || !bytes.Equal(got, msg) {
				t.Fatalf("round %d: worker %d got divergent key (concurrent first-create overwrite); decErr=%v", round, i, decErr)
			}
		}
		// File content must stay fixed on subsequent opens (no overwrite).
		before, err := os.ReadFile(keyPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := New("", keyPath); err != nil {
			t.Fatal(err)
		}
		after, err := os.ReadFile(keyPath)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("existing key file changed on reopen: err=%v", err)
		}
		if decoded, decErr := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(after))); decErr != nil || len(decoded) != 32 {
			t.Fatalf("persisted key invalid: len=%d err=%v", len(decoded), decErr)
		}
	}
}

func TestRound15SecretKeyLengthAndTamperErrors(t *testing.T) {
	for _, n := range []int{31, 33} {
		b64 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, n))
		if _, err := New(b64, filepath.Join(t.TempDir(), "unused.key")); err == nil {
			t.Fatalf("key length %d accepted", n)
		}
		// Also test via keyPath file (covers empty/short persisted key files).
		kp := filepath.Join(t.TempDir(), "save.key")
		zeroB64 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, n))
		if err := os.WriteFile(kp, []byte(zeroB64), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := New("", kp); err == nil {
			t.Fatalf("keyPath with %d-byte key accepted", n)
		}
	}
	// Whitespace-only persisted key file decodes to 0 bytes and must be rejected.
	emptyPath := filepath.Join(t.TempDir(), "empty.key")
	if err := os.WriteFile(emptyPath, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New("", emptyPath); err == nil {
		t.Fatal("empty persisted key file accepted")
	}
	rawKey := bytes.Repeat([]byte{9}, 32)
	box, err := New(base64.StdEncoding.EncodeToString(rawKey), "")
	if err != nil {
		t.Fatal(err)
	}
	ct1, err := box.Encrypt([]byte("same plaintext"))
	if err != nil {
		t.Fatal(err)
	}
	ct2, _ := box.Encrypt([]byte("same plaintext"))
	if bytes.Equal(ct1, ct2) {
		t.Fatal("nonce reused across two Encrypt calls")
	}
	for _, bad := range [][]byte{nil, {}, ct1[:box.aead.NonceSize()-1], append([]byte(nil), ct1[:len(ct1)-1]...)} {
		if _, err := box.Decrypt(bad); err == nil {
			t.Fatalf("truncated ciphertext len=%d accepted", len(bad))
		}
	}
	tampered := append([]byte(nil), ct1...)
	tampered[len(tampered)-1] ^= 0x01
	if _, err := box.Decrypt(tampered); err == nil {
		t.Fatal("bit-flipped tag accepted")
	}
}
