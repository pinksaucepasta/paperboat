package inbox

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/filelock"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/folderunpack"
)

const folderTransfer = "transfer_00000000-0000-4000-8000-0000000000f0"

type tarEntry struct {
	name, body string
	typ        byte
}

func folderTar(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buffer bytes.Buffer
	archive := tar.NewWriter(&buffer)
	for _, entry := range entries {
		header := &tar.Header{Name: entry.name, Typeflag: entry.typ, Mode: 0o777, Size: int64(len(entry.body))}
		if entry.typ == 0 {
			header.Typeflag = tar.TypeReg
		}
		if header.Typeflag == tar.TypeSymlink {
			header.Linkname, header.Size = "/etc/passwd", 0
		}
		if err := archive.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Size > 0 {
			if _, err := archive.Write([]byte(entry.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func goodFolder(t *testing.T) []byte {
	return folderTar(t, tarEntry{name: "sub/", typ: tar.TypeDir}, tarEntry{name: "sub/a.txt", body: "alpha"},
		tarEntry{name: ".env", body: "hidden"}, tarEntry{name: "empty/", typ: tar.TypeDir})
}

// folderInbox is an Inbox that a machine holding data serves, and the manifest of that folder.
func folderInbox(t *testing.T, data []byte) (*Inbox, *fakeClient, string, filetransfer.Manifest) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "Paperboat Inbox")
	client := &fakeClient{data: data}
	receiver, err := New(Config{Client: client, MachineID: "machine_local", SessionID: "session_1", Path: root})
	if err != nil {
		t.Fatal(err)
	}
	item := manifest(folderTransfer, "proj", data)
	item.Directory = true
	return receiver, client, receiver.config.Path, item
}

// names lists what root holds besides the Inbox's receipt journal and the locks.
func names(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, entry := range entries {
		if name := entry.Name(); name != journalName && !(OwnedFileName(name) && strings.HasSuffix(name, transferLockSuffix)) {
			found = append(found, name)
		}
	}
	return found
}

func expectFolder(t *testing.T, root, name string) {
	t.Helper()
	for rel, want := range map[string]string{"sub/a.txt": "alpha", ".env": "hidden"} {
		got, err := os.ReadFile(filepath.Join(root, name, filepath.FromSlash(rel)))
		if err != nil || string(got) != want {
			t.Fatalf("%s/%s = %q, %v", name, rel, got, err)
		}
	}
	if info, err := os.Stat(filepath.Join(root, name, "empty")); err != nil || !info.IsDir() {
		t.Fatalf("the empty folder was not kept: %v", err)
	}
}

func deliver(t *testing.T, receiver *Inbox, item filetransfer.Manifest, want string) {
	t.Helper()
	path, err := receiver.Deliver(context.Background(), item)
	if err != nil || path != "Paperboat Inbox/"+want {
		t.Fatalf("Deliver = %q, %v; want %s", path, err, want)
	}
}

func TestDeliverUnpacksAFolderOnce(t *testing.T) {
	data := goodFolder(t)
	receiver, client, root, item := folderInbox(t, data)
	deliver(t, receiver, item, "proj")
	expectFolder(t, root, "proj")
	deliver(t, receiver, item, "proj")
	if got := names(t, root); len(got) != 1 || client.contentCalls != 1 {
		t.Fatalf("Inbox = %v after %d downloads; want only the folder", got, client.contentCalls)
	}
	// A crash after the rename, before the tar was removed.
	part := filepath.Join(root, transferPartPrefix+folderTransfer+transferPartSuffix)
	if err := os.WriteFile(part, data, 0o600); err != nil {
		t.Fatal(err)
	}
	deliver(t, receiver, item, "proj")
	if got := names(t, root); len(got) != 1 || client.contentCalls != 1 {
		t.Fatalf("Inbox = %v after %d downloads; want only the folder", got, client.contentCalls)
	}
}

func TestDeliverNumbersAFolderWhoseNameIsTaken(t *testing.T) {
	receiver, _, root, item := folderInbox(t, goodFolder(t))
	if err := os.Mkdir(filepath.Join(root, "proj"), 0o700); err != nil {
		t.Fatal(err)
	}
	deliver(t, receiver, item, "proj (2)")
	expectFolder(t, root, "proj (2)")
	if entries, _ := os.ReadDir(filepath.Join(root, "proj")); len(entries) != 0 {
		t.Fatal("the folder that was already there was written into")
	}
}

// The receipt was written but the folder never renamed; with the name free it is used, else the next one, and what a
// killed unpacking left is replaced.
func TestDeliverStartsAnUnfinishedFolderAgain(t *testing.T) {
	for _, taken := range []bool{false, true} {
		data := goodFolder(t)
		receiver, client, root, item := folderInbox(t, data)
		receipts := journal{Version: 1, Entries: map[string]receipt{item.TransferID: {Digest: item.SHA256, Path: "Paperboat Inbox/proj", At: time.Now().UTC()}}}
		if err := saveJournal(root, receipts); err != nil {
			t.Fatal(err)
		}
		staging := filepath.Join(root, unpackPrefix+folderTransfer)
		if err := os.MkdirAll(filepath.Join(staging, "stale"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, transferPartPrefix+folderTransfer+transferPartSuffix), data, 0o600); err != nil {
			t.Fatal(err)
		}
		want := "proj"
		if taken {
			want = "proj (2)"
			if err := os.Mkdir(filepath.Join(root, "proj"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		deliver(t, receiver, item, want)
		expectFolder(t, root, want)
		if _, err := os.Lstat(staging); !os.IsNotExist(err) || client.contentCalls != 0 {
			t.Fatalf("unfinished unpacking left (%v) or downloaded again (%d)", err, client.contentCalls)
		}
		if _, err := os.Lstat(filepath.Join(root, want, "stale")); !os.IsNotExist(err) {
			t.Fatalf("the unfinished unpacking was reused: %v", err)
		}
	}
}

func TestDeliverRefusesAFolderWholeAndLeavesNothing(t *testing.T) {
	damaged := goodFolder(t)[:700]
	for name, data := range map[string][]byte{
		"damaged": damaged,
		"link":    folderTar(t, tarEntry{name: "l", typ: tar.TypeSymlink}),
		"..":      folderTar(t, tarEntry{name: "d/", typ: tar.TypeDir}, tarEntry{name: "d/../../x", body: "x"}),
	} {
		receiver, _, root, item := folderInbox(t, data)
		if _, err := receiver.Deliver(context.Background(), item); err == nil || errorCode(err) != "invalid_path" {
			t.Fatalf("%s: err = %v (%s)", name, err, errorCode(err))
		}
		if got := names(t, root); len(got) != 0 {
			t.Fatalf("%s left %v", name, got)
		}
		if receipts, err := loadJournal(root); err != nil || len(receipts.Entries) != 0 {
			t.Fatalf("%s left a receipt: %v %v", name, receipts.Entries, err)
		}
		if _, err := os.Lstat(filepath.Join(filepath.Dir(root), "x")); !os.IsNotExist(err) {
			t.Fatalf("%s wrote outside the Inbox: %v", name, err)
		}
	}
}

func TestDeliverOfAFolderOnAFullDiskLeavesNothing(t *testing.T) {
	create := folderunpack.Create
	defer func() { folderunpack.Create = create }()
	created := 0
	folderunpack.Create = func(path string) (*os.File, error) {
		if created++; created == 2 {
			return nil, syscall.ENOSPC
		}
		return create(path)
	}
	receiver, _, root, item := folderInbox(t, goodFolder(t))
	if _, err := receiver.Deliver(context.Background(), item); err == nil || errorCode(err) != "storage_unavailable" {
		t.Fatalf("err = %v", err)
	}
	if got := names(t, root); len(got) != 0 {
		t.Fatalf("left %v", got)
	}
}

func TestUnfinishedFoldersAreSweptOnlyWhenNoDeliveryRuns(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Paperboat Inbox")
	leftover := filepath.Join(root, unpackPrefix+folderTransfer, "sub")
	users := filepath.Join(root, unpackPrefix+"notes")
	for _, path := range []string{leftover, users} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	unlock, err := filelock.Lock(context.Background(), filepath.Join(root, journalLockName))
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleStaging(root, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(leftover); err != nil {
		t.Fatalf("a folder being unpacked was removed: %v", err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleStaging(root, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(leftover)); !os.IsNotExist(err) {
		t.Fatalf("the leftover stayed: %v", err)
	}
	if _, err := os.Stat(users); err != nil {
		t.Fatalf("a user's folder was removed: %v", err)
	}
	if err := os.Remove(users); err != nil {
		t.Fatal(err)
	}
	// A killed `pb send` to this computer: no lock says whether it still runs, its age does.
	sent := filepath.Join(root, SelfFolderPrefix+"0123456789abcdef")
	if err := os.MkdirAll(sent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleStaging(root, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sent); err != nil {
		t.Fatalf("a running send lost its folder: %v", err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(sent, old, old); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleStaging(root, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sent); !os.IsNotExist(err) {
		t.Fatalf("a killed send's folder stayed: %v", err)
	}
	// Uninstall takes an Inbox holding only an unfinished unpacking for empty.
	if err := os.MkdirAll(leftover, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "a.txt"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if kept := Settle([]string{root}); len(kept) != 0 {
		t.Fatalf("kept %v", kept)
	}
}
