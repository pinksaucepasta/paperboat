//go:build linux || darwin

package session

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

func statusState(s Snapshot) string {
	if s.Status == nil {
		return ""
	}
	return s.Status.State
}

// The exchange of Claude Code 2.1.358 at its start, recorded on Linux: it asks for the protocol and then for the device
// attributes, and speaks OSC 7501 only when the first answer comes first.
func TestAProgramAsksForTheStatusProtocolAndIsAnsweredOnceByTheHost(t *testing.T) {
	manager, root, shell := realManager(t)
	answers := filepath.Join(root, "answers")
	script := `stty raw -echo; printf '\033]7501;?\007\033[c'; exec dd bs=1 of='` + answers + `' 2>/dev/null`
	created, err := manager.Create(context.Background(), CreateRequest{Name: "asks", Command: shellCommand(shell, root, script)})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	if _, err := manager.AttachParticipant(created.ID, Participant{AttachmentID: "att_a", AccountID: "acc", ClientID: "cli", Role: "owner", ConnectedAt: time.Now()}, 0); err != nil {
		t.Fatal(err)
	}
	// A window that knows the protocol as well answers too, and is not heard.
	if err := manager.WriteStream(created.ID, "att_a", created.Generation, []byte("\x1b]7501;?:states=working\x1b\\")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, _ := os.ReadFile(answers)
		if strings.HasPrefix(string(got), statusAnswer+"\x1b[?") {
			if strings.Count(string(got), "7501") != 1 {
				t.Fatalf("answered more than once: %q", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the program read %q", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestStatusEndsWithItsProgramAndIsSeenByTheOwnerOnly(t *testing.T) {
	manager, root, shell := realManager(t)
	// An interactive shell gives the program a process group of its own; it is killed and says nothing more.
	command := shellCommand(shell, root, "")
	command.Args = []string{"-i"}
	created, err := manager.Create(context.Background(), CreateRequest{Name: "status", Command: command})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	for _, p := range []Participant{{AttachmentID: "att_o", AccountID: "acc", ClientID: "cli_o", Role: "owner"}, {AttachmentID: "att_v", AccountID: "other", ClientID: "cli_v", Role: "viewer"}} {
		p.ConnectedAt = time.Now()
		if _, err := manager.AttachParticipant(created.ID, p, 0); err != nil {
			t.Fatal(err)
		}
	}
	run := func(line string) {
		t.Helper()
		if err := manager.WriteStream(created.ID, "att_o", created.Generation, []byte(line+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	await := func(want string) {
		t.Helper()
		awaitIdentification(t, manager, created.ID, func(s Snapshot) bool { return statusState(s) == want })
	}
	run(`sh -c 'printf "\033]7501;state=working\007"; sleep 1; kill -9 $$'`)
	await(terminaldetails.StatusWorking)
	await("")
	run(`sleep 0.5; printf '\033]7501;state=done\007'`)
	await(terminaldetails.StatusDone)
	if err := manager.ShowParticipant(created.ID, "att_v", "other", "cli_v", created.Generation, true); err != nil {
		t.Fatal(err)
	}
	await(terminaldetails.StatusDone)
	if err := manager.ShowParticipant(created.ID, "att_o", "acc", "cli_o", created.Generation, true); err != nil {
		t.Fatal(err)
	}
	await("")
}
