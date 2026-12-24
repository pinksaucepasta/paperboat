//go:build unix

package session

import (
	"bytes"
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
)

// Only the owner's own attachment reads the history, pages end at the boundary the screen was taken at, a clear
// empties it, and reading under a flood is safe (-race).
func TestHistoryIsForTheOwnerAndStopsAtItsBoundary(t *testing.T) {
	root := t.TempDir()
	adapter, err := pty.NewAdapter(root)
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(ManagerConfig{Launch: func(command pty.Command) (PTYProcess, error) { return adapter.Start(command) }, MaxSessions: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown(context.Background())
	script := `i=0; while [ $i -lt 2000 ]; do echo "row $i"; i=$((i+1)); done; printf marker; while read x; do yes flood | head -n 100000; done`
	created, err := m.Create(context.Background(), CreateRequest{Name: "history", Command: pty.Command{Path: "/bin/sh", Args: []string{"-c", script}, CWD: root, Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}})
	if err != nil {
		t.Fatal(err)
	}
	attach := func(id, account, role string) {
		t.Helper()
		participant := Participant{AttachmentID: id, AccountID: account, ClientID: "client_" + id, Role: role, ConnectedAt: time.Now().UTC(), Browser: true}
		if _, err := m.AttachLiveParticipantAtGeneration(created.ID, participant, created.Generation); err != nil {
			t.Fatal(err)
		}
	}
	attach("att_owner", "acct_owner", "owner")
	attach("att_viewer", "acct_other", "viewer")
	attach("att_typist", "acct_other2", "interactive")
	owner := HistoryRequest{AttachmentID: "att_owner", AccountID: "acct_owner", ClientID: "client_att_owner", Generation: created.Generation, MaxBytes: HistoryPageBytes}
	decoder, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	var page protocol.TerminalHistoryPage
	deadline := time.Now().Add(20 * time.Second)
	for {
		page, err = m.History(created.ID, owner)
		if err != nil {
			t.Fatal(err)
		}
		screen, err := decoder.DecodeAll(page.Screen, nil)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(screen, []byte("marker")) {
			if bytes.Contains(screen, []byte("row 100\r")) || !bytes.Contains(screen, []byte("row 1999")) {
				t.Fatalf("the screen is the visible rows only: %q", screen)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no output")
		}
		time.Sleep(20 * time.Millisecond)
	}
	var all []byte
	for _, chunk := range page.Chunks {
		if all, err = decoder.DecodeAll(chunk.Data, all); err != nil {
			t.Fatal(err)
		}
	}
	if page.NextBefore != 0 || uint64(len(all)) != page.Boundary || !bytes.Contains(all, []byte("row 0\r\n")) || page.Chunks[len(page.Chunks)-1].End != page.Boundary {
		t.Fatalf("next %d, %d bytes to %d", page.NextBefore, len(all), page.Boundary)
	}

	for name, change := range map[string]func(*HistoryRequest){
		"viewer": func(r *HistoryRequest) {
			r.AttachmentID, r.AccountID, r.ClientID = "att_viewer", "acct_other", "client_att_viewer"
		},
		"interactive": func(r *HistoryRequest) {
			r.AttachmentID, r.AccountID, r.ClientID = "att_typist", "acct_other2", "client_att_typist"
		},
		"a guest naming the owner's attachment": func(r *HistoryRequest) { r.AccountID, r.ClientID = "acct_guest", "client_guest" },
		"another client":                        func(r *HistoryRequest) { r.ClientID = "client_att_viewer" },
		"no such attachment":                    func(r *HistoryRequest) { r.AttachmentID = "att_gone" },
		"beyond the output":                     func(r *HistoryRequest) { r.Before = 1 << 60 },
		"no room":                               func(r *HistoryRequest) { r.MaxBytes = 1 },
		"too much room":                         func(r *HistoryRequest) { r.MaxBytes = HistoryPageBytes + 1 },
		"another generation":                    func(r *HistoryRequest) { r.Generation++ },
	} {
		request := owner
		change(&request)
		if _, err := m.History(created.ID, request); !errors.Is(err, ErrInvalidInput) && !errors.Is(err, ErrStaleGeneration) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Reading while output floods.
	if _, err := m.Write(created.ID, InputKey{ClientID: "client_att_owner", AttachmentID: "att_owner", Generation: created.Generation, InputSequence: 1}, []byte("\n")); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		page, err := m.History(created.ID, owner)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Chunks) > 0 {
			older := owner
			older.Before = page.Chunks[0].Start
			if older.Before > 0 {
				if _, err := m.History(created.ID, older); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	latest, err := m.Clear(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	cleared := owner
	cleared.Before = latest
	if page, err := m.History(created.ID, cleared); err != nil || len(page.Chunks) != 0 || page.NextBefore != 0 {
		t.Fatalf("after clear: %d chunks, %v", len(page.Chunks), err)
	}
}
