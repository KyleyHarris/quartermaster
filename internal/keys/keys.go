// Package keys makes and checks the keys clients and the administrator send (D-012).
//
// A key is 32 random bytes, shown once. The manifest holds only its SHA-256, so reading the
// manifest never gives anyone a key. A plain hash is enough because a 32-byte random key cannot
// be guessed, and it lets the gateway find the client by one map lookup on every request.
package keys

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
)

// prefix marks a key as this gateway's, so a key pasted into the wrong place is recognisable.
const prefix = "qm_"

// hashPrefix is how a hash is written in the manifest. It names the algorithm, so another one
// could be added later without guessing which a line uses.
const hashPrefix = "sha256:"

var hashShape = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// New returns a fresh key and the hash that goes in the manifest for it.
func New() (key, hash string, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", fmt.Errorf("reading random bytes: %w", err)
	}
	key = prefix + hex.EncodeToString(raw)
	return key, Hash(key), nil
}

// Hash returns the manifest form of a key's hash. It is computed over the key exactly as the
// client sends it.
func Hash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hashPrefix + hex.EncodeToString(sum[:])
}

// ValidHash reports whether s is written the way Hash writes one. The manifest check uses it so
// a key pasted in by mistake, where its hash belongs, is refused at start instead of never matching.
func ValidHash(s string) bool { return hashShape.MatchString(s) }
