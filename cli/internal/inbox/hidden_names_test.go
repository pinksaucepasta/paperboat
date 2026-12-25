package inbox

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A hidden file is a file like any other. Only the Inbox's own names are special: what arrives under one is numbered,
// whether ours exists (and stays as it was) or not (and is not created by the sender).
func TestHiddenFilesArriveAndOwnNamesAreNumbered(t *testing.T) {
	data := []byte("received")
	receiver, client, root, _ := folderInbox(t, data)
	folded := runtime.GOOS == "windows" || runtime.GOOS == "darwin"
	for index, send := range []struct{ name, want string }{
		{".env", ".env"},
		{".env", ".env (2)"},
		{".paperboat-receipts.json", ".paperboat-receipts (2).json"}, // the journal is there by now
		{".paperboat-links.json", ".paperboat-links (2).json"},       // and these never were
		{".paperboat-saved.json", ".paperboat-saved (2).json"},
		{".Paperboat-Links.LOCK", map[bool]string{true: ".Paperboat-Links (2).LOCK", false: ".Paperboat-Links.LOCK"}[folded]},
	} {
		item := manifest("transfer_00000000-0000-4000-8000-00000000010"+string(rune('0'+index)), send.name, data)
		deliver(t, receiver, item, send.want)
		if got, err := os.ReadFile(filepath.Join(root, send.want)); err != nil || string(got) != "received" {
			t.Fatalf("%s = %q, %v", send.want, got, err)
		}
	}
	client.data = goodFolder(t)
	folder := manifest("transfer_00000000-0000-4000-8000-000000000110", ".paperboat-receipts.lock", client.data)
	folder.Directory = true
	deliver(t, receiver, folder, ".paperboat-receipts (2).lock")
	expectFolder(t, root, ".paperboat-receipts (2).lock")
	receipts, err := loadJournal(root)
	if err != nil || len(receipts.Entries) != 7 {
		t.Fatalf("the Inbox's journal holds %v (%v)", receipts.Entries, err)
	}
	for _, name := range []string{".paperboat-links.json", ".paperboat-links.lock", ".paperboat-saved.json"} {
		if _, err := os.Lstat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("a sender created %s: %v", name, err)
		}
	}
	// The same through Deliver, which a send to this computer takes.
	digest := sha256.Sum256(data)
	for name, want := range map[string]string{".npmrc": ".npmrc", ".paperboat-delivery-0123456789abcdef": ".paperboat-delivery-0123456789abcdef (2)"} {
		path, err := Deliver(root, name, int64(len(data)), digest, strings.NewReader(string(data)))
		if err != nil || filepath.Base(path) != want {
			t.Fatalf("Deliver %s = %q, %v; want %s", name, path, err, want)
		}
	}
	if _, err := receiver.Deliver(context.Background(), manifest("transfer_00000000-0000-4000-8000-000000000111", "..", data)); err == nil {
		t.Fatal(`".." was delivered`)
	}
}
