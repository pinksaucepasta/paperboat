package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/inbox/inboxtest"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
)

func TestInboxSendRunsOnceAndOutlivesItsAsker(t *testing.T) {
	d, root, call := machineChannelFixture(t)
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	type started struct{ user, machine, path string }
	starts, finish := make(chan started, 2), make(chan error)
	d.config.SendInboxFile = func(_ context.Context, user, machine, _, inboxRoot, path string, sent func(int64)) error {
		sent(3)
		starts <- started{user, machine, filepath.Join(inboxRoot, path)}
		return <-finish
	}
	asker := machineInbox
	asker.UserID = "usr_1"
	ask := machinechannel.Request{Action: machinechannel.ActionInboxSend, FileID: inboxtest.FileID("a.txt"), SendID: "0123456789abcdef", MachineID: "machine_2"}
	state := func() machinechannel.InboxSend {
		t.Helper()
		answer, _, code := call(asker, ask)
		var state machinechannel.InboxSend
		if code != "" || json.Unmarshal(answer, &state) != nil {
			t.Fatalf("%s %q", answer, code)
		}
		return state
	}
	ends := func(want machinechannel.InboxSend) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for got := state(); got != want; got = state() {
			if time.Now().After(deadline) {
				t.Fatalf("%+v, want %+v", got, want)
			}
			time.Sleep(time.Millisecond)
		}
	}
	state()
	if got := <-starts; got != (started{"usr_1", "machine_2", filepath.Join(root, "a.txt")}) {
		t.Fatalf("%+v", got)
	}
	ends(machinechannel.InboxSend{State: machinechannel.InboxSendSending, Sent: 3, Size: 5})
	finish <- nil
	ends(machinechannel.InboxSend{State: machinechannel.InboxSendSent, Sent: 5, Size: 5})
	if len(starts) != 0 {
		t.Fatal("asking again started a second send")
	}

	ask.SendID = "failing-0123456789"
	state()
	<-starts
	finish <- InboxSendFailed{Code: "machine_offline"}
	ends(machinechannel.InboxSend{State: machinechannel.InboxSendFailed, Sent: 3, Size: 5, Error: "machine_offline"})

	ask.SendID = "signed-out-0123456789"
	state()
	<-starts
	finish <- ErrInboxSendNotSignedIn
	deadline := time.Now().Add(10 * time.Second)
	got := state()
	for ; got.SHA256 == "" && time.Now().Before(deadline); got = state() {
		time.Sleep(time.Millisecond)
	}
	if got.State != machinechannel.InboxSendNotSignedIn || got.Size != 5 || got.Etag == "" || got.SHA256 != "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" {
		t.Fatalf("not signed in: %+v", got)
	}

	forgotten := ask
	forgotten.SendID, forgotten.Poll = "forgotten-0123456789", true
	other := ask
	other.MachineID = "machine_3"
	stranger := asker
	stranger.UserID = "usr_2"
	missing := ask
	missing.SendID, missing.FileID = "missing-0123456789", inboxtest.FileID("b.txt")
	noMachine := ask
	noMachine.MachineID = ""
	for name, tc := range map[string]struct {
		authorization Authorization
		request       machinechannel.Request
		code          string
	}{
		"asking after a send it forgot":    {asker, forgotten, "not_found_or_forbidden"},
		"another destination under the id": {asker, other, "not_found_or_forbidden"},
		"another person's send":            {stranger, ask, "not_found_or_forbidden"},
		"no inbox scope":                   {Authorization{BrowserMachine: true, UserID: "usr_1"}, ask, "not_found_or_forbidden"},
		"a file not there":                 {asker, missing, machinechannel.ErrorInboxFileNotFound},
		"no destination":                   {asker, noMachine, "invalid_request"},
	} {
		if _, _, code := call(tc.authorization, tc.request); code != tc.code {
			t.Errorf("%s: %q, want %q", name, code, tc.code)
		}
	}
	if len(starts) != 0 {
		t.Fatal("a refused request started a send")
	}

	// Many sends in a row: the oldest finished one is forgotten, never the new one refused.
	d.config.SendInboxFile = func(context.Context, string, string, string, string, string, func(int64)) error { return nil }
	for n := range maxInboxSends + 5 {
		ask.SendID = fmt.Sprintf("many-0123456789-%d", n)
		ends(machinechannel.InboxSend{State: machinechannel.InboxSendSent, Sent: 5, Size: 5})
	}

	// What the page put here only to be sent on goes once it was sent, and stays when it was not.
	var holders []string
	refused := error(InboxSendFailed{Code: "holder_unavailable"})
	d.config.SendInboxFile = func(_ context.Context, _, _, holder, _, _ string, _ func(int64)) error {
		holders = append(holders, holder)
		return refused
	}
	ask.SendID, ask.HolderID, ask.Remove = "remove-0123456789-1", "machine_3", true
	ends(machinechannel.InboxSend{State: machinechannel.InboxSendFailed, Size: 5, Error: "holder_unavailable"})
	if _, err := os.Stat(filepath.Join(root, "a.txt")); err != nil {
		t.Fatalf("a send that failed took the file: %v", err)
	}
	refused, ask.SendID = nil, "remove-0123456789-2"
	ends(machinechannel.InboxSend{State: machinechannel.InboxSendSent, Sent: 5, Size: 5})
	if _, err := os.Stat(filepath.Join(root, "a.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the sent file is still in the Inbox: %v", err)
	}
	if len(holders) != 2 || holders[0] != "machine_3" {
		t.Fatalf("kept on %v", holders)
	}
}

func TestInboxSendOfAFolderIsLeftToPbSend(t *testing.T) {
	d, root, call := machineChannelFixture(t)
	if err := os.MkdirAll(filepath.Join(root, "project", "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "project", "src", "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, answer := make(chan string, 1), error(nil)
	d.config.SendInboxFile = func(_ context.Context, _, _, _, inboxRoot, path string, _ func(int64)) error {
		paths <- filepath.Join(inboxRoot, path)
		return answer
	}
	asker := machineInbox
	asker.UserID = "usr_1"
	ask := machinechannel.Request{Action: machinechannel.ActionInboxSend, FileID: inboxtest.FileID("project"), SendID: "folder-0123456789", MachineID: "machine_2"}
	ends := func(want machinechannel.InboxSend) {
		t.Helper()
		var got machinechannel.InboxSend
		for deadline := time.Now().Add(10 * time.Second); got != want; time.Sleep(time.Millisecond) {
			state, _, code := call(asker, ask)
			if code != "" || json.Unmarshal(state, &got) != nil || time.Now().After(deadline) {
				t.Fatalf("%s %q, want %+v", state, code, want)
			}
		}
	}
	ends(machinechannel.InboxSend{State: machinechannel.InboxSendSent, Sent: 5, Size: 5})
	if path := <-paths; path != filepath.Join(root, "project") {
		t.Fatalf("sent %q", path)
	}
	// No browser carries a folder: it names no content to read.
	answer, ask.SendID = ErrInboxSendNotSignedIn, "folder-signed-out-0123"
	ends(machinechannel.InboxSend{State: machinechannel.InboxSendNotSignedIn, Size: 5})
}
