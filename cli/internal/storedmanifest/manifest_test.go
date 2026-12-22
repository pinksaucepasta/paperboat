package storedmanifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

func manifestFiles(n int) []wire.File {
	files := make([]wire.File, n)
	for i := range files {
		files[i] = wire.File{Basename: fmt.Sprintf("file-%d.txt", i), Size: int64(i), SHA256: strings.Repeat("0a", 32)}
	}
	return files
}

func TestStoredManifestRoundTripAndRefusals(t *testing.T) {
	key := bytes.Repeat([]byte{5}, 32)
	files := manifestFiles(2)
	sealed, manifest, err := SealManifest("request_1", files, key)
	if err != nil || manifest != digest(sealed) || bytes.Contains(sealed, []byte("file-0")) || (len(sealed)-wire.SealedManifestOverhead)%1024 != 0 {
		t.Fatalf("seal: %d bytes, %v", len(sealed), err)
	}
	largest := manifestFiles(wire.MaxFiles)
	for i := range largest {
		largest[i].Basename = strings.Repeat("n", 255)
	}
	if large, _, err := SealManifest("request_1", largest, key); err != nil || len(large) > wire.MaxSealedManifestBytes || (len(large)-wire.SealedManifestOverhead)%1024 != 0 {
		t.Fatalf("largest manifest: %d bytes, %v", len(large), err)
	}
	opened, err := OpenManifest("request_1", manifest, sealed, key)
	if err != nil || !reflect.DeepEqual(opened, files) {
		t.Fatalf("round trip: %+v, %v", opened, err)
	}
	// A vault viewer holds only Km: it opens the names, while K itself is not a manifest key.
	km, err := ManifestKey(key)
	if err != nil || bytes.Equal(km, key) {
		t.Fatal("manifest key is not derived from K", err)
	}
	if viewed, err := OpenManifestWithKey("request_1", manifest, sealed, km); err != nil || !reflect.DeepEqual(viewed, files) {
		t.Fatalf("Km open: %+v, %v", viewed, err)
	}
	if _, err := OpenManifestWithKey("request_1", manifest, sealed, key); !errors.Is(err, ErrInvalid) {
		t.Fatal("K opened the manifest as a manifest key", err)
	}
	other, otherDigest, err := SealManifest("request_1", manifestFiles(1), key)
	if err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 1
	for name, open := range map[string]func() ([]wire.File, error){
		"another request":       func() ([]wire.File, error) { return OpenManifest("request_2", manifest, sealed, key) },
		"swapped digest":        func() ([]wire.File, error) { return OpenManifest("request_1", otherDigest, sealed, key) },
		"swapped manifest":      func() ([]wire.File, error) { return OpenManifest("request_1", manifest, other, key) },
		"tampered, digest kept": func() ([]wire.File, error) { return OpenManifest("request_1", manifest, tampered, key) },
		"tampered, digest fixed": func() ([]wire.File, error) {
			return OpenManifest("request_1", digest(tampered), tampered, key)
		},
		"truncated": func() ([]wire.File, error) {
			return OpenManifest("request_1", digest(sealed[:20]), sealed[:20], key)
		},
		"content key used directly": func() ([]wire.File, error) {
			return OpenManifest("request_1", manifest, sealed, bytes.Repeat([]byte{6}, 32))
		},
		"oversized": func() ([]wire.File, error) {
			big := make([]byte, wire.MaxSealedManifestBytes+1)
			return OpenManifest("request_1", digest(big), big, key)
		},
	} {
		if _, err := open(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: opened, %v", name, err)
		}
	}
	for name, bad := range map[string][]wire.File{
		"empty":      nil,
		"too many":   manifestFiles(wire.MaxFiles + 1),
		"negative":   {{Basename: "a", Size: -1, SHA256: strings.Repeat("0a", 32)}},
		"upper hash": {{Basename: "a", SHA256: strings.Repeat("0A", 32)}},
		"short hash": {{Basename: "a", SHA256: "0a"}},
	} {
		if _, _, err := SealManifest("request_1", bad, key); !errors.Is(err, ErrInvalid) {
			t.Errorf("seal %s: %v", name, err)
		}
	}
}

// sealRaw seals any JSON, so the test reaches OpenManifest with lists SealManifest refuses.
func sealRaw(t *testing.T, id string, plain, key []byte) ([]byte, string) {
	t.Helper()
	manifestKey, err := ManifestKey(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := newCipher(manifestKey)
	if err != nil {
		t.Fatal(err)
	}
	commit, err := commitment(manifestKey)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	sealed := aead.Seal(append(commit, nonce...), nonce, plain, manifestAD(id))
	return sealed, digest(sealed)
}

// The browser worker opens names with no receiver behind it: OpenManifest refuses what the server refuses on live sends.
func TestStoredManifestRefusesServerRefusedNames(t *testing.T) {
	key := bytes.Repeat([]byte{4}, 32)
	for _, name := range []string{"ok.txt", "", " lead", "trail ", "a/b", `a\b`, "a\x00b", "a\rb", "a\nb", "../x", strings.Repeat("n", 256)} {
		files := []wire.File{{Basename: name, Size: 1, SHA256: strings.Repeat("0a", 32)}}
		plain, err := json.Marshal(files)
		if err != nil {
			t.Fatal(err)
		}
		sealed, manifest := sealRaw(t, "request_1", plain, key)
		_, openErr := OpenManifest("request_1", manifest, sealed, key)
		_, _, sealErr := SealManifest("request_1", files, key)
		if name == "ok.txt" {
			if openErr != nil || sealErr != nil {
				t.Fatalf("valid name refused: %v, %v", openErr, sealErr)
			}
			continue
		}
		if !errors.Is(openErr, ErrInvalid) || !errors.Is(sealErr, ErrInvalid) {
			t.Errorf("name %q: open %v, seal %v", name, openErr, sealErr)
		}
	}
}

// The list says which key opens it, so no crafted ciphertext can show two lists under two keys.
func TestStoredManifestCommitsToItsKey(t *testing.T) {
	sealed, _, err := SealManifest("request_1", manifestFiles(1), bytes.Repeat([]byte{5}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealed[0] ^= 1 // still a valid AES-GCM ciphertext
	if _, err := OpenManifest("request_1", digest(sealed), sealed, bytes.Repeat([]byte{5}, 32)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a list that names another key opened: %v", err)
	}
}
