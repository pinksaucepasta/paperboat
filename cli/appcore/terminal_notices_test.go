//go:build linux

package appcore

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

func TestTerminalVisibilityReachesEachLinkOnce(t *testing.T) {
	conn := &windowConn{streamConn: newStreamConn()}
	term := &terminal{wrote: make(chan struct{}, 1)}
	core := &Core{terminals: map[string]*terminal{"h": term}}
	if err := core.TerminalVisible("h", true); err != nil {
		t.Fatal(err)
	}
	term.mu.Lock()
	term.conn, term.linked = conn, true
	term.mu.Unlock()
	term.flush()
	term.flush()
	if err := core.TerminalVisible("h", false); err != nil {
		t.Fatal(err)
	}
	term.flush()
	if len(conn.said) != 2 || !conn.said[0] || conn.said[1] {
		t.Fatalf("told the machine %v, want shown, then hidden", conn.said)
	}
}

type windowConn struct {
	*streamConn
	said []bool
}

func (c *windowConn) Show(visible bool) error { c.said = append(c.said, visible); return nil }

// A machine that does not answer leaves the notice without words; the same terminals are told once.
func TestTerminalsThatNeedThePersonAreToldOncePerChange(t *testing.T) {
	asked := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case asked <- r.URL.Query().Get("workspace"):
		default:
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	c, p := sendCore(t)
	s := &session{}
	client := api.New(server.URL, config.Credential{AccessToken: "token", TokenType: "Bearer"}, server.Client())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	waiting := []api.AppTerminal{{ID: "t1", Name: "api", MachineID: "m1", MachineName: "nas", State: "needs_you", Since: time.UnixMilli(5), Workspace: "acme"}}
	c.tellTerminals(ctx, s, client, waiting)
	c.tellTerminals(ctx, s, client, waiting)
	event := waitEvent(t, p, func(map[string]any) bool { return true })
	rows, _ := event["terminals"].([]any)
	if event["type"] != "terminal.attention" || len(rows) != 1 || len(p.events) != 0 {
		t.Fatalf("told %v, %d more", event, len(p.events))
	}
	if row := rows[0].(map[string]any); row["id"] != "t1" || row["machine"] != "nas" || row["program"] != nil || row["workspace"] != "acme" {
		t.Fatalf("row %v", row)
	}
	if workspace := <-asked; workspace != "acme" { // whatever the app shows
		t.Fatalf("asked for the words in workspace %q", workspace)
	}
	c.tellTerminals(ctx, s, client, nil)
	if event := waitEvent(t, p, func(map[string]any) bool { return true }); len(event["terminals"].([]any)) != 0 {
		t.Fatalf("seen, yet told %v", event)
	}
	off := false
	c.device.Store(&api.AppDevice{TerminalNotices: &off})
	c.tellTerminals(ctx, s, client, waiting)
	if len(p.events) != 0 {
		t.Fatalf("switched off, yet told %v", <-p.events)
	}
}

func TestProgramName(t *testing.T) {
	for app, want := range map[string]string{"claude-code": "Claude", "codex": "Codex", "": "", "-": ""} {
		if got := programName(app); got != want {
			t.Errorf("%q is called %q, want %q", app, got, want)
		}
	}
}
