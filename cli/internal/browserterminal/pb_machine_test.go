//go:build linux || darwin

package browserterminal

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

// pbReader collects a terminal's output, so a check can wait for what it shows.
type pbReader struct {
	terminal *Terminal
	shown    chan []byte
	all      strings.Builder
}

func readPB(terminal *Terminal) *pbReader {
	r := &pbReader{terminal: terminal, shown: make(chan []byte, 256)}
	go func() {
		defer close(r.shown)
		for {
			buffer := make([]byte, 4096)
			n, err := terminal.Read(buffer)
			if n > 0 {
				r.shown <- buffer[:n]
			}
			if err != nil {
				return
			}
		}
	}()
	return r
}

func (r *pbReader) wait(t *testing.T, ctx context.Context, want string) {
	t.Helper()
	for !strings.Contains(r.all.String(), want) {
		select {
		case <-ctx.Done():
			t.Fatalf("the terminal never showed %q: %q", want, r.all.String())
		case data, ok := <-r.shown:
			if !ok {
				_, err := r.terminal.Wait()
				t.Fatalf("the terminal ended (%v) without %q: %q", err, want, r.all.String())
			}
			r.all.Write(data)
		}
	}
}

// TestPBJoinsASharedTerminalMachine is the machine and pb of the edge's TestPBJoinsASharedTerminalThroughTheEdge.
func TestPBJoinsASharedTerminalMachine(t *testing.T) {
	dir := os.Getenv("PAPERBOAT_DRAIN_DIR")
	if dir == "" {
		t.Skip("run by edge/internal/runtime TestPBJoinsASharedTerminalThroughTheEdge")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var edge drainEdge
	readJSONFile(t, ctx, filepath.Join(dir, "edge.json"), &edge)
	m := newDrainMachine(t, ctx, dir, edge)
	script := `stty -echo; echo ready; while read -r line; do [ "$line" = end ] && { echo bye; exit 7; }; [ "$line" = size ] && stty size; echo "got:$line"; done`
	var err error
	m.created, err = m.sessions.Create(ctx, session.CreateRequest{ID: "shared", Name: "shared", Command: pty.Command{Path: m.shell, Args: []string{"-c", script}, CWD: m.root, Env: []string{"PATH=/usr/bin:/bin", "TERM=xterm"}, Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}})
	if err != nil {
		t.Fatal(err)
	}
	m.start(t, ctx, 1)

	tickets := filepath.Join(dir, "tickets.json")
	var issued []drainTicket
	// join is pb's own way in, with the server's part played here: role is what pb is told, scope what the machine gets.
	join := func(role, scope string, change func(*api.TerminalTicket)) *Joiner {
		return &Joiner{SessionID: m.created.ID, Origin: "https://console.example.test",
			Transport: &http.Transport{DialTLSContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}}}).DialContext(ctx, network, edge.Address)
			}},
			Ticket: func(_ context.Context, key string) (api.TerminalTicket, error) {
				issued = append(issued, m.scopedTicket(t, len(issued)+1, key, scope))
				writeJSONFile(t, tickets, issued)
				root := accountRootKeyID(m.rootPublic)
				ticket := api.TerminalTicket{StreamURL: edge.BrowserURL, Subprotocols: []string{websocketSubprotocol, terminalprotocol.BrowserTicketPrefix + base64.RawURLEncoding.EncodeToString(make([]byte, 32))},
					Role: role, OwnerAccountID: drainAccount, MachineID: drainMachineID, RootKeyID: root, RootPublicKey: base64.RawURLEncoding.EncodeToString(m.rootPublic), RootFingerprint: root[4:]}
				if change != nil {
					change(&ticket)
				}
				return ticket, nil
			}}
	}
	dial := func(joiner *Joiner) (*Terminal, *pbReader) {
		t.Helper()
		terminal, err := joiner.Dial(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = terminal.Close() })
		return terminal, readPB(terminal)
	}
	write := func(terminal *Terminal, line string) {
		t.Helper()
		if n, err := terminal.Write([]byte(line + "\n")); err != nil || n != len(line)+1 {
			t.Fatalf("write %q = %d, %v", line, n, err)
		}
	}

	typing := join("interactive", "terminal:control", nil)
	typist, typed := dial(typing)
	typed.wait(t, ctx, "ready")
	if typist.ViewOnly() {
		t.Fatal("an interactive person only watches")
	}
	write(typist, "hello")
	typed.wait(t, ctx, "got:hello")

	watcher, watched := dial(join("viewer", "terminal:view", nil))
	watched.wait(t, ctx, "got:hello") // the screen
	if !watcher.ViewOnly() {
		t.Fatal("a viewer types")
	}
	write(watcher, "watcher") // stays here
	// A pb that lies about its role is held to it by the machine.
	liar, _ := dial(join("interactive", "terminal:view", nil))
	_, _ = liar.Write([]byte("liar\n"))
	time.Sleep(300 * time.Millisecond) // it would arrive before what follows
	write(typist, "after")
	watched.wait(t, ctx, "got:after")
	if all := watched.all.String(); strings.Contains(all, "got:watcher") || strings.Contains(all, "got:liar") {
		t.Fatalf("a watcher typed: %q", all)
	}

	// The window's size reaches the shell, and again with a new connection, which redraws the screen.
	if err := typist.Resize(30, 100); err != nil {
		t.Fatal(err)
	}
	write(typist, "size")
	typed.wait(t, ctx, "30 100")
	_ = typist.Close()
	if _, err := typist.Wait(); !errors.Is(err, tunnel.ErrTransportLost) {
		t.Fatalf("a closed connection ended with %v", err)
	}
	if _, err := typist.Write([]byte("late")); !errors.Is(err, tunnel.ErrInputNotSent) {
		t.Fatalf("typing into a closed connection: %v", err)
	}
	typist, typed = dial(typing)
	typed.wait(t, ctx, "got:size")
	if !strings.HasPrefix(typed.all.String(), "\x1bc") {
		t.Fatalf("the screen is not drawn anew: %q", typed.all.String())
	}

	// Not the machine it should be: nothing is sent, and dialing again is of no use.
	other, _ := mustKey(t)
	for name, change := range map[string]func(*api.TerminalTicket){
		"another machine": func(ticket *api.TerminalTicket) { ticket.MachineID = "machine_other" },
		"another account": func(ticket *api.TerminalTicket) { ticket.OwnerAccountID = "account_other" },
		"another key": func(ticket *api.TerminalTicket) {
			id := accountRootKeyID(other)
			ticket.RootKeyID, ticket.RootPublicKey, ticket.RootFingerprint = id, base64.RawURLEncoding.EncodeToString(other), id[4:]
		},
	} {
		if _, err := join("interactive", "terminal:control", change).Dial(ctx); err == nil || errors.Is(err, tunnel.ErrTransportLost) || !strings.Contains(err.Error(), "identity did not verify") {
			t.Errorf("%s: %v", name, err)
		}
	}

	// The shell's end is the command's: its last output and its exit code.
	write(typist, "end")
	typed.wait(t, ctx, "bye")
	if code, err := typist.Wait(); code != 7 || err != nil {
		t.Fatalf("the shell's end = %d, %v", code, err)
	}
	if code, err := watcher.Wait(); code != 7 || err != nil {
		t.Fatalf("the shell's end for a watcher = %d, %v", code, err)
	}

	// Access taken away ends an open terminal; the server says why when pb asks again.
	m.created, err = m.sessions.Create(ctx, session.CreateRequest{ID: "revoked", Name: "revoked", Command: pty.Command{Path: m.shell, Args: []string{"-c", script}, CWD: m.root, Env: []string{"PATH=/usr/bin:/bin", "TERM=xterm"}, Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}})
	if err != nil {
		t.Fatal(err)
	}
	removed, shown := dial(join("viewer", "terminal:view", nil))
	shown.wait(t, ctx, "ready")
	if err := os.WriteFile(tickets+".revoked", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := removed.Wait(); !errors.Is(err, tunnel.ErrTransportLost) || !strings.Contains(err.Error(), "access to the shared terminal changed") {
		t.Fatalf("access taken away: %v", err)
	}
}
