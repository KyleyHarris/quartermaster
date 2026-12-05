package keys

import (
	"strings"
	"testing"
)

// A new key must hash to the line printed with it: a mismatch would hand out keys that never work.
func TestNewKeyMatchesItsHash(t *testing.T) {
	key, hash, err := New()
	if err != nil {
		t.Fatal(err)
	}
	if Hash(key) != hash {
		t.Fatalf("Hash(key) = %q, New returned %q", Hash(key), hash)
	}
	if !ValidHash(hash) {
		t.Fatalf("New returned a hash ValidHash refuses: %q", hash)
	}
	// 32 bytes as hex is 64 characters after the prefix: a shorter key would be guessable.
	if got := len(strings.TrimPrefix(key, prefix)); got != 64 {
		t.Fatalf("key carries %d hex characters, want 64", got)
	}
}

// Two keys must differ: a fixed or repeating key would give every client the same identity.
func TestKeysAreDistinct(t *testing.T) {
	a, _, _ := New()
	b, _, _ := New()
	if a == b {
		t.Fatal("two new keys are equal")
	}
}

// The known answer pins the algorithm: a change to it would silently lock every client out.
func TestHashKnownAnswer(t *testing.T) {
	const want = "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if got := Hash("hello"); got != want {
		t.Fatalf("Hash(hello) = %q, want %q", got, want)
	}
}

// A key where a hash belongs, a short hash and upper case are refused, so a manifest slip stops
// the gateway at start with a reason.
func TestValidHashRefusals(t *testing.T) {
	key, hash, _ := New()
	for _, s := range []string{"", key, "sha256:abc", strings.ToUpper(hash), hash + "0", strings.TrimPrefix(hash, "sha256:")} {
		if ValidHash(s) {
			t.Errorf("ValidHash(%q) = true, want false", s)
		}
	}
}
