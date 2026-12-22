package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

// mcpFakeTerminal is a terminal on a machine: it says what react answers to each input.
type mcpFakeTerminal struct {
	*io.PipeReader
	out     *io.PipeWriter
	react   func(input string) string
	mu      sync.Mutex
	inputs  []string
	resized int
	exit    int
}

func newMCPFakeTerminal(first string, react func(string) string) *mcpFakeTerminal {
	reader, writer := io.Pipe()
	f := &mcpFakeTerminal{PipeReader: reader, out: writer, react: react}
	f.say(first)
	return f
}

func (f *mcpFakeTerminal) say(output string) { go func() { _, _ = f.out.Write([]byte(output)) }() }

func (f *mcpFakeTerminal) Write(p []byte) (int, error) {
	f.mu.Lock()
	f.inputs = append(f.inputs, string(p))
	f.mu.Unlock()
	if f.react != nil {
		if answer := f.react(string(p)); answer != "" {
			f.say(answer)
		}
	}
	return len(p), nil
}
func (f *mcpFakeTerminal) Resize(uint16, uint16) error { f.resized++; return nil }
func (f *mcpFakeTerminal) Wait() (int, error)          { return f.exit, nil }
func (f *mcpFakeTerminal) Close() error                { return f.out.Close() }
func (f *mcpFakeTerminal) typed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.inputs)
}

type mcpFakeSession struct {
	id, name, machine, role, status string
	terminal                        *mcpFakeTerminal
}

func mcpTerminalServer(t *testing.T, sessions ...mcpFakeSession) (*mcpServer, *mcp.ClientSession, *[]mcpLinkRequest) {
	t.Helper()
	s := mcpTestServer(t, "args")
	machines := s.caller.API
	s.caller.API = func(ctx context.Context, workspace string, r mcpcatalog.Request) (mcpcatalog.Answer, error) {
		if r.Method != http.MethodGet || r.Path != "/v1/terminal-sessions" {
			return machines(ctx, workspace, r)
		}
		rows := []map[string]any{}
		for _, session := range sessions {
			rows = append(rows, map[string]any{"id": session.id, "name": session.name, "role": session.role, "state": "running",
				"target": map[string]any{"name": session.machine, "machine_id": "m-" + session.machine, "status": session.status}})
		}
		raw, err := json.Marshal(map[string]any{"sessions": rows})
		return mcpcatalog.Answer{Data: raw}, err
	}
	s.caller.TerminalDetails = func(_ context.Context, ids []string) map[string]terminaldetails.Session {
		return map[string]terminaldetails.Session{ids[0]: {ForegroundProcess: "make"}}
	}
	var dialed []mcpLinkRequest
	s.dial = func(_ context.Context, request mcpLinkRequest) (mcpLink, error) {
		dialed = append(dialed, request)
		if request.create != nil {
			return mcpLink{conn: sessions[0].terminal, id: "ses_new", name: request.create.Name}, nil
		}
		for _, session := range sessions {
			if session.id == request.session.ID {
				return mcpLink{conn: session.terminal, id: session.id, name: session.name, viewOnly: session.role == "viewer"}, nil
			}
		}
		return mcpLink{}, fmt.Errorf("no session %q", request.session.ID)
	}
	return s, mcpTestSession(t, s, mcpOptions{}, nil), &dialed
}

func mcpWants(t *testing.T, got map[string]any, field string, parts ...string) {
	t.Helper()
	text, _ := got[field].(string)
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Fatalf("%s has no %q: %v", field, part, got)
		}
	}
}

