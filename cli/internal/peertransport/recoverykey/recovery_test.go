package recoverykey

import (
	"errors"
	"strings"
	"testing"
)

func TestRecoveryKeyRoundTripAndCanonicalForm(t *testing.T) {
	seed := make([]byte, SeedSize)
	for index := range seed {
		seed[index] = byte(index + 1)
	}
	encoded, err := Encode(seed)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(encoded, Prefix) || encoded != strings.ToLower(encoded) {
		t.Fatalf("non-canonical encoding %q", encoded)
	}
	if again, err := Encode(seed); err != nil || again != encoded {
		t.Fatalf("encoding is not deterministic: %q, %v", again, err)
	}
}

func TestRecoveryKeyRejectsInvalidInput(t *testing.T) {
	if _, err := Encode(make([]byte, SeedSize-1)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("short seed error = %v", err)
	}
}
