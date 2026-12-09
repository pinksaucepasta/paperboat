package base64url_test

import (
	"bytes"
	"encoding/base64"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/base64url/base64urltest"
)

func TestDecodeAcceptsOnlyTheCanonicalSpelling(t *testing.T) {
	for _, size := range []int{1, 2, 3, 32, 64} {
		raw := bytes.Repeat([]byte{0xa5}, size)
		canonical := base64.RawURLEncoding.EncodeToString(raw)
		if got, err := base64url.Decode(canonical); err != nil || !bytes.Equal(got, raw) {
			t.Fatalf("size %d: canonical %q = %x, %v", size, canonical, got, err)
		}
		variants := append(base64urltest.NonCanonical(canonical), canonical+"\r", canonical+"=", " "+canonical)
		if len(canonical)%4 != 0 && len(variants) != 5 {
			t.Fatalf("size %d: no trailing-bit variant of %q", size, canonical)
		}
		for _, variant := range variants {
			if lenient, err := base64.RawURLEncoding.DecodeString(variant); err == nil && !bytes.Equal(lenient, raw) {
				t.Fatalf("size %d: variant %q is not the same bytes to a lenient decoder", size, variant)
			}
			if got, err := base64url.Decode(variant); err == nil {
				t.Fatalf("size %d: non-canonical %q accepted as %x", size, variant, got)
			}
		}
	}
}
