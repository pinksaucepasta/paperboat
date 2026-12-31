package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox/inboxtest"
	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

func machineChannelFixture(t *testing.T) (*Dispatcher, string, func(Authorization, machinechannel.Request) (json.RawMessage, []byte, string)) {
	t.Helper()
	root := inboxtest.Key(t, t.TempDir())
	d := &Dispatcher{config: DispatcherConfig{InboxPath: func() (string, error) { return root, nil }}}
	return d, root, func(authorization Authorization, request machinechannel.Request) (json.RawMessage, []byte, string) {
		t.Helper()
		payload, _ := json.Marshal(request)
		outcome := d.machineChannel(context.Background(), authorization, payload)
		if outcome.ErrorCode != "" {
			return nil, nil, outcome.ErrorCode
		}
		stream, has, err := d.openMachineStream(context.Background(), authorization, payload, outcome)
		if err != nil {
			t.Fatal(err)
		}
		if !has {
			return outcome.Result, nil, ""
		}
		defer stream.Close()
		var got []byte
		for {
			frame, err := stream.Next(context.Background())
			var end *StreamEnd
			if errors.As(err, &end) {
				return outcome.Result, got, ""
			}
			if err != nil || frame.StartSequence != uint64(request.Offset)+uint64(len(got)) || len(frame.Data) > 64<<10 {
				t.Fatalf("frame at %d: start=%d %v", len(got), frame.StartSequence, err)
			}
			got = append(got, frame.Data...)
		}
	}
}

var machineInbox = Authorization{BrowserMachine: true, BrowserInbox: true}

