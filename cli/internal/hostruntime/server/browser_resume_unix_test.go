//go:build darwin || linux

package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/browserbroadcast"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/browserbroadcastserver"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/history"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
)

// recordingFeed keeps what the shared-output publisher writes and signals each write.
type recordingFeed struct {
	mu    sync.Mutex
	data  bytes.Buffer
	wrote chan struct{}
}

func (f *recordingFeed) Write(p []byte) (int, error) {
	f.mu.Lock()
	f.data.Write(p)
	f.mu.Unlock()
	select {
	case f.wrote <- struct{}{}:
	default:
	}
	return len(p), nil
}

func (*recordingFeed) Close() error { return nil }

func (f *recordingFeed) written() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.data.Len()
}

// records opens the sealed records written so far, waiting until one ends at end.
func (f *recordingFeed) records(t *testing.T, epoch browserbroadcast.Epoch, public ed25519.PublicKey, end uint64) []browserbroadcast.Record {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		f.mu.Lock()
		raw := f.data.Bytes()
		var records []browserbroadcast.Record
		for len(raw) >= 4 && len(raw) >= 4+int(binary.BigEndian.Uint32(raw)) {
			size := int(binary.BigEndian.Uint32(raw))
			record, err := browserbroadcast.Open(raw[4:4+size], epoch, public)
			if err != nil {
				f.mu.Unlock()
				t.Fatal(err)
			}
			records = append(records, record)
			raw = raw[4+size:]
		}
		f.mu.Unlock()
		if n := len(records); n > 0 && records[n-1].StartSequence+uint64(len(records[n-1].Data)) >= end {
			return records
		}
		select {
		case <-f.wrote:
		case <-timeout:
			t.Fatalf("the shared feed never reached %d", end)
		}
	}
}

// joinPointSessions runs atJoin after a browser joined the shared feed and before its replay boundary is taken.
type joinPointSessions struct {
	session.Service
	atJoin func()
}

func (s joinPointSessions) BrowserReplayAttachment(sessionID, attachmentID, accountID, clientID string, generation, from uint64) ([]history.Event, uint64, error) {
	s.atJoin()
	return s.Service.BrowserReplayAttachment(sessionID, attachmentID, accountID, clientID, generation, from)
}

type resumeFixture struct {
	t        *testing.T
	d        *Dispatcher
	registry *browserbroadcastserver.Registry
	public   ed25519.PublicKey
	feed     *recordingFeed
	created  session.Snapshot
	owner    Authorization
}

func newResumeFixture(t *testing.T, script string) *resumeFixture {
	d, root := execDispatcher(t)
	public, key, _ := ed25519.GenerateKey(rand.Reader)
	registry, err := browserbroadcastserver.NewRegistry(d.config.Sessions, func(context.Context) (ed25519.PrivateKey, error) { return key, nil })
	if err != nil {
		t.Fatal(err)
	}
	feed := &recordingFeed{wrote: make(chan struct{}, 1)}
	registry.SetPublisher(func(context.Context, string) (io.WriteCloser, error) { return feed, nil })
	d.config.BrowserOutput = registry
	created, err := d.config.Sessions.Create(context.Background(), session.CreateRequest{ID: "ses_resume", Name: "resume", Command: pty.Command{Path: "/bin/sh", Args: []string{"-c", script}, CWD: root, Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}})
	if err != nil {
		t.Fatal(err)
	}
	owner := Authorization{BrowserTerminal: true, AccountID: "acc", UserID: "u", MachineID: "m", SessionID: created.ID, TerminalGeneration: created.Generation, TerminalRole: TerminalRoleOwner, ClientID: "cli_owner", BrowserAttachmentID: "att_owner", ExpiresAt: time.Now().Add(time.Minute)}
	return &resumeFixture{t: t, d: d, registry: registry, public: public, feed: feed, created: created, owner: owner}
}

func (f *resumeFixture) latest(minimum uint64) uint64 {
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		snapshot, err := f.d.config.Sessions.Snapshot(f.created.ID)
		if err == nil && snapshot.LatestSequence >= minimum {
			return snapshot.LatestSequence
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("output stayed below %d", minimum)
		}
	}
}

func (f *resumeFixture) write(data string) {
	if err := f.d.config.Sessions.WriteStream(f.created.ID, f.owner.BrowserAttachmentID, f.created.Generation, []byte(data)); err != nil {
		f.t.Fatal(err)
	}
}

