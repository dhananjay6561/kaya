// Package google connects DJ's Google accounts to Kaya: the OAuth login he completes on Google's
// own screen, the refresh tokens kept sealed in the database, and fresh access tokens for the
// tools that read his mail, calendar and files.
package google

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
)

// Sealer seals refresh tokens with AES-256-GCM, so a copy of the database alone gives no access
// to DJ's Google account.
type Sealer struct{ aead cipher.AEAD }

// NewSealer returns a Sealer for a 32-byte key.
func NewSealer(key []byte) (*Sealer, error) {
	if len(key) != 32 {
		return nil, errors.New("the token key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead}, nil
}

// Seal encrypts secret for the account it belongs to: a fresh nonce, then the ciphertext. A sealed
// token opens only for the same account.
func (s *Sealer) Seal(secret, account string) ([]byte, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return s.aead.Seal(nonce, nonce, []byte(secret), []byte(account)), nil
}

// Open decrypts what Seal made for account.
func (s *Sealer) Open(sealed []byte, account string) (string, error) {
	n := s.aead.NonceSize()
	if len(sealed) < n {
		return "", errors.New("the sealed token is too short")
	}
	plain, err := s.aead.Open(nil, sealed[:n], sealed[n:], []byte(account))
	if err != nil {
		return "", errors.New("the sealed token does not open with this key")
	}
	return string(plain), nil
}
