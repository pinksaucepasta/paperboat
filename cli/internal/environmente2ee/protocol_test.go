package environmente2ee

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hpke"
	"encoding/hex"
	"fmt"
	"testing"
)

// This is the first encryption from the RFC 9180 Base-mode vector for
// DHKEM(X25519, HKDF-SHA256), HKDF-SHA256, and AES-256-GCM.
func TestRFC9180RecipientVector(t *testing.T) {
	private, err := hpke.DHKEM(ecdh.X25519()).NewPrivateKey(mustHex(t, "497b4502664cfea5d5af0b39934dac72242a74f8480451e1aee7d6a53320333d"))
	if err != nil {
		t.Fatal(err)
	}
	recipient, err := hpke.NewRecipient(
		mustHex(t, "6c93e09869df3402d7bf231bf540fadd35cd56be14f97178f0954db94b7fc256"),
		private,
		hpke.HKDFSHA256(),
		hpke.AES256GCM(),
		mustHex(t, "4f6465206f6e2061204772656369616e2055726e"),
	)
	if err != nil {
		t.Fatal(err)
	}
	plaintext, err := recipient.Open(
		mustHex(t, "436f756e742d30"),
		mustHex(t, "e5d84cd531cfb583096e7cfa9641bd3079cf3a91cda813c52deb5f512be9931980a41de125a925cdad859d5b7a"),
	)
	if err != nil || !bytes.Equal(plaintext, mustHex(t, "4265617574792069732074727574682c20747275746820626561757479")) {
		t.Fatalf("RFC 9180 vector rejected: %v", err)
	}
}

func mustHex(t *testing.T, value string) []byte {
	t.Helper()
	decoded, err := hex.DecodeString(value)
	if err != nil {
		t.Fatal(err)
	}
	return decoded
}

// F21-170: a scope holds 128 variables (MaximumVariables) and 256 KiB (MaximumScopeBytes), and each bound refuses
// the next unit: the 129th record is refused when a scope is written and when one is read back, a full 128-record
// scope of maximum-size values round-trips only while it fits 256 KiB.
func TestScopeBoundsRefuseTheNextRecordAndByte(t *testing.T) {
	scope := func(count, valueBytes int) map[string][]byte {
		values := make(map[string][]byte, count)
		for i := range count {
			values[fmt.Sprintf("VAR_%03d", i)] = bytes.Repeat([]byte{'v'}, valueBytes)
		}
		return values
	}
	names, raw, err := encodeScope(scope(MaximumVariables, 16))
	if err != nil || len(names) != MaximumVariables {
		t.Fatalf("128 records: %d names, %v", len(names), err)
	}
	if values, _, err := decodeScope(raw); err != nil || len(values) != MaximumVariables {
		t.Fatalf("decode of 128 records: %d, %v", len(values), err)
	}
	if _, _, err := encodeScope(scope(MaximumVariables+1, 16)); err == nil {
		t.Fatal("the 129th record was accepted when writing a scope")
	}
	// Seven maximum-size values (about 224 KiB) fit the 256 KiB scope; an eighth, with names, does not.
	if _, _, err := encodeScope(scope(7, MaximumValueBytes)); err != nil {
		t.Fatalf("a scope under 256 KiB: %v", err)
	}
	if _, _, err := encodeScope(scope(8, MaximumValueBytes)); err == nil {
		t.Fatal("a scope over 256 KiB was accepted")
	}
	// Reading refuses a 129-entry scope even when the writer's check is bypassed.
	entries := make([]any, 0, MaximumVariables+1)
	for i := range MaximumVariables + 1 {
		entries = append(entries, []any{fmt.Sprintf("VAR_%03d", i), []byte("v")})
	}
	oversized, err := encode([]any{"paperboat.environment.scope-plaintext", uint64(1), entries})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := decodeScope(oversized); err == nil {
		t.Fatal("the 129th record was accepted when reading a scope")
	}
}