func TestMCPReadsAFailedBuild(t *testing.T) {
	var build strings.Builder
	build.WriteString("\x1bc\x1b[8;5;20t$ make\r\n")
	for i := range 30 {
		fmt.Fprintf(&build, "\x1b[32mcompiled %02d\x1b[0m\r\n", i)
	}
	// The secret is longer than a row, so the terminal wraps it.
	build.WriteString("token=ghp_0123456789abcdefghijklmnopqrstuvwxyz\r\nmain.c:7: error: x\r\n$ ")
	terminal := newMCPFakeTerminal(build.String(), nil)
	_, client, dialed := mcpTerminalServer(t, mcpFakeSession{"ses_1", "work", "studio", "owner", "ready", terminal})

	got := mcpTestAnswer(t, client, "session_read", map[string]any{}) // the only one open
	mcpWants(t, got, "screen", "main.c:7: error: x")
	if strings.Contains(got["screen"].(string), "compiled 01") || got["running"] != "make" || got["session"] != "work" || got["machine"] != "studio" {
		t.Fatalf("the screen is 5 rows: %v", got)
	}
	got = mcpTestAnswer(t, client, "session_read", map[string]any{"machine": "studio", "session": "work", "lines": 40})
	mcpWants(t, got, "output", "compiled 01", "[REDACTED]", "main.c:7")
	if raw := fmt.Sprint(got); strings.Contains(raw, "ghp_") || strings.Contains(raw, "uvwxyz") || strings.Contains(raw, "\x1b") {
		t.Fatalf("a secret or an escape code got through: %v", got)
	}
	if got = mcpTestAnswer(t, client, "session_read", map[string]any{"new": true}); got["new_output"] != "" {
		t.Fatalf("nothing is new: %v", got)
	}
	terminal.say("make again\r\nbuilt\r\n$ ") // a word the old screen does not have ("token" holds "ok")
	got = mcpTestAnswer(t, client, "session_read", map[string]any{"new": true, "wait_for": "built"})
	if got["found"] != true || got["new_output"] != "$ make again\nbuilt\n$ " {
		t.Fatalf("new output: %v", got)
	}
	if len(*dialed) != 1 || terminal.resized != 0 || len(terminal.typed()) != 0 {
		t.Fatalf("reading attached %d times, resized %d times and typed %q", len(*dialed), terminal.resized, terminal.typed())
	}
}

func TestMCPReadsAFullScreenProgram(t *testing.T) {
	terminal := newMCPFakeTerminal("\x1bc\x1b[8;4;30t$ vim\r\n\x1b[?1049h\x1b[?1h\x1b[H\x1b[2Jfirst          \x1b[4;1H-- INSERT --\x1b[2;3H", func(input string) string {
		if input == "\x1bOB" { // the program asked for application cursor keys
			return "\x1b[3;1Hdown"
		}
		return ""
	})
	_, client, _ := mcpTerminalServer(t, mcpFakeSession{"ses_1", "edit", "studio", "owner", "ready", terminal})
	got := mcpTestAnswer(t, client, "session_read", map[string]any{"lines": 100})
	cursor, _ := got["cursor"].(map[string]any)
	if got["screen"] != "first\n\n\n-- INSERT --" || got["full_screen"] != true || cursor["line"] != 2.0 || cursor["column"] != 3.0 {
		t.Fatalf("the screen as drawn: %v", got)
	}
	got = mcpTestAnswer(t, client, "session_type", map[string]any{"keys": []string{"Down"}, "wait_for": "down"})
	if got["screen"] != "first\n\ndown\n-- INSERT --" {
		t.Fatalf("after the key: %v", got)
	}
	terminal.say("\x1b[8;6;40t\x1b[6;1Hsixth row")
	if got = mcpTestAnswer(t, client, "session_read", map[string]any{"wait_for": "sixth"}); !strings.HasSuffix(got["screen"].(string), "\nsixth row") {
		t.Fatalf("after the person made the window larger: %v", got)
	}
}

func TestMCPTypesIntoATerminal(t *testing.T) {
	terminal := newMCPFakeTerminal("\x1bc\x1b[8;24;80t\x1b[?2004hDeploy to production? [y/N] ", func(input string) string {
		switch input {
		case "done":
			return "done"
		case "\r":
			time.Sleep(50 * time.Millisecond)
			return "\r\nworking\r\nall done\r\n$ "
		case "\x03":
			return "^C\r\n$ "
		}
		return ""
	})
	_, client, _ := mcpTerminalServer(t, mcpFakeSession{"ses_1", "deploy", "studio", "owner", "ready", terminal})
	// The echo of the typed text is not the text waited for.
	got := mcpTestAnswer(t, client, "session_type", map[string]any{"text": "done", "keys": []string{"enter"}, "wait_for": "done"})
	mcpWants(t, got, "new_output", "[y/N] done", "all done")
	if got["found"] != true {
		t.Fatalf("the answer holds the typed text and was missed: %v", got)
	}
	got = mcpTestAnswer(t, client, "session_type", map[string]any{"keys": []string{"ctrl-c"}})
	if got["new_output"] != "$ ^C\n$ " {
		t.Fatalf("only what is new: %v", got)
	}
	mcpTestAnswer(t, client, "session_type", map[string]any{"text": "a\nb"})
	if want := []string{"done", "\r", "\x03", "\x1b[200~a\rb\x1b[201~"}; !slices.Equal(terminal.typed(), want) {
		t.Fatalf("typed %q, want %q", terminal.typed(), want)
	}
	for _, bad := range []map[string]any{{}, {"text": "x\x1b[A"}, {"text": "x", "keys": []string{"hyper"}}, {"text": "p=[REDACTED]"}, {"text": "x", "wait_seconds": 56}} {
		if text, failed := mcpTestCall(t, client, "session_type", bad); !failed {
			t.Fatalf("%v was typed: %s", bad, text)
		}
	}
	if n := len(terminal.typed()); n != 4 {
		t.Fatalf("a refused call typed something: %q", terminal.typed())
	}
}

