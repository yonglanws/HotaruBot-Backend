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
		raw, err := os.ReadFile(keyPath)
		switch {
		case err == nil:
			decoded, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
			if decErr != nil {
				return nil, fmt.Errorf("read save key %s: %w", keyPath, decErr)
			}
			key = decoded
		case errors.Is(err, os.ErrNotExist):
			key = make([]byte, 32)
			if _, err := rand.Read(key); err != nil {
				return nil, fmt.Errorf("generate save key: %w", err)
			}
			if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
				return nil, err
			}
			encoded := base64.StdEncoding.EncodeToString(key)
			if err := os.WriteFile(keyPath, []byte(encoded+"\n"), 0o600); err != nil {
				return nil, fmt.Errorf("write save key %s: %w", keyPath, err)
			}
		default:
			return nil, fmt.Errorf("read save key %s: %w", keyPath, err)
		}
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("save encryption key must be 32 bytes (got %d)", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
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
