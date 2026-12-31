//go:build windows

package session

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
)

const statusProgram = "PB_TEST_STATUS_PROGRAM"

// The program of the test below: it asks as Claude Code does, says what was answered first, and then reports.
func TestStatusProgramOnWindows(t *testing.T) {
	if os.Getenv(statusProgram) == "" {
		t.Skip("run by TestConPTYPassesTheStatusButAnswersTheQuestionItself")
	}
	input, err := windows.GetStdHandle(windows.STD_INPUT_HANDLE)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetConsoleMode(input, windows.ENABLE_VIRTUAL_TERMINAL_INPUT); err != nil {
		t.Fatal(err)
	}
	fmt.Print("\x1b]7501;?\x07\x1b[c")
	first := make([]byte, 256)
	n, err := os.Stdin.Read(first)
	if err != nil {
		t.Fatal(err)
	}
	said := "attributes"
	if strings.Contains(string(first[:n]), "7501") {
		said = "status"
	}
	fmt.Print("\x1b]7501;state=blocked:kind=question:app=" + said + "\x07")
	time.Sleep(time.Minute)
}

// ConPTY passes a program's status to the host. It answers the device attributes itself, before the host's answer to the
// protocol query can arrive: a program that waits for that answer first (Claude Code) takes it as a no on Windows. When this
// fails because "status" came first, Windows has learned it and the limit is gone.
func TestConPTYPassesTheStatusButAnswersTheQuestionItself(t *testing.T) {
	root := t.TempDir()
	adapter, err := pty.NewAdapter(root)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(ManagerConfig{Launch: func(command pty.Command) (PTYProcess, error) { return adapter.Start(command) }})
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	created, err := manager.Create(context.Background(), CreateRequest{Name: "status", Command: pty.Command{Path: self, Args: []string{"-test.run=^TestStatusProgramOnWindows$"},
		Env: append(os.Environ(), statusProgram+"=1"), CWD: root, Dimensions: pty.Dimensions{Columns: 120, Rows: 30}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = manager.Shutdown(ctx)
	})
	deadline := time.Now().Add(20 * time.Second)
	for {
		snapshot, err := manager.Snapshot(created.ID)
		if err != nil {
			t.Fatal(err)
		}
		if s := snapshot.Status; s != nil && s.State == "needs_you" && s.Kind == "question" && s.App == "attributes" {
			return
		}
		if time.Now().After(deadline) {
			attached, _ := manager.Attach(created.ID, "att_look", 0)
			var output strings.Builder
			for _, event := range attached.Replay.Events {
				output.Write(event.Data)
			}
			t.Fatalf("status %+v; the terminal shows %q", snapshot.Status, output.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}
