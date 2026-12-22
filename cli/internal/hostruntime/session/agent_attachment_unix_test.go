//go:build !windows

package session

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

// An AI agent reads and types without being a window: the person's window keeps the size, the pacing and the place of
// who typed last, also after the agent types and when the person's window goes away.
func TestAnAgentNeverTakesTheTerminalFromThePerson(t *testing.T) {
	manager, root, shell := realManager(t)
	created, err := manager.Create(context.Background(), CreateRequest{Name: "agent", Command: shellCommand(shell, root, "cat")})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background(), created.ID)
	agent := terminalprotocol.AgentAttachmentPrefix + "one"
	attach := func(id string, size pty.Dimensions) {
		t.Helper()
		participant := Participant{AttachmentID: id, AccountID: "acc_owner", ClientID: "cli_" + id, Role: "owner", ConnectedAt: time.Now(), Dimensions: size}
		if _, err := manager.AttachLiveParticipantAtGeneration(created.ID, participant, created.Generation); err != nil {
			t.Fatal(err)
		}
	}
	attach(agent, pty.Dimensions{Columns: 40, Rows: 10})
	attach("person", pty.Dimensions{Columns: 133, Rows: 37})
	want := pty.Dimensions{Columns: 133, Rows: 37}
	size := func() pty.Dimensions {
		snapshot, err := manager.Snapshot(created.ID)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot.Dimensions
	}
	for deadline := time.Now().Add(5 * time.Second); size() != want; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("size %+v, want the person's %+v", size(), want)
		}
	}
	key := InputKey{ClientID: "cli_" + agent, AttachmentID: agent, Generation: created.Generation, InputSequence: 1}
	if decision, err := manager.Write(created.ID, key, []byte("from the agent\n")); err != nil || decision.Status != InputAccepted {
		t.Fatalf("the agent could not type: %+v %v", decision, err)
	}
	if err := manager.Resize(created.ID, agent, pty.Dimensions{Columns: 20, Rows: 5}); err != nil {
		t.Fatal(err)
	}
	session, err := manager.get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if controller, _, _ := session.sizes.controller(); controller != "person" {
		t.Fatalf("%q controls the terminal after the agent typed", controller)
	}
	writers, err := manager.ActiveWriters(created.ID)
	if err != nil || len(writers) != 1 || writers[0].ClientID != "cli_person" {
		t.Fatalf("writers %+v %v, want only the person", writers, err)
	}
	if err := manager.Detach(created.ID, "person"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // a wrong size would be applied off this path
	if got := size(); got != want {
		t.Fatalf("size %+v after the person left, want it kept", got)
	}
	screen, _, err := manager.BrowserScreenAttachment(created.ID, agent, "acc_owner", "cli_"+agent, created.Generation)
	if err != nil || !bytes.HasPrefix(screen, []byte("\x1b[8;37;133t")) {
		t.Fatalf("the screen must start with the terminal's size: %.20q %v", screen, err)
	}
}
