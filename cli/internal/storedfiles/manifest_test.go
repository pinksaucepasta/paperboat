package storedfiles

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	receiver "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/cli/internal/storedmanifest"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
)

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

// A name valid for the server but not for this OS: the receiving machine's Create refuses it before any download or
// Inbox entry (path names are refused when the manifest opens, see storedmanifest).
func TestStoredPullRefusesUnsafeSealedNamesBeforeDownload(t *testing.T) {
	for _, name := range []string{"CON"} {
		t.Run(name, func(t *testing.T) {
			key := bytes.Repeat([]byte{9}, 32)
			sealed, manifest, err := storedmanifest.SealManifest("request_1", []wire.File{{Basename: name, Size: 4, SHA256: strings.Repeat("0a", 32)}}, key)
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
			c := PullConfig{RequestID: "request_1", ManifestDigest: manifest, MachineID: "machine_recipient", SourceMachineID: "machine_sender", SenderAccount: "account_sender", SealedManifest: sealed, FileCount: 1, TotalBytes: 4,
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

// The server row's file count and total must match the opened manifest, or nothing is downloaded.
func TestStoredPullRefusesCountOrTotalMismatchBeforeDownload(t *testing.T) {
	prepared, sealed, key, manifest := storedFixture(t, []byte("count and total"))
	for name, tamper := range map[string]func(*PullConfig){
		"count": func(c *PullConfig) { c.FileCount = 2 },
		"total": func(c *PullConfig) { c.TotalBytes++ },
	} {
		t.Run(name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
			defer server.Close()
			root := t.TempDir()
			service, durable := openReceiver(t, root)
			defer durable.Close()
			c := pullConfig(prepared, sealed, key, manifest, service, server.URL)
			urls := 0
			c.URLs = func(context.Context, int, int) ([]teambucket.Authority, error) {
				urls++
				return nil, errors.New("no bucket")
			}
			tamper(&c)
			if err := Pull(t.Context(), c); !errors.Is(err, ErrInvalid) || urls != 0 || requests != 0 {
				t.Fatalf("tampered %s: err=%v, %d address requests, %d downloads", name, err, urls, requests)
			}
			if _, err := service.Batch(t.Context(), "stored:request_1"); err == nil {
				t.Fatal("receiver batch created for a mismatched manifest")
			}
		})
	}
}
