//go:build darwin || linux

package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/browserbroadcastserver"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
)

type countingFeed struct{ bytes *atomic.Int64 }

func (f countingFeed) Write(p []byte) (int, error) { f.bytes.Add(int64(len(p))); return len(p), nil }
func (countingFeed) Close() error                  { return nil }

// A browser owner reattaching from its last sequence stays on the shared feed but gets, instead of a screen, exactly
// the output it missed as frames on its own stream, then an empty replay checkpoint at the boundary the feed starts
// from. A browser viewer or interactive teammate doing the same gets a screen.
func TestResumedBrowserStreamReplaysTheMissedOutputThenFollowsTheFeed(t *testing.T) {
	d, root := execDispatcher(t)
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	registry, err := browserbroadcastserver.NewRegistry(d.config.Sessions, func(context.Context) (ed25519.PrivateKey, error) { return key, nil })
	if err != nil {
		t.Fatal(err)
	}
	var fed atomic.Int64
	registry.SetPublisher(func(context.Context, string) (io.WriteCloser, error) { return countingFeed{&fed}, nil })
	d.config.BrowserOutput = registry
	created, err := d.config.Sessions.Create(context.Background(), session.CreateRequest{ID: "ses_resume", Name: "resume", Command: pty.Command{Path: "/bin/sh", Args: []string{"-c", "printf first; read line; seq 1 2000; read line; printf live; read line"}, CWD: root, Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}})
	if err != nil {
		t.Fatal(err)
	}
	latest := func(minimum uint64) uint64 {
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			snapshot, err := d.config.Sessions.Snapshot(created.ID)
			if err == nil && snapshot.LatestSequence >= minimum {
				return snapshot.LatestSequence
			}
			if time.Now().After(deadline) {
				t.Fatalf("output stayed below %d", minimum)
			}
		}
	}
	owner := Authorization{BrowserTerminal: true, AccountID: "acc", UserID: "u", MachineID: "m", SessionID: created.ID, TerminalGeneration: created.Generation, TerminalRole: TerminalRoleOwner, ClientID: "cli_owner", BrowserAttachmentID: "att_owner", ExpiresAt: time.Now().Add(time.Minute)}
	cursor := latest(uint64(len("first")))
	first, err := d.config.Sessions.AttachLiveParticipantAtGeneration(created.ID, session.Participant{AttachmentID: owner.BrowserAttachmentID, AccountID: owner.AccountID, ClientID: owner.ClientID, Role: "owner", Browser: true, ConnectedAt: time.Now()}, created.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.config.Sessions.WriteStream(created.ID, owner.BrowserAttachmentID, created.Generation, []byte("\n")); err != nil {
		t.Fatal(err)
	}
	if err := d.config.Sessions.DetachAttachment(created.ID, owner.BrowserAttachmentID, first.AttachmentLease); err != nil { // the page lost its connection
		t.Fatal(err)
	}
	end := latest(cursor + uint64(len("2000\n"))*1000)
	for now := latest(end); ; end = now { // settle once seq finishes
		time.Sleep(100 * time.Millisecond)
		if now = latest(end); now == end {
			break
		}
	}

	open := func(a Authorization) *terminalOutputStream {
		request := terminalRequest{Action: "attach", SessionID: created.ID, FromSequence: cursor}
		attached, err := d.attachTerminalParticipant(a, request, a.BrowserAttachmentID)
		if err != nil {
			t.Fatalf("%s attach: %v", a.TerminalRole, err)
		}
		response := newTerminalAttachResponse(a.BrowserAttachmentID, attached)
		stream := &terminalOutputStream{manager: d.config.Sessions, sessionID: created.ID, attachmentID: a.BrowserAttachmentID, attachmentLease: attached.AttachmentLease, checkpointSent: true, accountID: a.AccountID, clientID: a.ClientID, generation: created.Generation}
		if err := d.prepareTerminalCheckpoint(context.Background(), a, request, response, stream); err != nil {
			t.Fatalf("%s prepare: %v", a.TerminalRole, err)
		}
		t.Cleanup(func() { _ = stream.Close() })
		return stream
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream := open(owner)
	var replayed bytes.Buffer
	next := cursor
	for {
		frame, err := stream.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if frame.Channel == protocol.TerminalScreenCheckpoint {
			if len(frame.Data) != 1 || frame.Data[0] != protocol.CheckpointFinal|protocol.CheckpointReplay || frame.StartSequence != end || next != end {
				t.Fatalf("resume boundary %v at %d after replay to %d, want an empty replay checkpoint at %d", frame.Data, frame.StartSequence, next, end)
			}
			break
		}
		if frame.StartSequence != next {
			t.Fatalf("replay frame at %d, want %d", frame.StartSequence, next)
		}
		next += uint64(len(frame.Data))
		if frame.Channel == protocol.TerminalStdout {
			replayed.Write(frame.Data)
		}
	}
	if !bytes.Contains(replayed.Bytes(), []byte("\n2000\r\n")) || bytes.Contains(replayed.Bytes(), []byte("first")) {
		t.Fatalf("replay is not exactly the missed output (%d bytes)", replayed.Len())
	}
	if stream.broadcast != registry || stream.keyUpdates == nil {
		t.Fatal("a resumed browser left the shared feed")
	}
	before := fed.Load()
	if err := d.config.Sessions.WriteStream(created.ID, owner.BrowserAttachmentID, created.Generation, []byte("\n")); err != nil {
		t.Fatal(err)
	}
	latest(end + uint64(len("live")))
	for deadline := time.Now().Add(5 * time.Second); fed.Load() == before; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("output after the boundary did not reach the shared feed")
		}
	}

	for _, role := range []TerminalRole{TerminalRoleViewer, TerminalRoleInteractive} { // only the owner's page resumes
		teammate := owner
		teammate.TerminalRole, teammate.AccountID, teammate.ClientID, teammate.BrowserAttachmentID = role, "acc_"+string(role), "cli_"+string(role), "att_"+string(role)
		frame, err := open(teammate).Next(ctx)
		if err != nil || frame.Channel != protocol.TerminalScreenCheckpoint || frame.Data[0]&(protocol.CheckpointReplay|protocol.CheckpointGap) != 0 {
			t.Fatalf("%s reattach: channel=%d err=%v, want a screen", role, frame.Channel, err)
		}
	}
}
