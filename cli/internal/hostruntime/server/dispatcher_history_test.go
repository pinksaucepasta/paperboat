package server

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
)

// largeResponses is a connection that, like a browser's, takes responses over one structured frame.
type largeResponses struct{ net.Conn }

func (c largeResponses) WriteStructured(frame protocol.Frame) error {
	encoded, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	_, err = c.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(encoded))), encoded...))
	return err
}

func (largeResponses) WriteBinary(protocol.BinaryFrame) error { return nil }

// What a terminal showed is kept in memory only: the operation journal is a database on disk, and it refuses results
// over 64 KiB, which a page for a browser is.
func TestHistoryIsNotJournaledAndMayBeLarge(t *testing.T) {
	durable, err := store.Open(t.Context(), store.Config{Root: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	defer durable.Close()
	journal, err := operation.NewPersistentJournal(t.Context(), 8, durable, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	page := strings.Repeat("x", 2*store.MaxOperationResultBytes)
	server := testServer(t, func(context.Context, protocol.Frame) (Authorization, error) {
		return Authorization{JournalBinding: "user:1"}, nil
	}, func(context.Context, Authorization, string, json.RawMessage) operation.Outcome {
		return operation.Outcome{Result: json.RawMessage(`"` + page + `"`)}
	}, 1)
	server.config.Journal = journal
	client, peer := net.Pipe()
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(30 * time.Second))
	go server.Serve(largeResponses{peer})
	hello(t, client)
	if err := protocol.WriteFrame(client, request("req_1", "op_00000001", json.RawMessage(`{"action":"history"}`))); err != nil {
		t.Fatal(err)
	}
	response, err := protocol.ReadFrameLimit(client, protocol.MaxBrowserResponseFrame)
	if err != nil || response.Type != "response" || !strings.Contains(string(response.Payload), page) {
		t.Fatalf("%s of %d bytes, %v", response.Type, len(response.Payload), err)
	}
	if records, err := durable.Operations(t.Context(), time.Now(), 8); err != nil || len(records) != 0 {
		t.Fatalf("%d journal rows, %v", len(records), err)
	}
}

// History reaches back further than anything shared access may reveal.
func TestOnlyTheOwnerMayAskForHistory(t *testing.T) {
	request := terminalRequest{Action: "history"}
	if !browserTerminalActionAllowed(TerminalRoleOwner, request) {
		t.Error("the owner's browser is refused")
	}
	for _, role := range []TerminalRole{TerminalRoleViewer, TerminalRoleInteractive, ""} {
		if browserTerminalActionAllowed(role, request) || sharedTerminalActionAllowed(role, request) {
			t.Errorf("role %q may read history", role)
		}
	}
}