func TestMachineChannelListsReadsAndDeletesTheInbox(t *testing.T) {
	_, root, call := machineChannelFixture(t)
	content := bytes.Repeat([]byte("0123456789"), 15<<10) // over two 64 KiB frames
	if err := os.WriteFile(filepath.Join(root, "report final.pdf"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	answer, _, code := call(machineInbox, machinechannel.Request{Action: machinechannel.ActionInboxList})
	var listing inboxListing
	if code != "" || json.Unmarshal(answer, &listing) != nil || listing.Total != 1 || listing.Items[0].Name != "report final.pdf" || listing.Items[0].Size != int64(len(content)) {
		t.Fatalf("list %s %q", answer, code)
	}
	read := machinechannel.Request{Action: machinechannel.ActionInboxRead, FileID: listing.Items[0].ID, Length: 100 << 10}
	answer, first, code := call(machineInbox, read)
	var declared machinechannel.InboxRange
	if code != "" || json.Unmarshal(answer, &declared) != nil || declared.Name != "report final.pdf" || declared.Size != int64(len(content)) || declared.Etag == "" || declared.Length != 100<<10 {
		t.Fatalf("read %s %q", answer, code)
	}
	// A resumed read continues the same content from its offset, and the last range ends at the file's end.
	read.Offset, read.Etag = int64(len(first)), declared.Etag
	answer, rest, code := call(machineInbox, read)
	if code != "" || json.Unmarshal(answer, &declared) != nil || declared.Length != int64(len(rest)) || !bytes.Equal(append(first, rest...), content) {
		t.Fatalf("resumed read %s %q: %d+%d bytes", answer, code, len(first), len(rest))
	}
	read.Offset = int64(len(content))
	if _, none, code := call(machineInbox, read); code != "" || len(none) != 0 {
		t.Fatalf("read at the end: %d bytes %q", len(none), code)
	}
	// A file that changed is not continued.
	if err := os.WriteFile(filepath.Join(root, "report final.pdf"), []byte("another file"), 0o600); err != nil {
		t.Fatal(err)
	}
	read.Offset = 4
	if _, _, code := call(machineInbox, read); code != machinechannel.ErrorInboxFileChanged {
		t.Fatalf("changed file: %q", code)
	}
	remove := machinechannel.Request{Action: machinechannel.ActionInboxDelete, FileID: read.FileID}
	if _, _, code := call(machineInbox, remove); code != "" || storedAs(root, "report final.pdf") {
		t.Fatalf("delete: %q", code)
	}
	if _, _, code := call(machineInbox, remove); code != machinechannel.ErrorInboxFileNotFound {
		t.Fatalf("second delete: %q", code)
	}
}

func TestMachineChannelRefusals(t *testing.T) {
	d, root, call := machineChannelFixture(t)
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := inboxtest.FileID("a.txt")
	list := machinechannel.Request{Action: machinechannel.ActionInboxList}
	for name, tc := range map[string]struct {
		authorization Authorization
		request       machinechannel.Request
		code          string
	}{
		"another channel":  {Authorization{BrowserTerminal: true}, list, "not_found_or_forbidden"},
		"no inbox scope":   {Authorization{BrowserMachine: true}, list, "not_found_or_forbidden"},
		"no scope, delete": {Authorization{BrowserMachine: true}, machinechannel.Request{Action: machinechannel.ActionInboxDelete, FileID: id}, "not_found_or_forbidden"},
		"unknown action":   {machineInbox, machinechannel.Request{Action: "shell"}, "invalid_request"},
		"a path for an id": {machineInbox, machinechannel.Request{Action: machinechannel.ActionInboxRead, FileID: "../etc/passwd", Length: 1}, "invalid_request"},
		"over a range":     {machineInbox, machinechannel.Request{Action: machinechannel.ActionInboxRead, FileID: id, Length: machinechannel.MaxInboxRange + 1}, "invalid_request"},
		"past the end":     {machineInbox, machinechannel.Request{Action: machinechannel.ActionInboxRead, FileID: id, Offset: 6, Length: 1}, "invalid_request"},
		"negative offset":  {machineInbox, machinechannel.Request{Action: machinechannel.ActionInboxRead, FileID: id, Offset: -1, Length: 1}, "invalid_request"},
		"a file not there": {machineInbox, machinechannel.Request{Action: machinechannel.ActionInboxRead, FileID: inboxtest.FileID("b.txt"), Length: 1}, machinechannel.ErrorInboxFileNotFound},
	} {
		if _, _, code := call(tc.authorization, tc.request); code != tc.code {
			t.Errorf("%s: %q, want %q", name, code, tc.code)
		}
	}
	for _, name := range []string{".paperboat-receipts.json", ".paperboat-links.json"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, action := range []string{machinechannel.ActionInboxList, machinechannel.ActionInboxRead, machinechannel.ActionInboxDelete} {
			request := machinechannel.Request{Action: action, FileID: inboxtest.FileID(name)}
			if action == machinechannel.ActionInboxRead {
				request.Length = 1
			}
			if _, _, code := call(machineInbox, request); code != machinechannel.ErrorInboxFileNotFound || !storedAs(root, name) {
				t.Errorf("%s of %s: %q", action, name, code)
			}
		}
	}
	d.config.Capabilities = capabilitiesOff{}
	if _, _, code := call(machineInbox, list); code != "capability_disabled" {
		t.Errorf("file receive turned off: %q", code)
	}
}

// Only the Inbox puts the channel into the network log: what a terminals list shows is no connection.
func TestMachineChannelMarksUseByTheInboxOnly(t *testing.T) {
	_, _, call := machineChannelFixture(t)
	used := 0
	authorization := machineInbox
	authorization.ChannelUsed = func() { used++ }
	call(authorization, machinechannel.Request{Action: terminaldetails.Action})
	call(Authorization{BrowserMachine: true, ChannelUsed: authorization.ChannelUsed}, machinechannel.Request{Action: machinechannel.ActionInboxList})
	if used != 0 {
		t.Fatalf("used %d times without reaching the Inbox", used)
	}
	call(authorization, machinechannel.Request{Action: machinechannel.ActionInboxList})
	if used != 1 {
		t.Fatalf("used %d times, want 1", used)
	}
}

// The channel's credential opens the channel's own requests only, on the browser endpoint only, with the scopes the
// server signed.
func TestMachineChannelCredentialIsExact(t *testing.T) {
	good := auth.Claims{CredentialClass: machinechannel.CredentialClass, Scope: machinechannel.Scopes(true), EnvironmentID: "env_1", MachineID: "machine_1", UserID: "usr_1", AccountID: "usr_1", BrowserAttachmentID: "att_1", BrowserPublicKeySHA256: "digest", Subject: "usr_1", JTI: "jti"}
	authorize := func(claims auth.Claims, frame protocol.Frame) (Authorization, error) {
		authorizer := &CredentialAuthorizer{Verifier: claimsVerifier{claims}, Resolver: anyPolicy{}, Token: "token"}
		return authorizer.Authorize(context.Background(), frame)
	}
	request := protocol.Frame{Type: "request", Capability: machinechannel.Capability}
	if a, err := authorize(good, request); err != nil || !a.BrowserMachine || !a.BrowserInbox || a.ClientID != "att_1" || a.BrowserTerminal || a.BrowserInspector {
		t.Fatalf("authorization %+v %v", a, err)
	}
	noInbox := good
	noInbox.Scope = machinechannel.Scopes(false)
	if a, err := authorize(noInbox, request); err != nil || a.BrowserInbox {
		t.Fatalf("without the Inbox scope: %+v %v", a, err)
	}
	for name, mutate := range map[string]func(*auth.Claims, *protocol.Frame){
		"terminal frame":   func(_ *auth.Claims, f *protocol.Frame) { f.Capability = "terminal.v1" },
		"file upload":      func(_ *auth.Claims, f *protocol.Frame) { f.Capability = "file-transfer.v1" },
		"inspector frame":  func(_ *auth.Claims, f *protocol.Frame) { f.Capability = "inspector.v1" },
		"another class":    func(c *auth.Claims, _ *protocol.Frame) { c.CredentialClass = "browser_inspector_operation" },
		"unknown scope":    func(c *auth.Claims, _ *protocol.Frame) { c.Scope = []string{machinechannel.ScopeInbox} },
		"no browser":       func(c *auth.Claims, _ *protocol.Frame) { c.BrowserAttachmentID = "" },
		"names a terminal": func(c *auth.Claims, _ *protocol.Frame) { c.SessionID = "ses_1" },
		"for someone else": func(c *auth.Claims, _ *protocol.Frame) { c.AccountID = "usr_2" },
	} {
		claims, frame := good, request
		mutate(&claims, &frame)
		if a, err := authorize(claims, frame); err == nil {
			t.Errorf("%s: admitted %+v", name, a)
		}
	}
}

type claimsVerifier struct{ claims auth.Claims }

func (v claimsVerifier) Verify(context.Context, string, auth.Policy) (auth.Claims, error) {
	return v.claims, nil
}

type anyPolicy struct{}

func (anyPolicy) Policy(protocol.Frame) (auth.Policy, error) { return auth.Policy{}, nil }

func TestMachineChannelBrowsesReadsAndDeletesAFolder(t *testing.T) {
	d, root, call := machineChannelFixture(t)
	big := bytes.Repeat([]byte("0123456789"), 15<<10)
	for name, body := range map[string][]byte{"project/a.txt": []byte("hello"), "project/src/big.bin": big, "project/.env": []byte("secret")} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, body, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	linked := os.Symlink("a.txt", filepath.Join(root, "project", "link.txt")) == nil // Windows may refuse links
	id := inboxtest.FileID("project")
	list := func(request machinechannel.Request) inboxListing {
		t.Helper()
		request.Action = machinechannel.ActionInboxList
		answer, _, code := call(machineInbox, request)
		var listing inboxListing
		if code != "" || json.Unmarshal(answer, &listing) != nil {
			t.Fatalf("list %s %q", answer, code)
		}
		return listing
	}
	if top := list(machinechannel.Request{}); top.Total != 1 || !top.Items[0].Folder || top.Items[0].Items != 3 || top.LeftOut {
		t.Fatalf("inbox %+v", top)
	}
	inside := list(machinechannel.Request{FileID: id})
	if inside.Total != 3 || inside.Items[0].Name != "src" || !inside.Items[0].Folder || inside.Items[1].Name != ".env" || inside.Items[2].Name != "a.txt" || inside.LeftOut != linked {
		t.Fatalf("folder %+v", inside)
	}
	nested := list(machinechannel.Request{FileID: inside.Items[0].ID})
	if nested.Total != 1 || nested.Items[0].Name != "big.bin" || nested.LeftOut {
		t.Fatalf("nested %+v", nested)
	}
	if _, got, code := call(machineInbox, machinechannel.Request{Action: machinechannel.ActionInboxRead, FileID: nested.Items[0].ID, Length: machinechannel.MaxInboxRange}); code != "" || !bytes.Equal(got, big) {
		t.Fatalf("a file in the folder: %d bytes %q", len(got), code)
	}
	if _, got, code := call(machineInbox, machinechannel.Request{Action: machinechannel.ActionInboxRead, FileID: inside.Items[1].ID, Length: 100}); code != "" || string(got) != "secret" {
		t.Fatalf(".env: %q %q", got, code)
	}

	// The whole folder, in two ranges of the same zip.
	read := machinechannel.Request{Action: machinechannel.ActionInboxRead, FileID: id, Length: 100_000}
	answer, first, code := call(machineInbox, read)
	var declared machinechannel.InboxRange
	if code != "" || json.Unmarshal(answer, &declared) != nil || declared.Name != "project.zip" || declared.Etag == "" {
		t.Fatalf("%s %q", answer, code)
	}
	read.Offset, read.Length, read.Etag = 100_000, machinechannel.MaxInboxRange, declared.Etag
	_, rest, code := call(machineInbox, read)
	if code != "" || int64(len(first)+len(rest)) != declared.Size {
		t.Fatalf("%d and %d of %d bytes, %q", len(first), len(rest), declared.Size, code)
	}
	whole := append(first, rest...)
	archive, err := zip.NewReader(bytes.NewReader(whole), int64(len(whole)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range archive.File {
		names = append(names, entry.Name)
		content, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, content); err != nil { // checks the crc
			t.Errorf("%s: %v", entry.Name, err)
		}
		content.Close()
	}
	if !slices.Equal(names, []string{"project/", "project/.env", "project/a.txt", "project/src/", "project/src/big.bin"}) {
		t.Fatalf("zip holds %q", names)
	}
	d.inboxArchives.archives = nil // forgotten: the unchanged folder is laid out the same
	if _, again, code := call(machineInbox, read); code != "" || !bytes.Equal(again, rest) {
		t.Fatalf("after it was forgotten: %d bytes %q", len(again), code)
	}
	if err := os.WriteFile(filepath.Join(root, "project", "b.txt"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.inboxArchives.archives = nil
	if _, _, code := call(machineInbox, read); code != machinechannel.ErrorInboxFileChanged {
		t.Fatalf("a changed folder: %q", code)
	}

	for name, tc := range map[string]struct {
		request machinechannel.Request
		code    string
	}{
		"out of the folder":   {machinechannel.Request{Action: machinechannel.ActionInboxRead, FileID: inboxtest.FileID("project/../project/a.txt"), Length: 1}, machinechannel.ErrorInboxFileNotFound},
		"a link in it":        {machinechannel.Request{Action: machinechannel.ActionInboxRead, FileID: inboxtest.FileID("project/link.txt"), Length: 1}, machinechannel.ErrorInboxFileNotFound},
		"a listing of a file": {machinechannel.Request{Action: machinechannel.ActionInboxList, FileID: inside.Items[2].ID}, machinechannel.ErrorInboxFileNotFound},
		"a path for an id":    {machinechannel.Request{Action: machinechannel.ActionInboxList, FileID: "project/src"}, "invalid_request"},
	} {
		if _, _, code := call(machineInbox, tc.request); code != tc.code {
			t.Errorf("%s: %q, want %q", name, code, tc.code)
		}
	}
	if _, _, code := call(Authorization{BrowserMachine: true}, machinechannel.Request{Action: machinechannel.ActionInboxList, FileID: id}); code != "not_found_or_forbidden" {
		t.Errorf("without the inbox scope: %q", code)
	}
	if _, _, code := call(machineInbox, machinechannel.Request{Action: machinechannel.ActionInboxDelete, FileID: id}); code != "" {
		t.Fatalf("delete: %q", code)
	}
	if _, err := os.Stat(filepath.Join(root, "project")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the folder is still there: %v", err)
	}
}

func TestInboxArchivesForgetTheLeastRecentlyUsed(t *testing.T) {
	root, cache := inboxtest.Key(t, t.TempDir()), &inboxArchives{}
	layout := func(name string) *sharedfolder.Archive {
		t.Helper()
		time.Sleep(2 * time.Millisecond) // uses that a coarse clock tells apart
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
		archive, err := cache.archive(root, inboxtest.FileID(name), name, "")
		if err != nil {
			t.Fatal(err)
		}
		return archive
	}
	first, second := layout("0"), layout("1")
	for _, name := range []string{"2", "3"} {
		layout(name)
	}
	if layout("0") != first {
		t.Fatal("an unchanged folder was laid out anew, without the crcs read before")
	}
	layout("4")
	if cache.use(inboxArchiveEtag(first), root, inboxtest.FileID("0")) == nil || cache.use(inboxArchiveEtag(second), root, inboxtest.FileID("1")) != nil {
		t.Fatal("the least recently used one is not the one forgotten")
	}
}

func TestInboxArchivesKeepTheCRCsOfTheNewestDownloads(t *testing.T) {
	root := inboxtest.Key(t, t.TempDir())
	cache := &inboxArchives{sums: filepath.Join(t.TempDir(), "inbox-sums")}
	if err := os.MkdirAll(cache.sums, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range maxInboxSums + 4 {
		path, at := filepath.Join(cache.sums, fmt.Sprintf("old%02d", i)), time.Now().Add(-time.Duration(i+1)*time.Hour)
		if err := errors.Join(os.WriteFile(path, nil, 0o600), os.Chtimes(path, at, at)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.Mkdir(filepath.Join(root, "folder"), 0o700), os.WriteFile(filepath.Join(root, "folder", "a.txt"), []byte("hello"), 0o600)); err != nil {
		t.Fatal(err)
	}
	archive, err := cache.archive(root, inboxtest.FileID("folder"), "folder", "")
	if err != nil {
		t.Fatal(err)
	}
	reader := archive.Reader(t.Context())
	defer reader.Close()
	if _, err := io.Copy(io.Discard, io.NewSectionReader(reader, 0, archive.Size)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(cache.sums, archive.Tag)); err != nil || info.Size() == 0 {
		t.Fatalf("no crcs kept: %v", err)
	}
	if entries, err := os.ReadDir(cache.sums); err != nil || len(entries) != maxInboxSums {
		t.Fatalf("%d crc files, want %d (%v)", len(entries), maxInboxSums, err)
	}
	if _, err := os.Stat(filepath.Join(cache.sums, "old00")); err != nil {
		t.Fatalf("a recent download's crcs were removed: %v", err)
	}
}
