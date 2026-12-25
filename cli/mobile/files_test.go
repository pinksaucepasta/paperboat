//go:build linux

package mobile

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// eventPlatform collects events from the core's goroutines.
type eventPlatform struct {
	fakePlatform
	events chan map[string]any
}

func (p *eventPlatform) Event(line string) {
	var event map[string]any
	if json.Unmarshal([]byte(line), &event) == nil {
		p.events <- event
	}
}

func sendCore(t *testing.T) (*Core, *eventPlatform) {
	t.Helper()
	p := &eventPlatform{events: make(chan map[string]any, 256)}
	c, err := New(t.TempDir(), "https://api.example.test", "Test device", p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c, p
}

// detachedFD opens a file and hands back a duplicate descriptor, as Kotlin's ParcelFileDescriptor.detachFd does.
func detachedFD(t *testing.T, name, content string) int {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fd, err := syscall.Dup(int(f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	return fd
}

func fdOpen(fd int) bool {
	var st syscall.Stat_t
	return syscall.Fstat(fd, &st) == nil
}

func waitTransfer(t *testing.T, p *eventPlatform, state string) map[string]any {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case event := <-p.events:
			if event["type"] == "transfer" && event["state"] == state {
				return event
			}
		case <-deadline:
			t.Fatalf("no %s transfer event", state)
		}
	}
}

// idle waits until a reported send has released its runner (the failed event comes just before).
func idle(t *testing.T, c *Core, id string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		c.mu.Lock()
		tr := c.transfers[id]
		c.mu.Unlock()
		if tr != nil && !tr.running() {
			return
		}
	}
	t.Fatal("the send kept running")
}

func TestSendFilesRefusesBadInputAndClosesTheFiles(t *testing.T) {
	c, _ := sendCore(t)
	for _, name := range []string{"../escape", ".", "..", "/", "", "a/b"} {
		fd := detachedFD(t, "f.txt", "x")
		body, _ := json.Marshal([]map[string]any{{"fd": fd, "name": name, "size": 1}})
		if _, err := c.SendFiles("mch_1", string(body)); err == nil || !strings.Contains(err.Error(), "invalid_request") {
			t.Fatalf("name %q: %v", name, err)
		}
		if fdOpen(fd) {
			t.Fatalf("name %q left the file open", name)
		}
	}
	if _, err := c.SendFiles("mch_1", "[]"); err == nil {
		t.Fatal("an empty pick was accepted")
	}
	fd := detachedFD(t, "f.txt", "x")
	if _, err := c.SendFiles("", fmt.Sprintf(`[{"fd":%d,"name":"f.txt","size":1}]`, fd)); err == nil || fdOpen(fd) {
		t.Fatalf("no machine: %v", err)
	}
}

// A hidden file is a normal file: it is taken and sent under its own name.
func TestSendTakesAHiddenFile(t *testing.T) {
	c, _ := sendCore(t)
	tr := &transfer{machineID: "mch_1"}
	if err := c.openFiles(tr, fmt.Sprintf(`[{"fd":%d,"name":".env","size":1}]`, detachedFD(t, ".env", "x"))); err != nil {
		t.Fatal(err)
	}
	defer tr.closeFiles()
	if err := tr.hash("linux"); err != nil || tr.name != ".env" || tr.sources[0].Basename != ".env" {
		t.Fatalf("name %q, sources %+v, %v", tr.name, tr.sources, err)
	}
}

// transferID reads the transfer id out of SendFiles' JSON result.
func transferID(t *testing.T) func(string, error) string {
	return func(out string, err error) string {
		t.Helper()
		var result struct {
			TransferID string `json:"transferId"`
		}
		if err != nil || json.Unmarshal([]byte(out), &result) != nil || result.TransferID == "" {
			t.Fatalf("SendFiles = %q, %v; want {\"transferId\": ...}", out, err)
		}
		return result.TransferID
	}
}

func TestSendFilesSignedOutKeepsNothing(t *testing.T) {
	c, _ := sendCore(t)
	fd := detachedFD(t, "photo.jpg", "hello")
	if _, err := c.SendFiles("mch_1", fmt.Sprintf(`[{"fd":%d,"name":"photo.jpg","size":5}]`, fd)); err == nil || !strings.Contains(err.Error(), `"signed_out"`) {
		t.Fatalf("signed-out send = %v; want signed_out", err)
	}
	c.mu.Lock()
	kept := len(c.transfers)
	c.mu.Unlock()
	if fdOpen(fd) || kept != 0 {
		t.Fatalf("a signed-out send kept %d transfers or its file open", kept)
	}
}

