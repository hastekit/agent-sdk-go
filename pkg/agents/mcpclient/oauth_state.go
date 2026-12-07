package mcpclient

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// An authorization in progress is kept nowhere: connect seals it into the
// OAuth state, which the authorization server hands back to the callback
// unchanged. The seal is AES-GCM, under a key derived from the provider's
// AuthorizationKey, so the state is opaque to the browser and the
// authorization server (it holds the PKCE verifier), cannot be forged or
// altered, and opens in every process that shares the key. The namespace and
// server it was started for are bound to the seal, not carried in it: it
// opens only for the same user, at the same server's callback.

// stateLabel names the key derived for states, and versions their seal.
const stateLabel = "hastekit mcp oauth state v1"

var errInvalidState = errors.New("invalid OAuth state")

// stateSealer seals authorization attempts into OAuth states, and opens them.
type stateSealer struct{ aead cipher.AEAD }

// newStateSealer seals under key, at least 32 random bytes; with none, under
// a key of its own, which no other process, or this one after a restart, has.
func newStateSealer(key []byte) (*stateSealer, error) {
	if len(key) == 0 {
		key = make([]byte, 32)
		_, _ = rand.Read(key)
	}
	if len(key) < 32 {
		return nil, errors.New("MCP OAuth authorization key must be at least 32 bytes")
	}
	derived, err := hkdf.Key(sha256.New, key, nil, stateLabel, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(derived)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &stateSealer{aead: aead}, nil
}

// seal is the state for attempt, started by namespace at server.
func (s *stateSealer) seal(namespace, server string, attempt authorizationAttempt) (string, error) {
	plaintext, err := json.Marshal(attempt)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, s.aead.NonceSize())
	_, _ = rand.Read(nonce)
	sealed := s.aead.Seal(nonce, nonce, plaintext, stateBinding(namespace, server))
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

// open is the attempt state seals, if namespace started it at server.
func (s *stateSealer) open(namespace, server, state string) (authorizationAttempt, error) {
	sealed, err := base64.RawURLEncoding.DecodeString(state)
	if err != nil || len(sealed) < s.aead.NonceSize() {
		return authorizationAttempt{}, errInvalidState
	}
	nonce, ciphertext := sealed[:s.aead.NonceSize()], sealed[s.aead.NonceSize():]
	plaintext, err := s.aead.Open(nil, nonce, ciphertext, stateBinding(namespace, server))
	if err != nil {
		return authorizationAttempt{}, errInvalidState
	}
	var attempt authorizationAttempt
	if json.Unmarshal(plaintext, &attempt) != nil {
		return authorizationAttempt{}, errInvalidState
	}
	return attempt, nil
}

// stateBinding is what a state is sealed to without carrying it.
func stateBinding(namespace, server string) []byte {
	binding, _ := json.Marshal([3]string{stateLabel, namespace, server})
	return binding
}

// stateDigest is what the browser's cookie holds for a state: enough to tell
// it is this browser's attempt, in a fraction of a long state's length.
func stateDigest(state string) string {
	digest := sha256.Sum256([]byte(state))
	return hex.EncodeToString(digest[:])
}
