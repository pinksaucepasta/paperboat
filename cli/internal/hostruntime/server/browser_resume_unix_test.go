//go:build darwin || linux

package server

import (
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
)

// A browser owner reattaching from its sequence gets its own replay; a browser viewer doing the same stays
// control-only on the shared feed with a checkpoint (browserResume false), so no unread queue fills.
func TestBrowserViewerReattachStaysOnTheSharedFeed(t *testing.T) {
	d, root := execDispatcher(t)
	created, err := d.config.Sessions.Create(context.Background(), session.CreateRequest{ID: "ses_browser_resume", Name: "resume", Command: pty.Command{Path: "/bin/sh", Args: []string{"-c", "printf hello; cat"}, CWD: root, Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		snapshot, err := d.config.Sessions.Snapshot(created.ID)
		if err == nil && snapshot.LatestSequence >= 5 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("session printed nothing")
		}
	}
	request := terminalRequest{Action: "attach", SessionID: created.ID, FromSequence: 2}
	for _, c := range []struct {
		role   TerminalRole
		resume bool
	}{{TerminalRoleOwner, true}, {TerminalRoleViewer, false}} {
		a := Authorization{BrowserTerminal: true, AccountID: "acc_" + string(c.role), UserID: "u", MachineID: "m", SessionID: created.ID, TerminalGeneration: created.Generation, TerminalRole: c.role, ClientID: "cli_" + string(c.role), BrowserAttachmentID: "att_" + string(c.role), ExpiresAt: time.Now().Add(time.Minute)}
		if got := browserResume(a, request); got != c.resume {
			t.Fatalf("%s: browserResume=%v, want %v", c.role, got, c.resume)
		}
		attached, err := d.attachTerminalParticipant(a, request, a.BrowserAttachmentID)
		if err != nil {
			t.Fatalf("%s attach: %v", c.role, err)
		}
		controlOnly := attached.Replay.FromSequence == attached.Replay.LatestSequence && attached.Replay.ToSequence == attached.Replay.LatestSequence
		if c.resume && (attached.Replay.FromSequence != 2 || controlOnly) || !c.resume && !controlOnly {
			t.Fatalf("%s reattach from 2: replay %+v", c.role, attached.Replay)
		}
	}
}
