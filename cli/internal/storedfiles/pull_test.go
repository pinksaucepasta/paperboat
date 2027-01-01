package storedfiles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	receiver "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/storedmanifest"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
)

func storedFixture(t *testing.T, data []byte) (*Prepared, []byte, []byte, string) {
	t.Helper()
	key := bytes.Repeat([]byte{7}, 32)
	hash := sha256.Sum256(data)
	files := []wire.File{{Basename: "proof.bin", Size: int64(len(data)), SHA256: hex.EncodeToString(hash[:])}}
	sealed, manifest, err := storedmanifest.SealManifest("request_1", files, key)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := Prepare(t.Context(), "request_1", manifest, []filetransfer.Source{{Basename: "proof.bin", Size: int64(len(data)), SHA256: hash, Reader: bytes.NewReader(data)}}, key, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := prepared.Close(); err != nil {
			t.Error(err)
		}
	})
	return prepared, sealed, key, manifest
}

func openReceiver(t *testing.T, root string) (*receiver.Service, *store.Store) {
	t.Helper()
	durable, err := store.Open(t.Context(), store.Config{Root: filepath.Join(root, "state")})
	if err != nil {
		t.Fatal(err)
	}
	service, err := receiver.New(receiver.Config{Root: filepath.Join(root, "spool"), LocalMachineID: "machine_recipient", Store: durable, PublishRoot: func() (string, error) { return filepath.Join(root, "Inbox"), nil }})
	if err != nil {
		t.Fatal(err)
	}
	return service, durable
}

func pullConfig(prepared *Prepared, sealed []byte, key []byte, manifest string, service *receiver.Service, base string) PullConfig {
	var total int64
	for _, part := range prepared.Parts {
		total += part.Bytes - 28
	}
	return PullConfig{RequestID: "request_1", ManifestDigest: manifest, MachineID: "machine_recipient", SourceMachineID: "machine_sender", SenderAccount: "account_sender", SealedManifest: sealed, FileCount: 1, TotalBytes: total, Metadata: wire.Metadata{Parts: prepared.Parts}, Key: key, Receiver: service, URLs: func(_ context.Context, first, count int) ([]teambucket.Authority, error) {
		urls := make([]teambucket.Authority, count)
		for i := range urls {
			urls[i] = teambucket.Authority{URL: fmt.Sprintf("%s/%d", base, first+i)}
		}
		return urls, nil
	}}
}

func TestStoredPullResumesAfterRestartAndPublishesOnce(t *testing.T) {
	data := bytes.Repeat([]byte("resume-proof-"), (PartPlainBytes+2*(1<<20))/13+1)
	prepared, sealed, key, manifest := storedFixture(t, data)
	root := t.TempDir()
	service, durable := openReceiver(t, root)
	var mu sync.Mutex
	failSecond := true
	reads := make([]int, len(prepared.Parts))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		index, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
		if err != nil || index < 0 || index >= len(reads) {
			http.Error(w, "invalid", 400)
			return
		}
		reads[index]++
		if index == 1 && failSecond {
			w.WriteHeader(503)
			return
		}
		part, err := prepared.ReadPart(index)
		if err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write(part)
	}))
	defer server.Close()
	c := pullConfig(prepared, sealed, key, manifest, service, server.URL)
	if err := Pull(t.Context(), c); err == nil {
		t.Fatal("interrupted bucket response succeeded")
	}
	transfers, err := service.Batch(t.Context(), "stored:request_1")
	if err != nil || len(transfers) != 1 || transfers[0].CommittedOffset != PartPlainBytes {
		t.Fatalf("resume position: %+v, %v", transfers, err)
	}
	if err := durable.Close(); err != nil {
		t.Fatal(err)
	}
	service, durable = openReceiver(t, root)
	defer durable.Close()
	mu.Lock()
	failSecond = false
	mu.Unlock()
	c.Receiver = service
	c.Sender = inbox.Sender{Name: "Ana", Machine: "laptop"}
	if err := Pull(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if err := Pull(t.Context(), c); err != nil {
		t.Fatalf("repeat after publication: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if reads[0] != 1 || reads[1] != 2 {
		t.Fatalf("downloaded already committed parts: %v", reads)
	}
	delivered, err := os.ReadFile(filepath.Join(root, "Inbox", "proof.bin"))
	if err != nil || !bytes.Equal(delivered, data) {
		t.Fatalf("Inbox bytes differ: %v", err)
	}
	entries, _, err := inbox.Entries(filepath.Join(root, "Inbox"), 0, inbox.ScanLimit)
	if err != nil || len(entries) != 1 || entries[0].Sender != c.Sender {
		t.Fatalf("Inbox after the publication: %+v, %v", entries, err)
	}
}

func TestStoredPullRejectsTamperedCiphertextBeforeCommit(t *testing.T) {
	prepared, sealed, key, manifest := storedFixture(t, []byte("only authenticated bytes reach the Inbox"))
	data, err := prepared.ReadPart(0)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	// Even a server replacing the ciphertext digest cannot forge the AEAD tag.
	metadata := wire.Metadata{Parts: append([]wire.Part(nil), prepared.Parts...)}
	metadata.Parts[0].SHA256 = digest(data)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(data) }))
	defer server.Close()
	root := t.TempDir()
	service, durable := openReceiver(t, root)
	defer durable.Close()
	c := pullConfig(prepared, sealed, key, manifest, service, server.URL)
	c.Metadata = metadata
	if err := Pull(t.Context(), c); !errors.Is(err, ErrInvalid) {
		t.Fatalf("tampered ciphertext accepted: %v", err)
	}
	transfers, err := service.Batch(t.Context(), "stored:request_1")
	if err != nil || transfers[0].CommittedOffset != 0 || transfers[0].State != "created" {
		t.Fatalf("unauthenticated bytes committed: %+v, %v", transfers, err)
	}
	if _, err := os.Stat(filepath.Join(root, "Inbox", "proof.bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unauthenticated file published: %v", err)
	}
	// The digest every key seal binds also protects names from a server-side substitution.
	hash := sha256.Sum256([]byte("only authenticated bytes reach the Inbox"))
	c.SealedManifest, _, err = storedmanifest.SealManifest("request_1", []wire.File{{Basename: "changed.bin", Size: 40, SHA256: hex.EncodeToString(hash[:])}}, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := Pull(t.Context(), c); !errors.Is(err, ErrInvalid) {
		t.Fatalf("manifest substitution accepted: %v", err)
	}
}

