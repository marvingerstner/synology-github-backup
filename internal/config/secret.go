package config

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// encPrefix marks a value in config.json as AES-GCM encrypted. Values without
// it are treated as plaintext, which lets an admin drop a token into the file
// by hand and have it encrypted on the next save.
const encPrefix = "enc:v1:"

// pbkdf2Iterations is deliberately high; the UI password is checked at most
// once per login.
const pbkdf2Iterations = 210_000

// Keyring encrypts the secrets stored inside config.json using a key file that
// lives next to it with mode 0600.
type Keyring struct {
	aead cipher.AEAD
}

// LoadKeyring reads the key at path, creating a fresh random one if absent.
func LoadKeyring(path string) (*Keyring, error) {
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, fmt.Errorf("generate key: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return nil, fmt.Errorf("create key directory: %w", err)
		}
		if err := os.WriteFile(path, key, 0o600); err != nil {
			return nil, fmt.Errorf("write key: %w", err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("read key: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("key file %s must hold exactly 32 bytes, has %d", path, len(key))
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("init cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init gcm: %w", err)
	}
	return &Keyring{aead: aead}, nil
}

// Encrypt returns the ciphertext form of plain. An empty string stays empty so
// "not configured" round-trips cleanly.
func (k *Keyring) Encrypt(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	sealed := k.aead.Seal(nonce, nonce, []byte(plain), nil)
	return encPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt reverses Encrypt. Values that carry no prefix are returned unchanged,
// so a hand-edited config keeps working.
func (k *Keyring) Decrypt(stored string) (string, error) {
	if stored == "" {
		return "", nil
	}
	if !strings.HasPrefix(stored, encPrefix) {
		return stored, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, encPrefix))
	if err != nil {
		return "", fmt.Errorf("decode secret: %w", err)
	}
	if len(raw) < k.aead.NonceSize() {
		return "", errors.New("stored secret is truncated")
	}
	nonce, body := raw[:k.aead.NonceSize()], raw[k.aead.NonceSize():]
	plain, err := k.aead.Open(nil, nonce, body, nil)
	if err != nil {
		return "", fmt.Errorf("decrypt secret (wrong or replaced key file?): %w", err)
	}
	return string(plain), nil
}

// HashPassword derives a PBKDF2-SHA256 hash with a fresh random salt.
func HashPassword(password string) (hash, salt string, err error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", "", fmt.Errorf("generate salt: %w", err)
	}
	sum, err := pbkdf2.Key(sha256.New, password, raw, pbkdf2Iterations, 32)
	if err != nil {
		return "", "", fmt.Errorf("derive password hash: %w", err)
	}
	return hex.EncodeToString(sum), hex.EncodeToString(raw), nil
}

// VerifyPassword reports whether password matches the stored hash and salt.
func VerifyPassword(password, hash, salt string) bool {
	rawSalt, err := hex.DecodeString(salt)
	if err != nil {
		return false
	}
	want, err := hex.DecodeString(hash)
	if err != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, rawSalt, pbkdf2Iterations, 32)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}
