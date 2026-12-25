package filetransfer

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A hidden file is a file like any other. Only the Inbox's own names are special: what arrives under one is numbered,
// whether ours exists (and stays as it was) or not (and is not created by the sender).
func TestHiddenFilesArriveAndTheInboxsOwnNamesAreNeverTaken(t *testing.T) {
	service, _, _ := newService(t)
	inbox := t.TempDir()
	service.config.PublishRoot = func() (string, error) { return inbox, nil }
	ours := filepath.Join(inbox, ".paperboat-receipts.json")
	if err := os.WriteFile(ours, []byte("ours"), 0o600); err != nil {
		t.Fatal(err)
	}
	folder := buildTar(t, tarItem{name: "d/", typ: tar.TypeDir}, tarItem{name: "d/.env", body: "nested"},
		tarItem{name: ".env", body: "inside"}, tarItem{name: ".paperboat-receipts.json", body: "theirs"})
	sends := []struct {
		name, want string
		data       []byte
		folder     bool
	}{
		{name: ".env", want: ".env", data: []byte("secret")},
		{name: ".paperboat-receipts.json", want: ".paperboat-receipts (2).json", data: []byte("planted")},
		{name: ".paperboat-links.json", want: ".paperboat-links (2).json", data: []byte("planted")},
		{name: ".paperboat-saved.json", want: ".paperboat-saved (2).json", data: folder, folder: true},
		{name: "proj", want: "proj", data: folder, folder: true},
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		sends = append(sends, struct {
			name, want string
			data       []byte
			folder     bool
		}{name: ".Paperboat-Receipts.LOCK", want: ".Paperboat-Receipts (2).LOCK", data: []byte("planted")})
	}
	request := requestFor(nil)
	request.Files = nil
	for _, send := range sends {
		request.Files = append(request.Files, File{Basename: send.name, Size: int64(len(send.data)), SHA256: digest(send.data), Directory: send.folder})
	}
	created, err := service.Create(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	for i, send := range sends { // a batch completes whole
		if _, err := service.Append(context.Background(), created[i].ID, 0, bytes.NewReader(send.data)); err != nil {
			t.Fatalf("%s: %v", send.name, err)
		}
	}
	for i, send := range sends {
		id := created[i].ID
		if _, err := service.Complete(context.Background(), id); err != nil {
			t.Fatalf("%s: %v", send.name, err)
		}
		path, err := service.PublishedPath(context.Background(), id)
		if err != nil || path != filepath.Join(inbox, send.want) {
			t.Fatalf("%s: PublishedPath = %q, %v; want %s", send.name, path, err, send.want)
		}
	}
	for rel, want := range map[string]string{
		".env": "secret", ".paperboat-receipts.json": "ours",
		"proj/.env": "inside", "proj/d/.env": "nested", "proj/.paperboat-receipts.json": "theirs",
	} {
		if got, err := os.ReadFile(filepath.Join(inbox, filepath.FromSlash(rel))); err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v; want %q", rel, got, err, want)
		}
	}
	for _, name := range []string{".paperboat-links.json", ".paperboat-saved.json"} {
		if _, err := os.Lstat(filepath.Join(inbox, name)); !os.IsNotExist(err) {
			t.Fatalf("a sender created %s: %v", name, err)
		}
	}
}