func TestStoredPrepareChecksSourceAndCleansCiphertext(t *testing.T) {
	directory := t.TempDir()
	old := sha256.Sum256([]byte("measured bytes"))
	_, err := Prepare(t.Context(), "request_1", strings.Repeat("ab", 32), []filetransfer.Source{{Basename: "proof.bin", Size: 14, SHA256: old, Reader: bytes.NewReader([]byte("different data"))}}, bytes.Repeat([]byte{8}, 32), directory)
	if err == nil {
		t.Fatal("changed source accepted")
	}
	entries, readErr := os.ReadDir(directory)
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("ciphertext snapshot leaked after failure: %d, %v", len(entries), readErr)
	}
}

func TestStoredPullEmptyFile(t *testing.T) {
	prepared, sealed, key, manifest := storedFixture(t, nil)
	data, err := prepared.ReadPart(0)
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests++; _, _ = w.Write(data) }))
	defer server.Close()
	root := t.TempDir()
	service, durable := openReceiver(t, root)
	defer durable.Close()
	if err := Pull(t.Context(), pullConfig(prepared, sealed, key, manifest, service, server.URL)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(root, "Inbox", "proof.bin"))
	if err != nil || info.Size() != 0 || requests != 1 {
		t.Fatalf("empty encrypted file: info=%v requests=%d err=%v", info, requests, err)
	}
}

// A folder travels as its tar and is a folder again in the Inbox, from the one sealed file a machine kept.
func TestPullOpensAFolderFromWhatAMachineKept(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "photos")
	if err := os.MkdirAll(filepath.Join(folder, "2026"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "2026", "boat.txt"), []byte("sail"), 0o600); err != nil {
		t.Fatal(err)
	}
	batch, err := filetransfer.Prepare([]string{folder}, filetransfer.Limits{MaxFileBytes: 1 << 20, MaxBatchFiles: 10, MaxBatchBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Close()
	source, key := batch.Sources[0], bytes.Repeat([]byte{7}, 32)
	sealed, manifest, err := storedmanifest.SealManifest("request_1", []wire.File{{Basename: source.Basename, Size: source.Size, SHA256: hex.EncodeToString(source.SHA256[:]), Directory: source.Folder != nil}}, key)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := Prepare(t.Context(), "request_1", manifest, batch.Sources, key, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()
	kept, err := io.ReadAll(prepared.Sealed().Reader)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	service, durable := openReceiver(t, root)
	defer durable.Close()
	c := pullConfig(prepared, sealed, key, manifest, service, "https://bucket.example.test")
	asked := 0
	c.URLs = func(context.Context, int, int) ([]teambucket.Authority, error) { asked++; return nil, nil }
	c.Sealed = bytes.NewReader(append(bytes.Clone(kept[:len(kept)-1]), kept[len(kept)-1]^1))
	if err := Pull(t.Context(), c); err == nil {
		t.Fatal("changed bytes were accepted")
	}
	c.Sealed = bytes.NewReader(kept)
	if err := Pull(t.Context(), c); err != nil || asked == 0 {
		t.Fatalf("pull = %v after %d requests to the server", err, asked)
	}
	if got, err := os.ReadFile(filepath.Join(root, "Inbox", "photos", "2026", "boat.txt")); err != nil || string(got) != "sail" {
		t.Fatalf("the folder arrived as %q, %v", got, err)
	}
}