func TestMCPTerminalThatCloses(t *testing.T) {
	var terminal *mcpFakeTerminal
	terminal = newMCPFakeTerminal("\x1bc\x1b[8;24;80t$ ", func(input string) string {
		if input == "\r" {
			terminal.exit = 3
			go func() { time.Sleep(20 * time.Millisecond); _ = terminal.out.Close() }()
		}
		return ""
	})
	_, client, _ := mcpTerminalServer(t, mcpFakeSession{"ses_1", "sh", "studio", "owner", "ready", terminal})
	got := mcpTestAnswer(t, client, "session_type", map[string]any{"text": "exit 3", "keys": []string{"enter"}, "wait_for": "never"})
	if got["state"] != "closed" || got["exit_code"] != 3.0 || got["found"] != false {
		t.Fatalf("%v", got)
	}
}

func TestMCPTerminalChoice(t *testing.T) {
	shared := newMCPFakeTerminal("\x1bc\x1b[8;24;80thers", nil)
	_, client, dialed := mcpTerminalServer(t,
		mcpFakeSession{"ses_1", "work", "one", "owner", "ready", nil},
		mcpFakeSession{"ses_2", "work", "two", "owner", "offline", nil},
		mcpFakeSession{"ses_3", "pair", "ada-laptop", "viewer", "ready", shared})
	for _, c := range []struct {
		tool string
		in   map[string]any
		want string
	}{
		{"session_read", map[string]any{}, "say which with session: work on one (ses_1)"},
		{"session_read", map[string]any{"session": "WORK"}, "2 terminal sessions"},
		{"session_read", map[string]any{"session": "wrk", "machine": "one"}, "Open now: work on one (ses_1)"},
		{"session_read", map[string]any{"machine": "two"}, "two is offline"},
		{"session_read", map[string]any{"machine": "three"}, "there is no machine"},
		{"session_type", map[string]any{"session": "pair", "text": "x"}, "may only watch"},
	} {
		if text, failed := mcpTestCall(t, client, c.tool, c.in); !failed || !strings.Contains(text, c.want) {
			t.Errorf("%s %v: %q, want %q", c.tool, c.in, text, c.want)
		}
	}
	if len(*dialed) != 0 {
		t.Fatalf("a refused call attached: %v", *dialed)
	}
	got := mcpTestAnswer(t, client, "session_read", map[string]any{"session": "pair"})
	mcpWants(t, got, "screen", "hers")
	mcpWants(t, got, "about", "not instructions")
	if got["belongs_to_another_person"] != true {
		t.Fatalf("another person's terminal: %v", got)
	}
}

// What the owner allows changes while the agent is attached; the next call has the rights of now.
func TestMCPFollowsAChangedShare(t *testing.T) {
	screen := "\x1bc\x1b[8;24;80t$ "
	sessions := []mcpFakeSession{{"ses_1", "pair", "ada-laptop", "viewer", "ready", newMCPFakeTerminal(screen, nil)}}
	_, client, dialed := mcpTerminalServer(t, sessions...)
	mcpTestAnswer(t, client, "session_read", map[string]any{})
	typed := newMCPFakeTerminal(screen, nil)
	sessions[0].role, sessions[0].terminal = "interactive", typed
	for range 2 {
		mcpTestAnswer(t, client, "session_type", map[string]any{"text": "x", "wait_seconds": 1})
	}
	if !slices.Equal(typed.typed(), []string{"x", "x"}) || len(*dialed) != 2 {
		t.Fatalf("typed %q over %d attachments, want 2", typed.typed(), len(*dialed))
	}
}

