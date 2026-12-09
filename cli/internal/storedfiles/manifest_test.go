package storedfiles

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	receiver "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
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

// A manifest that does not open stops the pull before any bucket request or Inbox entry.
func TestStoredPullRefusesTamperedManifestBeforeDownload(t *testing.T) {
	prepared, sealed, key, manifest := storedFixture(t, []byte("names stay sealed"))
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer server.Close()
	root := t.TempDir()
	service, durable := openReceiver(t, root)
	defer durable.Close()
	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 1
	c := pullConfig(prepared, tampered, key, manifest, service, server.URL)
	urls := 0
	inner := c.URLs
	c.URLs = func(ctx context.Context, first, count int) ([]teambucket.Authority, error) {
		urls++
		return inner(ctx, first, count)
	}
	if err := Pull(t.Context(), c); !errors.Is(err, ErrInvalid) {
		t.Fatalf("tampered manifest accepted: %v", err)
	}
	if requests != 0 || urls != 0 {
		t.Fatalf("bucket contacted: %d downloads, %d address requests", requests, urls)
	}
	if _, err := service.Batch(t.Context(), "stored:request_1"); err == nil {
		t.Fatal("receiver batch created for an unopened manifest")
	}
}

// The sender can seal any name: the receiving machine's Create is the gate, before any download or Inbox entry.
func TestStoredPullRefusesUnsafeSealedNamesBeforeDownload(t *testing.T) {
	for _, name := range []string{"../x", "CON"} {
		t.Run(name, func(t *testing.T) {
			key := bytes.Repeat([]byte{9}, 32)
			sealed, manifest, err := SealManifest("request_1", []wire.File{{Basename: name, Size: 4, SHA256: strings.Repeat("0a", 32)}}, key)
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			durable, err := store.Open(t.Context(), store.Config{Root: filepath.Join(root, "state")})
			if err != nil {
				t.Fatal(err)
			}
			defer durable.Close()
			service, err := receiver.New(receiver.Config{Root: filepath.Join(root, "spool"), LocalMachineID: "machine_recipient", Platform: "windows", Store: durable, PublishRoot: func() (string, error) { return filepath.Join(root, "Inbox"), nil }})
			if err != nil {
				t.Fatal(err)
			}
			urls := 0
			c := PullConfig{RequestID: "request_1", ManifestDigest: manifest, MachineID: "machine_recipient", SourceMachineID: "machine_sender", SenderAccount: "account_sender", SealedManifest: sealed,
				Metadata: wire.Metadata{Parts: []wire.Part{{Index: 0, File: 0, Offset: 0, Bytes: 4 + 28, SHA256: strings.Repeat("0b", 32)}}}, Key: key, Receiver: service,
				URLs: func(context.Context, int, int) ([]teambucket.Authority, error) {
					urls++
					return nil, errors.New("no bucket")
				}}
			if err := Pull(t.Context(), c); err == nil || urls != 0 {
				t.Fatalf("unsafe name %q: err=%v, %d address requests", name, err, urls)
			}
			if _, err := os.Stat(filepath.Join(root, "Inbox")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("Inbox touched for %q: %v", name, err)
			}
		})
	}
}
