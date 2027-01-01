//go:build darwin || linux

package server

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
)

// An error from a size or activity frame ends the client's whole connection (serveFrame). Refusing them for a shell
// that had exited dropped the connection before the stream said the session ended: the client reattached, sent its
// size, was dropped again, for ever. Two windows are on the session, as a phone and a browser were.
func TestAnExitedTerminalTakesSizesAndTellsEveryWindowItEnded(t *testing.T) {
	dispatcher, root := execDispatcher(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	sessions := dispatcher.config.Sessions
	created, err := sessions.Create(ctx, session.CreateRequest{ID: "ses_exit", Name: "exit", Command: pty.Command{Path: "/bin/sh", Args: []string{"-c", "read line; exit 3"}, CWD: root, Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}})
	if err != nil {
		t.Fatal(err)
	}
	authorization := func(client string) Authorization {
		return Authorization{AccountID: "account_owner", ClientID: client, SessionID: created.ID, TerminalRole: TerminalRoleOwner, ResourceID: "grant_" + client}
	}
	type window struct {
		name   string
		auth   Authorization
		stream *terminalOutputStream
	}
	attach := func(name string, live bool) window {
		t.Helper()
		auth := authorization("cli_" + name)
		payload, _ := json.Marshal(map[string]any{"action": "attach", "session_id": created.ID, "attachment_id": "att_" + name, "from_sequence": 0, "at_live_boundary": live})
		outcome := dispatcher.Handle(ctx, auth, "terminal.v1", payload)
		if outcome.ErrorCode != "" {
			t.Fatalf("%s: attach failed: %s", name, outcome.ErrorCode)
		}
		stream, opened, err := dispatcher.OpenStream(ctx, auth, "terminal.v1", payload, outcome, false)
		if err != nil || !opened {
			t.Fatalf("%s: stream unavailable: %v", name, err)
		}
		return window{name: name, auth: auth, stream: stream.(*terminalOutputStream)}
	}
	sized := func(w window) {
		t.Helper()
		if err := dispatcher.HandleTerminalResize(ctx, w.auth, created.ID, "att_"+w.name, 47, 30); err != nil {
			t.Fatalf("%s: its size ends its connection: %v", w.name, err)
		}
		if err := dispatcher.HandleTerminalActivity(ctx, w.auth, created.ID, "att_"+w.name); err != nil {
			t.Fatalf("%s: its activity ends its connection: %v", w.name, err)
		}
	}
	ended := func(w window) {
		t.Helper()
		for {
			_, err := w.stream.Next(ctx)
			var end *StreamEnd
			if errors.As(err, &end) {
				var event struct {
					Event string          `json:"event"`
					Exit  *pty.ExitResult `json:"exit"`
				}
				if json.Unmarshal(end.Payload, &event) != nil || event.Event != "terminal_stream_end" || event.Exit == nil || event.Exit.Code != 3 {
					t.Fatalf("%s: stream end = %s", w.name, end.Payload)
				}
				return
			}
			var change *StreamEvent
			if err != nil && !errors.As(err, &change) {
				t.Fatalf("%s: stream: %v", w.name, err)
			}
		}
	}

	// Exit while both are attached.
	phone, browser := attach("phone", false), attach("browser", false)
	snapshot, err := sessions.Snapshot(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dispatcher.HandleTerminalInput(ctx, phone.auth, created.ID, "att_phone", 0, snapshot.Generation, 1, []byte("exit\n")); err != nil {
		t.Fatal(err)
	}
	for snapshot.State != session.Exited {
		if ctx.Err() != nil {
			t.Fatal("the shell did not exit")
		}
		time.Sleep(10 * time.Millisecond)
		if snapshot, err = sessions.Snapshot(created.ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, w := range []window{phone, browser} {
		sized(w)
		ended(w)
	}
	// Exit missed in the background: the window comes back with its resume secret.
	secret := phone.stream.resumeSecret
	if err := phone.stream.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.ResumeAttachment(created.ID, session.ResumeRequest{AttachmentID: "att_phone", AccountID: "account_owner", ClientID: "cli_phone", Resource: "grant_cli_phone", Secret: secret}); err != nil {
		t.Fatal("resume of an exited terminal:", err)
	}
	sized(phone)
	// A terminal opened after it ended, as the app attaches an existing one (at the live boundary).
	late := attach("late", true)
	sized(late)
	ended(late)
}
