//go:build linux || darwin

package session

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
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

// Claude Code's exchange at start: it asks for the protocol and then the device attributes, and speaks
// OSC 7501 only when the first answer comes first.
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
		if _, err := manager.AttachParticipantAtGeneration(created.ID, p, 0, created.Generation); err != nil {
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

// A program that asks and reads nothing for a while: a window's answer to its next question still goes after the host's, and however
// much it prints meanwhile, one goroutine waits for it.
func TestTheHostsAnswerGoesBeforeAWindows(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "waits", Command: shellCommand(shell, root, "stty raw -echo; echo ready; exec cat >/dev/null")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	session, err := manager.get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.AttachParticipant(created.ID, Participant{AttachmentID: "att_a", AccountID: "acc", ClientID: "cli", Role: "owner", ConnectedAt: time.Now()}, 0); err != nil {
		t.Fatal(err)
	}
	// As while the program reads nothing. Later it reads: macOS takes 1 KiB for a program that does not, less than the answers.
	session.inputMu.Lock()
	before := runtime.NumGoroutine()
	for range 200 {
		session.reply(statusAnswer)
	}
	if more := runtime.NumGoroutine() - before; more > 5 {
		t.Errorf("%d goroutines wait to answer", more)
	}
	sent := make(chan error, 1)
	go func() { sent <- manager.WriteStream(created.ID, "att_a", created.Generation, []byte("\x1b[?1;2c")) }()
	time.Sleep(50 * time.Millisecond)
	session.questions.mu.Lock()
	waiting := session.questions.written
	session.questions.mu.Unlock()
	if waiting == nil || len(sent) != 0 {
		t.Fatal("the window's answer did not wait")
	}
	session.inputMu.Unlock()
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	select {
	case <-waiting:
	default:
		t.Fatal("the window's answer went first")
	}
}