// outage attaches the owner's page, sends a line, and drops the connection.
func (f *resumeFixture) outage() {
	first, err := f.d.config.Sessions.AttachLiveParticipantAtGeneration(f.created.ID, session.Participant{AttachmentID: f.owner.BrowserAttachmentID, AccountID: f.owner.AccountID, ClientID: f.owner.ClientID, Role: "owner", Browser: true, ConnectedAt: time.Now()}, f.created.Generation)
	if err != nil {
		f.t.Fatal(err)
	}
	f.write("\n")
	if err := f.d.config.Sessions.DetachAttachment(f.created.ID, f.owner.BrowserAttachmentID, first.AttachmentLease); err != nil {
		f.t.Fatal(err)
	}
}

func (f *resumeFixture) open(a Authorization, from uint64) *terminalOutputStream {
	f.t.Helper()
	request := terminalRequest{Action: "attach", SessionID: f.created.ID, FromSequence: from}
	attached, err := f.d.attachTerminalParticipant(a, request, a.BrowserAttachmentID)
	if err != nil {
		f.t.Fatalf("%s attach: %v", a.TerminalRole, err)
	}
	response := newTerminalAttachResponse(a.BrowserAttachmentID, attached)
	stream := &terminalOutputStream{manager: f.d.config.Sessions, sessionID: f.created.ID, attachmentID: a.BrowserAttachmentID, attachmentLease: attached.AttachmentLease, checkpointSent: true, accountID: a.AccountID, clientID: a.ClientID, generation: f.created.Generation}
	if err := f.d.prepareTerminalCheckpoint(context.Background(), a, request, response, stream); err != nil {
		f.t.Fatalf("%s prepare: %v", a.TerminalRole, err)
	}
	f.t.Cleanup(func() { _ = stream.Close() })
	return stream
}

// readReplay reads a resumed stream's replay frames (contiguous from from) up to its empty replay checkpoint.
func readReplay(t *testing.T, stream *terminalOutputStream, from uint64) ([]byte, uint64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var replayed bytes.Buffer
	for next := from; ; {
		frame, err := stream.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if frame.Channel == protocol.TerminalScreenCheckpoint {
			if len(frame.Data) != 1 || frame.Data[0] != protocol.CheckpointFinal|protocol.CheckpointReplay || frame.StartSequence != next {
				t.Fatalf("resume boundary %v at %d after replay to %d, want an empty replay checkpoint there", frame.Data, frame.StartSequence, next)
			}
			return replayed.Bytes(), next
		}
		if frame.StartSequence != next {
			t.Fatalf("replay frame at %d, want %d", frame.StartSequence, next)
		}
		next += uint64(len(frame.Data))
		replayed.Write(frame.Data)
	}
}

// A browser owner reattaching from its last sequence stays on the shared feed but gets, instead of a screen, exactly
// the output it missed as frames on its own stream, then an empty replay checkpoint at the boundary the feed starts
// from. A browser viewer or interactive teammate doing the same gets a screen.
func TestResumedBrowserStreamReplaysTheMissedOutputThenFollowsTheFeed(t *testing.T) {
	f := newResumeFixture(t, "printf first; read line; seq 1 2000; read line; printf live; read line")
	cursor := f.latest(uint64(len("first")))
	f.outage()
	end := f.latest(cursor + uint64(len("2000\n"))*1000)
	for now := f.latest(end); ; end = now { // settle once seq finishes
		time.Sleep(100 * time.Millisecond)
		if now = f.latest(end); now == end {
			break
		}
	}

	stream := f.open(f.owner, cursor)
	replayed, boundary := readReplay(t, stream, cursor)
	if boundary != end || !bytes.Contains(replayed, []byte("\n2000\r\n")) || bytes.Contains(replayed, []byte("first")) {
		t.Fatalf("replay to %d (want %d) is not exactly the missed output (%d bytes)", boundary, end, len(replayed))
	}
	if stream.broadcast != f.registry || stream.keyUpdates == nil {
		t.Fatal("a resumed browser left the shared feed")
	}
	before := f.feed.written()
	f.write("\n")
	f.latest(end + uint64(len("live")))
	for deadline := time.Now().Add(5 * time.Second); f.feed.written() == before; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("output after the boundary did not reach the shared feed")
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, role := range []TerminalRole{TerminalRoleViewer, TerminalRoleInteractive} { // only the owner's page resumes
		teammate := f.owner
		teammate.TerminalRole, teammate.AccountID, teammate.ClientID, teammate.BrowserAttachmentID = role, "acc_"+string(role), "cli_"+string(role), "att_"+string(role)
		frame, err := f.open(teammate, cursor).Next(ctx)
		if err != nil || frame.Channel != protocol.TerminalScreenCheckpoint || frame.Data[0]&(protocol.CheckpointReplay|protocol.CheckpointGap) != 0 {
			t.Fatalf("%s reattach: channel=%d err=%v, want a screen", role, frame.Channel, err)
		}
	}
}