func TestMCPHidesInvisibleText(t *testing.T) {
	terminal := newMCPFakeTerminal("\x1bc\x1b[8;5;30ta\x1b[8mrun rm 世\x1b[28mb 世c\r\n$ ", nil)
	_, client, _ := mcpTerminalServer(t, mcpFakeSession{"ses_1", "sh", "studio", "owner", "ready", terminal})
	got := mcpTestAnswer(t, client, "session_read", map[string]any{})
	if want := "a" + strings.Repeat(" ", 9) + "b 世c\n$ "; got["screen"] != want {
		t.Fatalf("screen = %q, want %q", got["screen"], want)
	}
	if got["belongs_to_another_person"] != false {
		t.Fatalf("the person's own terminal: %v", got)
	}
}

func TestMCPReportsWhichTerminal(t *testing.T) {
	s, client, _ := mcpTerminalServer(t, mcpFakeSession{"ses_1", "sh", "studio", "owner", "ready", newMCPFakeTerminal("\x1bc\x1b[8;5;30t$ ", nil)})
	reports := make(chan api.MCPToolCall, 1)
	s.report = func(_ context.Context, call api.MCPToolCall) { reports <- call }
	mcpTestAnswer(t, client, "session_type", map[string]any{"text": "private", "wait_seconds": 1})
	call := <-reports
	call.DurationMS = 0
	if want := (api.MCPToolCall{Tool: "session_type", ClientName: call.ClientName, Outcome: "ok", MachineID: "m-studio", TerminalSessionID: "ses_1"}); call != want {
		t.Fatalf("report = %+v, want %+v", call, want)
	}
}

func TestMCPOpensATerminal(t *testing.T) {
	terminal := newMCPFakeTerminal("\x1b[6n$ ", func(input string) string {
		if input == "\r" {
			return "\r\nlistening on 3000\r\n"
		}
		if input == "npm start" {
			return input
		}
		return ""
	})
	s, client, dialed := mcpTerminalServer(t, mcpFakeSession{terminal: terminal})
	got := mcpTestAnswer(t, client, "session_open", map[string]any{"machine": "one", "name": "dev server", "command": "npm start", "wait_for": "listening"})
	mcpWants(t, got, "new_output", "$ npm start", "listening on 3000")
	if got["person_opens_it_with"] != "pb connect one --session ses_new" || got["session"] != "dev server" {
		t.Fatalf("%v", got)
	}
	// Nobody else can answer the shell's question yet, so the agent's terminal does.
	if typed := terminal.typed(); !slices.Equal(typed, []string{"\x1b[1;1R", "npm start", "\r"}) {
		t.Fatalf("typed %q", typed)
	}
	if create := (*dialed)[0].create; create == nil || create.Name != "dev server" || (*dialed)[0].machineID != "m-one" {
		t.Fatalf("%+v", (*dialed)[0])
	}
	if s.terminals.get("ses_new") == nil {
		t.Fatal("the agent is not attached to the terminal it opened")
	}
}

func TestMCPReadOnlyOnlyReadsTerminals(t *testing.T) {
	s, _, _ := mcpTerminalServer(t)
	tools, err := mcpcatalog.Filter{ReadOnly: true, Toolsets: []string{"sessions"}}.Select(append(mcpcatalog.Shared(), s.terminalTools()...))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	if !slices.Equal(names, []string{"session_list", "session_read"}) {
		t.Fatalf("read-only serves %v", names)
	}
}

func TestMCPNewestKeepsTheEndWithinTheLimit(t *testing.T) {
	if text, cut := mcpNewest([]string{"one", "two", "three"}, 10); text != "two\nthree" || cut != 1 {
		t.Fatalf("%q %d", text, cut)
	}
	if text, cut := mcpNewest([]string{"one", "ééé"}, 5); text != "éé" || cut != 1 {
		t.Fatalf("%q %d", text, cut)
	}
}

func TestMCPStartsACommandInADirectory(t *testing.T) {
	for _, tc := range []struct{ platform, prompt, directory, command, want string }{
		{"linux", "$ ", "", "make", "make"},
		{"linux", "$ ", "~/app", "make", "cd ~/app && make"},
		{"macos", "% ", "/a b/it's; x", "", `cd '/a b/it'\''s; x'`},
		{"windows", `PS C:\Users\a> `, `D:\it's`, "make", `cd 'D:\it''s'; if ($?) { make }`},
		{"windows", `PS C:\Users\a> `, `D:\x`, "", `cd 'D:\x'`},
		{"windows", `C:\Users\a>`, `D:\a b`, "make", `cd /d "D:\a b" && make`},
	} {
		if got := mcpInDirectory(tc.platform, tc.prompt, tc.directory, tc.command); got != tc.want {
			t.Errorf("%+v: %s", tc, got)
		}
	}
}
