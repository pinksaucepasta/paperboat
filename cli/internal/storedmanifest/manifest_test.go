package storedmanifest

import (
	"bytes"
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
	if err != nil || manifest != digest(sealed) || bytes.Contains(sealed, []byte("file-0")) || (len(sealed)-28)%1024 != 0 {
		t.Fatalf("seal: %d bytes, %v", len(sealed), err)
	}
	if large, _, err := SealManifest("request_1", []wire.File{{Basename: strings.Repeat("n", 16000), SHA256: strings.Repeat("0a", 32)}}, key); err != nil || len(large) > wire.MaxSealedManifestBytes {
		t.Fatalf("padding passed the bound: %d bytes, %v", len(large), err)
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