// Output that lands after the browser joined the shared feed and before its replay boundary is taken is on both: the
// replay and the feed. With the page's rule (browserterminal-wasm readBroadcast: drop feed output before the
// boundary, trim a record that straddles it) the page gets every byte exactly once.
func TestResumedBrowserJoinPointLosesAndRepeatsNothing(t *testing.T) {
	f := newResumeFixture(t, "stty -echo; printf first; read l; printf missed; read l; printf join; read l; printf live; read l")
	cursor := f.latest(uint64(len("first")))
	f.outage()
	f.latest(cursor + uint64(len("missed")))
	f.d.config.Sessions = joinPointSessions{Service: f.d.config.Sessions, atJoin: func() {
		if f.registry.Attached() != 1 {
			t.Error("the browser had not joined the shared feed before its replay boundary")
		}
		f.write("\n")
		f.latest(cursor + uint64(len("missedjoin")))
	}}
	stream := f.open(f.owner, cursor)
	epoch := <-stream.keyUpdates
	replayed, boundary := readReplay(t, stream, cursor)
	f.write("\n")
	end := f.latest(boundary + uint64(len("live")))
	page := append([]byte(nil), replayed...)
	next := boundary
	records := f.feed.records(t, epoch, f.public, end)
	if records[0].StartSequence >= boundary {
		t.Fatalf("the feed starts at %d, not before the boundary %d: the join window was not exercised", records[0].StartSequence, boundary)
	}
	for i, record := range records {
		if i > 0 && record.StartSequence != records[i-1].StartSequence+uint64(len(records[i-1].Data)) {
			t.Fatalf("feed record %d starts at %d, not where the one before ended", i, record.StartSequence)
		}
		if recordEnd := record.StartSequence + uint64(len(record.Data)); recordEnd > next {
			page = append(page, record.Data[next-record.StartSequence:]...)
			next = recordEnd
		}
	}
	if string(page) != "missedjoinlive" || next != end {
		t.Fatalf("page got %q to %d, want %q to %d", page, next, "missedjoinlive", end)
	}
}

// A resume with nothing missed is an empty replay at its own sequence; a resume from past the latest output or from
// output no longer retained gets today's screen flagged as a gap.
func TestResumedBrowserEmptyReplayAndGapFallbacks(t *testing.T) {
	f := newResumeFixture(t, "printf first; read l")
	latest := f.latest(uint64(len("first")))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream := f.open(f.owner, latest)
	if replayed, boundary := readReplay(t, stream, latest); len(replayed) != 0 || boundary != latest {
		t.Fatalf("resume at the latest output replayed %d bytes to %d", len(replayed), boundary)
	}
	_ = stream.Close()
	gap := func(name string, from uint64) {
		stream := f.open(f.owner, from)
		frame, err := stream.Next(ctx)
		if err != nil || frame.Channel != protocol.TerminalScreenCheckpoint || len(frame.Data) < 2 || frame.Data[0] != protocol.CheckpointFinal|protocol.CheckpointGap || frame.StartSequence != f.latest(0) {
			t.Fatalf("%s: channel=%d data=%d bytes flags=%v at %d err=%v, want a gap screen at the latest output", name, frame.Channel, len(frame.Data), frame.Data[:min(1, len(frame.Data))], frame.StartSequence, err)
		}
		_ = stream.Close()
	}
	gap("past the latest output", latest+1)
	if _, err := f.d.config.Sessions.Clear(f.created.ID); err != nil {
		t.Fatal(err)
	}
	gap("output no longer retained", 1) // Clear keeps the sequence: earliest is now the latest output
}