func TestSendFilesFailsKeepsForRetryAndCancelFreesIt(t *testing.T) {
	c, ap := apiCore(t, func(w http.ResponseWriter, _ *http.Request) { refuse(w, http.StatusBadRequest, "invalid_request") })
	p := &ap.eventPlatform
	fd := detachedFD(t, "photo.jpg", "hello")
	// The result is the contract's {transferId} (phone test 2026-12-15: a bare id failed Dart's map decode and the
	// app said "something went wrong" for a send that had started).
	id := transferID(t)(c.SendFiles("mch_1", fmt.Sprintf(`[{"fd":%d,"name":"photo.jpg","size":5}]`, fd)))
	if event := waitTransfer(t, p, "failed"); event["transferId"] != id || event["machineId"] != "mch_1" || event["name"] != "photo.jpg" || event["message"] == "" {
		t.Fatalf("failed event = %v", event)
	}
	if !fdOpen(fd) {
		t.Fatal("a failed send closed its files before Retry or Cancel")
	}
	idle(t, c, id)
	// The same machine refuses a second send only while the first runs; a failed one does not block.
	fd2 := detachedFD(t, "b.txt", "b")
	id2 := transferID(t)(c.SendFiles("mch_1", fmt.Sprintf(`[{"fd":%d,"name":"b.txt","size":1}]`, fd2)))
	waitTransfer(t, p, "failed")
	idle(t, c, id2)
	for _, transfer := range []string{id, id2} {
		if _, err := c.Call("files.cancel", fmt.Sprintf(`{"transferId":%q}`, transfer)); err != nil {
			t.Fatal(err)
		}
		waitTransfer(t, p, "cancelled")
	}
	if fdOpen(fd) || fdOpen(fd2) {
		t.Fatal("cancel left files open")
	}
	if _, err := c.Call("files.retry", fmt.Sprintf(`{"transferId":%q}`, id)); err == nil || !strings.Contains(err.Error(), "not_found") {
		t.Fatalf("retry of a cancelled send: %v", err)
	}
}

func TestSendHashRewindsAndRenamesForTheReceiver(t *testing.T) {
	fd := detachedFD(t, "x.txt", "hello world")
	tr := &transfer{files: []*os.File{os.NewFile(uintptr(fd), "what?.txt")}}
	defer tr.closeFiles()
	if err := tr.hash("windows"); err != nil {
		t.Fatal(err)
	}
	src := tr.sources[0]
	if src.Size != 11 || tr.size != 11 || src.SHA256 != sha256.Sum256([]byte("hello world")) || src.Basename == "what?.txt" {
		t.Fatalf("source = %+v", src)
	}
	if rest, _ := io.ReadAll(src.Reader); string(rest) != "hello world" {
		t.Fatal("the file was not rewound for sending")
	}
}

// A picked folder goes out as pb send's folder, its files opened only while they are read, and is named for the receiver.
func TestSendFolderIsPackedFromWhatThePhoneOpens(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"one": "first", "two": strings.Repeat("2", 700)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	platform, open := &fakePlatform{}, 0
	tr := &transfer{files: []*os.File{nil}, openFile: func(uri string) (int, error) { open++; return platform.OpenFile(uri) }}
	tr.folders = map[int]sendFile{0: {Name: "photos", Folder: []sendFolderEntry{
		{Path: "b/two?.txt", URI: filepath.Join(dir, "two"), Size: 700},
		{Path: "empty"}, {Path: "b"},
		{Path: "a.txt", URI: filepath.Join(dir, "one"), Size: 5},
	}}}
	if err := tr.hash("windows"); err != nil {
		t.Fatal(err)
	}
	source := tr.sources[0]
	if source.Folder == nil || source.Basename != "photos" || tr.size != source.Size {
		t.Fatalf("source = %+v", source)
	}
	digest := sha256.New()
	archive := tar.NewReader(io.TeeReader(source.Reader, digest))
	var names []string
	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, header.Name)
	}
	if _, err := io.Copy(digest, source.Reader); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names, "|"); got != "a.txt|b/|b/two_.txt|empty/" || [32]byte(digest.Sum(nil)) != source.SHA256 {
		t.Fatalf("entries %s, or the bytes sent are not the ones hashed", got)
	}
	if open != 4 { // two files, read once for the hash and once for sending
		t.Fatalf("opened %d files", open)
	}
	tr.closeFiles()

	tr = &transfer{files: []*os.File{nil}, openFile: platform.OpenFile, folders: map[int]sendFile{0: {Name: "photos", Folder: []sendFolderEntry{{Path: "a.txt", URI: filepath.Join(dir, "one"), Size: 9}}}}}
	if err := tr.hash("linux"); err == nil || !strings.Contains(err.Error(), "a.txt in photos changed") {
		t.Fatalf("a file of another size: %v", err)
	}
}

func TestSendProgressIsThrottled(t *testing.T) {
	c, p := sendCore(t)
	tr := &transfer{id: "x_1", machineID: "mch_1", name: "a", size: 1000, sent: map[string]int64{}}
	for i := 1; i <= 100; i++ {
		c.progress(tr, "ft_1", int64(i*5))
		c.progress(tr, "ft_2", int64(i*5))
	}
	if n := len(p.events); n > 2 {
		t.Fatalf("%d progress events in a burst; want at most one per 100 ms", n)
	}
	if got := tr.committed(); got != 1000 {
		t.Fatalf("committed = %d, want 1000", got)
	}
}
