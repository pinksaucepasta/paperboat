package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/spf13/cobra"
)

// exitFake is the server as pb exit sees it: one machine, its presence, and whether the viewer snapshot
// offers it as an exit node this user may use.
type exitFake struct {
	mu       sync.Mutex
	exitNode bool
	listed   bool
	online   bool
}

func newExitFake(t *testing.T) (*exitFake, string) {
	t.Helper()
	fake := &exitFake{listed: true, online: true}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		machine := api.UserMachine{ID: "mch_exit1", Alias: "exit-box", Online: fake.online, State: "active"}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/machines":
			writeAPIData(t, w, map[string]any{"items": []api.UserMachine{machine}, "pagination": map[string]any{"limit": 200, "offset": 0, "total": 1, "next_offset": nil}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/client-configuration":
			writeAPIData(t, w, map[string]string{"version": "1", "machines_url": "https://console.example.test/machines", "console_url": "https://console.example.test", "installer_base_url": "https://install.example.test"})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/machines/mch_exit1":
			if fake.online && fake.listed && fake.exitNode {
				t.Error("the machine of an allowed exit node was read: the services answer already says it is online")
			}
			writeAPIData(t, w, machine)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/machine-services":
			items := []map[string]any{}
			if fake.listed && fake.online { // as the server: only online machines are listed
				where := []string{}
				if fake.exitNode {
					where = append(where, "personal")
				}
				items = append(items, map[string]any{"machine_id": "mch_exit1", "alias": "exit-box", "services": []any{}, "port_names": []any{}, "top_level_names": []any{}, "exit_node": fake.exitNode, "exit_workspaces": where})
			}
			writeAPIData(t, w, map[string]any{"items": items})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return fake, server.URL
}

func (f *exitFake) set(exitNode, listed, online bool) {
	f.mu.Lock()
	f.exitNode, f.listed, f.online = exitNode, listed, online
	f.mu.Unlock()
}

func runExitCLI(t *testing.T, serverURL, stateRoot string, args ...string) (int, string, string) {
	t.Helper()
	return runExitCLIWith(t, "paperboat", "127.0.0.1:17392", serverURL, stateRoot, args...)
}

func runExitCLIWith(t *testing.T, browser, socks5, serverURL, stateRoot string, args ...string) (int, string, string) {
	t.Helper()
	root := t.TempDir()
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, serverURL)
	socket := filepath.Join(commandRuntimeTestRoot(t), "pb.sock") // short: macOS refuses a socket path over 104 bytes
	if runtime.GOOS == "windows" {
		socket = `\\.\pipe\pb-exit-command-test`
	}
	ctx := withHostDependencies(context.Background(), func(d *hostDependencies) {
		d.localProxy = func(context.Context) (string, string) { return browser, socks5 }
		d.daemonPaths = func() (localapi.Paths, error) {
			return localapi.Paths{StateRoot: stateRoot, RuntimeRoot: stateRoot, SocketPath: socket, LockPath: filepath.Join(stateRoot, "daemon.lock")}, nil
		}
	})
	var stdout, stderr bytes.Buffer
	code := run(ctx, append([]string{"--config", configPath}, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

const exitScopeLine = "Web browsing and apps that use the system proxy go through exit-box."

const exitScope = exitScopeLine + `
Other apps use your own network. To send one through exit-box, set its SOCKS5 proxy to 127.0.0.1:17392, for example:
  curl -x socks5h://127.0.0.1:17392 <url>   or   git -c http.proxy=socks5h://127.0.0.1:17392 clone <url>
`

func TestExitUseRefusesAMachineTheSnapshotDoesNotOffer(t *testing.T) {
	fake, serverURL := newExitFake(t)
	state := t.TempDir()
	for _, listed := range []bool{true, false} {
		fake.set(false, listed, true)
		code, stdout, stderr := runExitCLI(t, serverURL, state, "exit", "use", "exit-box")
		if code == 0 || strings.Contains(stdout, "go through") {
			t.Fatalf("listed=%v: refused machine was used: code=%d stdout=%q", listed, code, stdout)
		}
		if !strings.Contains(stderr, "exit_node") || !strings.Contains(stderr, "pb exit offer exit-box") || !strings.Contains(stderr, "owner") {
			t.Fatalf("listed=%v: refusal does not name the policy action and who can allow it: %q", listed, stderr)
		}
		if _, err := os.Stat(exitnode.Path(state)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("listed=%v: a refused machine was saved as the exit node: %v", listed, err)
		}
	}
}

func TestAnExitNodeIsUsedInTheWorkspaceThatOffersIt(t *testing.T) {
	items := []api.MachineServicesMachine{{MachineID: "m", ExitNode: true, ExitWorkspaces: []string{"personal", "team-a"}}}
	for workspace, want := range map[string]bool{"personal": true, "team-a": true, "team-b": false} {
		if got, err := exitNodeAllowed(items, nil, "m", workspace); err != nil || got != want {
			t.Errorf("in %q: %v %v, want %v", workspace, got, err, want)
		}
	}
}

func TestExitUseStatusOffKeepTheHonestScope(t *testing.T) {
	fake, serverURL := newExitFake(t)
	fake.set(true, true, true)
	state := t.TempDir()

	code, stdout, stderr := runExitCLI(t, serverURL, state, "exit", "use", "exit-box")
	if code != 0 || stdout != exitScope {
		t.Fatalf("use: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	selection, ok, err := exitnode.Load(exitnode.Path(state))
	if err != nil || !ok || selection.MachineID != "mch_exit1" || selection.Alias != "exit-box" || strings.Join(selection.Direct, " ") != "127.0.0.1 console.example.test" {
		t.Fatalf("saved selection = %+v %v %v", selection, ok, err)
	}
	if code, stdout, _ = runExitCLI(t, serverURL, state, "exit", "status"); code != 0 || stdout != exitScope {
		t.Fatalf("status: code=%d stdout=%q", code, stdout)
	}

	fake.set(true, true, false)
	code, stdout, _ = runExitCLI(t, serverURL, state, "exit", "status")
	if code != 0 || strings.Contains(stdout, "go through exit-box") || !strings.Contains(stdout, "exit-box is offline") || !strings.Contains(stdout, "blocked, not sent directly") || !strings.Contains(stdout, "pb exit off") {
		t.Fatalf("offline status claims the exit: %q", stdout)
	}
	fake.set(false, false, true)
	code, stdout, _ = runExitCLI(t, serverURL, state, "exit", "status", "--json")
	var status exitnode.Status
	if code != 0 || json.Unmarshal([]byte(stdout), &status) != nil || status.State != exitnode.NotAllowed || status.MachineID != "mch_exit1" || !strings.Contains(status.Line, "exit_node") {
		t.Fatalf("withdrawn status: code=%d %q", code, stdout)
	}

	// A company proxy, no desktop or a stopped local proxy: the status never claims web browsing goes through.
	fake.set(true, true, true)
	for browser, want := range map[string]string{"other_proxy": "another proxy setting", "no_desktop": "no graphical session", "not_set": "pb daemon restart"} {
		code, stdout, _ = runExitCLIWith(t, browser, "", serverURL, state, "exit", "status")
		if code != 0 || !strings.Contains(stdout, "does not go through exit-box") || !strings.Contains(stdout, want) || strings.Contains(stdout, "SOCKS5") {
			t.Fatalf("%s: code=%d stdout=%q", browser, code, stdout)
		}
	}

	if code, stdout, _ = runExitCLI(t, serverURL, state, "exit", "off"); code != 0 || stdout != "No exit node. All apps use your network.\n" {
		t.Fatalf("off: code=%d stdout=%q", code, stdout)
	}
	if _, ok, _ := exitnode.Load(exitnode.Path(state)); ok {
		t.Fatal("off kept the selection")
	}
	if code, stdout, _ = runExitCLI(t, "http://127.0.0.1:1", state, "exit", "status"); code != 0 || stdout != "No exit node. All apps use your network.\n" {
		t.Fatalf("status with no selection needs the server: code=%d stdout=%q", code, stdout)
	}
	if code, _, _ = runExitCLI(t, serverURL, state, "exit", "off"); code != 0 {
		t.Fatalf("a second off failed: %d", code)
	}
}

func TestDoctorExitNodeLine(t *testing.T) {
	selection := exitnode.Selection{MachineID: "mch_1", Alias: "exit-box"}
	if check := doctorExitNodeCheck(exitnode.Evaluate(selection, true, true, true).OnThisComputer("paperboat", ""), nil); check.Status != doctorpkg.StatusPass || check.Summary != exitScopeLine {
		t.Fatalf("active: %+v", check)
	}
	if check := doctorExitNodeCheck(exitnode.Evaluate(selection, true, true, true).OnThisComputer("other_proxy", ""), nil); check.Status != doctorpkg.StatusWarning || check.Fix != "pb exit status" {
		t.Fatalf("another proxy: %+v", check)
	}
	for _, status := range []exitnode.Status{exitnode.Evaluate(selection, true, true, false), exitnode.Evaluate(selection, true, false, true)} {
		check := doctorExitNodeCheck(status, nil)
		if check.Status != doctorpkg.StatusWarning || check.Fix != "pb exit off" || strings.Contains(check.Summary, "go through exit-box") {
			t.Fatalf("%s: %+v", status.State, check)
		}
	}
	check := doctorExitNodeCheck(exitnode.Status{}, errors.New(strings.Repeat("x", 2000)))
	if check.Status != doctorpkg.StatusWarning || len(check.Summary) > 512 {
		t.Fatalf("failure: %+v", check)
	}
}

// Two checks of one name end pb doctor without a report.
func TestDoctorListsTheExitNodeOnce(t *testing.T) {
	state := t.TempDir()
	if err := exitnode.Save(exitnode.Path(state), exitnode.Selection{MachineID: "mch_1", Alias: "exit-box", Workspace: "ws_1", SelectedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	command := &cobra.Command{}
	command.SetContext(withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.daemonPaths = func() (localapi.Paths, error) { return localapi.Paths{StateRoot: state}, nil }
	}))
	seen := map[string]int{}
	for _, probe := range doctorProbes(command, localapi.Snapshot{DaemonState: "ready"}, nil) {
		if seen[probe.Code]++; seen[probe.Code] > 1 {
			t.Errorf("two checks are named %q", probe.Code)
		}
	}
	if seen["exit_node"] != 1 {
		t.Errorf("the exit node is listed %d times", seen["exit_node"])
	}
}

// The service sets the system proxy a moment after the choice: pb exit use waits for it.
func TestExitUseWaitsForTheSystemProxy(t *testing.T) {
	asked := 0
	awaitBrowsers(withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.localProxy = func(context.Context) (string, string) {
			if asked++; asked < 3 {
				return "not_set", ""
			}
			return "paperboat", ""
		}
	}))
	if asked != 3 {
		t.Fatalf("asked %d times", asked)
	}
}

func TestStatusSaysWhenTheExitNodeIsOffline(t *testing.T) {
	state := t.TempDir()
	ctx := withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.localProxy = func(context.Context) (string, string) { return "paperboat", "" }
		d.daemonPaths = func() (localapi.Paths, error) { return localapi.Paths{StateRoot: state}, nil }
	})
	line := func(account *localapi.AccountStatus) string {
		var out strings.Builder
		writeExitNodeLine(ctx, &out, account)
		return out.String()
	}
	node := func(online bool) *localapi.AccountStatus {
		return &localapi.AccountStatus{ExitNodes: []localapi.ExitNode{{ID: "mch_exit1", Name: "exit-box", Online: online, Workspaces: []string{"personal"}}}}
	}
	if got := line(node(false)); got != "" {
		t.Fatalf("no exit node selected: %q", got)
	}
	if err := exitnode.Save(exitnode.Path(state), exitnode.Selection{MachineID: "mch_exit1", Alias: "exit-box", Workspace: "personal", SelectedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		account *localapi.AccountStatus
		want    string
	}{{nil, ""}, {node(true), "Exit node: Web browsing and apps that use the system proxy go through exit-box."}, {node(false), "Exit node: exit-box is offline. Web browsing"}, {&localapi.AccountStatus{}, "Exit node: You may no longer use exit-box"}} {
		if got := line(c.account); !strings.HasPrefix(got, c.want) || (got == "") != (c.want == "") {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}

func TestExitStatusAsksInTheChoicesWorkspace(t *testing.T) {
	var mu sync.Mutex
	var reply func(http.ResponseWriter)
	var saw []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/machine-services":
			writeAPIData(t, w, map[string]any{"items": []any{}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/machines/mch_exit1":
			saw = append(saw, r.URL.Query().Get("workspace"))
			reply(w)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	state := t.TempDir()
	if err := exitnode.Save(exitnode.Path(state), exitnode.Selection{MachineID: "mch_exit1", Alias: "exit-box", Workspace: "team-a", SelectedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		reply func(http.ResponseWriter)
		want  exitnode.State
	}{
		{"offline in the choice workspace", func(w http.ResponseWriter) {
			writeAPIData(t, w, api.UserMachine{ID: "mch_exit1", Alias: "exit-box", Online: false, State: "active"})
		}, exitnode.Offline},
		{"workspace no longer available", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"workspace_unavailable","message":"This workspace is unavailable to the current account."}}`))
		}, exitnode.NotAllowed},
		{"the team's sign-in is due", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"team_sso_required","message":"This team requires single sign-on.","details":{"team_id":"team-a"}}}`))
		}, exitnode.SignInDue},
		{"machine missing in the choice workspace", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"user_machine_not_found","message":"Machine was not found."}}`))
		}, exitnode.NotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			reply, saw = tc.reply, nil
			mu.Unlock()
			code, stdout, stderr := runExitCLI(t, server.URL, state, "--workspace", "personal", "exit", "status", "--json")
			var status exitnode.Status
			if code != 0 || json.Unmarshal([]byte(stdout), &status) != nil || status.State != tc.want || status.MachineID != "mch_exit1" {
				t.Fatalf("code=%d stdout=%q stderr=%q, want state %s", code, stdout, stderr, tc.want)
			}
			if says := strings.Contains(status.Line, "`pb switch team-a`"); says != (tc.want == exitnode.SignInDue) {
				t.Errorf("the status names the sign-in command: %v, in %q", says, status.Line)
			}
			mu.Lock()
			got := append([]string(nil), saw...)
			mu.Unlock()
			if len(got) != 1 || got[0] != "team-a" {
				t.Fatalf("machine lookup workspaces %v, want [team-a]", got)
			}
		})
	}
}
