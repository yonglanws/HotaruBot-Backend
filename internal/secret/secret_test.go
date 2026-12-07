package secret

import (
	"bytes"
	"path/filepath"
	"testing"
)

func TestEncryptDecryptRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "save.key")
	box, err := New("", path)
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte(`{"_profileId":21111111111,"_name":"テスト"}`)
	encrypted, err := box.Encrypt(plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encrypted, plain) {
		t.Fatal("ciphertext contains plaintext")
	}
	decrypted, err := box.Decrypt(encrypted)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decrypted, plain) {
		t.Fatalf("round trip mismatch: %s", decrypted)
	}
}

func TestKeyPersistsAcrossInstances(t *testing.T) {
	path := filepath.Join(t.TempDir(), "save.key")
	first, err := New("", path)
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := first.Encrypt([]byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := New("", path)
	if err != nil {
		t.Fatal(err)
	}
	decrypted, err := second.Decrypt(encrypted)
	if err != nil {
		t.Fatal(err)
	}
	if string(decrypted) != "hello" {
		t.Fatalf("unexpected plaintext: %q", decrypted)
	}
}

func TestWrongKeyFails(t *testing.T) {
	first, err := New("", filepath.Join(t.TempDir(), "a.key"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := New("", filepath.Join(t.TempDir(), "b.key"))
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := first.Encrypt([]byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.Decrypt(encrypted); err == nil {
		t.Fatal("expected decryption failure with a different key")
	}
}
