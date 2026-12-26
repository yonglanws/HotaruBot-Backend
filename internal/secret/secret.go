package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Box encrypts save payloads at rest with AES-256-GCM.
type Box struct {
	aead cipher.AEAD
}

// New loads a base64 32-byte key from keyB64, or from keyPath. When neither
// exists it generates a new key and writes it to keyPath with mode 0600.
func New(keyB64, keyPath string) (*Box, error) {
	var key []byte
	if strings.TrimSpace(keyB64) != "" {
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(keyB64))
		if err != nil {
			return nil, fmt.Errorf("SAVE_ENCRYPTION_KEY is not valid base64: %w", err)
		}
		key = decoded
	} else {
		loaded, err := loadOrCreateKeyFile(keyPath)
		if err != nil {
			return nil, err
		}
		key = loaded
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("save encryption key must be 32 bytes (got %d)", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	// aes.NewCipher expands its own round keys; wipe the transient key slice.
	clear(key)
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

func decodeKeyFile(raw []byte) ([]byte, error) {
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		return nil, err
	}
	if len(decoded) != 32 {
		return nil, fmt.Errorf("decoded key has %d bytes, want 32", len(decoded))
	}
	return decoded, nil
}

// loadOrCreateKeyFile publishes a newly generated key via a same-directory temp
// file and an exclusive os.Link. Concurrent first starters therefore either see
// no file yet or the complete winning file, never a partially written file or an
// overwritten key, and never unlink another process's key file.
func loadOrCreateKeyFile(keyPath string) ([]byte, error) {
	raw, err := os.ReadFile(keyPath)
	switch {
	case err == nil:
		if runtime.GOOS != "windows" {
			if info, statErr := os.Stat(keyPath); statErr == nil && info.Mode().Perm()&0o077 != 0 {
				_ = os.Chmod(keyPath, 0o600)
			}
		}
		key, decErr := decodeKeyFile(raw)
		if decErr != nil {
			return nil, fmt.Errorf("read save key %s: %w", keyPath, decErr)
		}
		return key, nil
	case !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("read save key %s: %w", keyPath, err)
	}

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate save key: %w", err)
	}
	dir := filepath.Dir(keyPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	encoded := base64.StdEncoding.EncodeToString(key)
	tmp, err := os.CreateTemp(dir, ".save-key-*.tmp")
	if err != nil {
		return nil, fmt.Errorf("create temporary save key file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // only ever removes our own temp file
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("chmod temporary save key file: %w", err)
	}
	if _, err := tmp.WriteString(encoded + "\n"); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("write temporary save key file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("sync temporary save key file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("close temporary save key file: %w", err)
	}

	if linkErr := os.Link(tmpName, keyPath); linkErr != nil {
		if !errors.Is(linkErr, os.ErrExist) {
			return nil, fmt.Errorf("publish save key %s: %w", keyPath, linkErr)
		}
		// Another process won the race and already published a complete file.
		raw, readErr := os.ReadFile(keyPath)
		if readErr != nil {
			return nil, fmt.Errorf("read save key %s: %w", keyPath, readErr)
		}
		existing, decErr := decodeKeyFile(raw)
		if decErr != nil {
			return nil, fmt.Errorf("read save key %s: %w", keyPath, decErr)
		}
		return existing, nil
	}
	return key, nil
}

func (b *Box) Encrypt(plain []byte) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, plain, nil), nil
}

func (b *Box) Decrypt(blob []byte) ([]byte, error) {
	nonceSize := b.aead.NonceSize()
	if len(blob) < nonceSize {
		return nil, errors.New("encrypted payload is too short")
	}
	plain, err := b.aead.Open(nil, blob[:nonceSize], blob[nonceSize:], nil)
	if err != nil {
		return nil, errors.New("cannot decrypt save payload (wrong key?)")
	}
	return plain, nil
}
