package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

func testMachine(id, alias string, online bool) api.UserMachine {
	machine := api.UserMachine{ID: id, Alias: alias, Online: online, State: "ready", Platform: "linux"}
	machine.Capabilities.TerminalHost.Configured, machine.Capabilities.TerminalHost.Observed = true, online
	machine.Capabilities.FileReceive.Configured = true
	return machine
}

func testSession(id, name, machineID, machine string, ago time.Duration) machineSession {
	at := time.Now().Add(-ago)
	return machineSession{target: environmentTarget{kind: environmentUserMachine, id: machineID, name: machine}, session: api.TerminalSession{ID: id, Name: name, State: "running", LastActiveAt: &at}}
}

func testHomeView() homeView {
	return homeView{
		loaded: true, currentMachine: "m_here", favorites: favoriteSet{},
		machines: []api.UserMachine{testMachine("m_here", "laptop", true), testMachine("m_nas", "nas", false), testMachine("m_build", "build", true)},
		sessions: []machineSession{testSession("s1", "deploy", "m_build", "build", time.Minute), testSession("s2", "backup", "m_nas", "nas", 0)},
	}
}

func rowsWithPrefix(items []selector.Item, prefix string) []selector.Item {
	return slices.DeleteFunc(slices.Clone(items), func(item selector.Item) bool { return !strings.HasPrefix(item.ID, prefix) })
}

// Home starts with the way back to work: sessions that can be reached, then machines that are online.
func TestHomeListsSessionsAndMachinesFirst(t *testing.T) {
	rows := homeRows(t.Context(), testHomeView())
	want := []string{"session:m_build:s1", "session:m_nas:s2", "machine:m_build", "machine:m_nas", "machine:m_here", "add-machine", "share", "send"}
	if got := itemIDs(rows)[:len(want)]; !slices.Equal(got, want) {
		t.Fatalf("home starts with %v, want %v", got, want)
	}
	if rows[0].Description != "build · 1m ago" || rows[1].Description != "nas · machine offline" || rows[2].Description != "Online · Linux" {
		t.Fatalf("rows = %+v", rows[:3])
	}
	for _, id := range []string{"all-sessions", "environment-variables", "transfers", "inbox", "team", "doctor", "settings"} {
		if !slices.Contains(itemIDs(rows), id) {
			t.Errorf("home lost %s", id)
		}
	}
}

func TestHomeKeepsLongListsShortButSearchable(t *testing.T) {
	view := testHomeView()
	for index := range 20 {
		view.machines = append(view.machines, testMachine(fmt.Sprintf("m_%d", index), fmt.Sprintf("node-%02d", index), true))
		view.sessions = append(view.sessions, testSession(fmt.Sprintf("s_%d", index), "shell", "m_build", "build", time.Hour))
	}
	rows := homeRows(t.Context(), view)
	visible := func(prefix string) (count int) {
		for _, row := range rowsWithPrefix(rows, prefix) {
			if !row.Hidden {
				count++
			}
		}
		return count
	}
	if visible("session:") != homeSessionRows || visible("machine:") != homeMachineRows {
		t.Fatalf("visible: %d sessions, %d machines", visible("session:"), visible("machine:"))
	}
	if len(rowsWithPrefix(rows, "machine:")) != 23 || !slices.Contains(itemIDs(rows), "machines") {
		t.Fatal("the other machines cannot be found")
	}
}

func TestHomeSaysWhatIsWrongAndOffersTheWayOut(t *testing.T) {
	for _, test := range []struct {
		name string
		view homeView
		want string
	}{
		{"loading", homeView{}, "loading"},
		{"signed out", homeView{loaded: true, err: config.ErrNoCredentials}, "login"},
		{"server down", homeView{loaded: true, err: errors.New("offline")}, "retry"},
		{"no computer yet", homeView{loaded: true}, "setup"},
	} {
		t.Run(test.name, func(t *testing.T) {
			rows := homeRows(t.Context(), test.view)
			if rows[0].ID != test.want || rows[0].Title == "" {
				t.Fatalf("first row = %+v, want %s", rows[0], test.want)
			}
		})
	}
	view := testHomeView()
	view.err = errors.New("offline") // known rows stay: the menu itself says they are old
	if rows := homeRows(t.Context(), view); rows[0].ID != "session:m_build:s1" {
		t.Fatalf("known rows were replaced by %+v", rows[0])
	}
}

func TestHomeInboxRowShowsTheCount(t *testing.T) {
	view := testHomeView()
	view.inbox = 2
	if row := rowsWithPrefix(homeRows(t.Context(), view), "inbox")[0]; row.Title != "Team Inbox (2)" {
		t.Fatalf("inbox row = %+v", row)
	}
}

func TestHomeOffersATypedPort(t *testing.T) {
	if rows := homeTypedRows("3000"); len(rows) != 1 || rows[0].ID != "share:3000" {
		t.Fatalf("rows = %v", rows)
	}
	for _, value := range []string{"", "3", "99999", "node 3000", "-80"} {
		if rows := homeTypedRows(value); rows != nil {
			t.Errorf("%q offered %v", value, rows)
		}
	}
}

func homeTestServer(t *testing.T) (*api.Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		page := map[string]any{"limit": limit, "offset": 0, "total": 0, "next_offset": nil}
		var data any
		switch r.URL.Path {
		case "/v1/machines":
			page["total"] = 1
			data = map[string]any{"items": []any{testMachine("m_build", "build", false)}, "pagination": page}
		case "/v1/terminal-sessions":
			if r.URL.Query().Get("state") != "running" {
				t.Errorf("sessions query = %s", r.URL.RawQuery)
			}
			data = map[string]any{"items": []any{}, "pagination": page}
		default:
			data = []any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(server.Close)
	return api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client()), func() []string {
		mu.Lock()
		defer mu.Unlock()
		slices.Sort(paths)
		return slices.Clone(paths)
	}
}

// Opening home costs one request per part, and while this computer's service runs, its answers keep the
// status live without asking Paperboat again.
func TestHomeLoadsOnceAndRefreshesFromTheLocalService(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	client, requests := homeTestServer(t)
	ctx := withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.warmSnapshot = func(context.Context) (localapi.Snapshot, error) {
			return localapi.Snapshot{Machines: []localapi.MachineStatus{{ID: "m_build", RuntimeState: "ready"}}}, nil
		}
	})
	script := &menuScript{t: t}
	command := script.command(ctx)
	command.SetContext(withDependencies(command.Context(), defaultHomeDependencies, func(d *homeDependencies) {
		d.backend = func(*cobra.Command) (*api.Client, error) { return client, nil }
	}))
	home := newHomeData(command, url.Values{}, false)
	view, err := home.wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(view.machines) != 1 || view.machines[0].Online {
		t.Fatalf("machines = %+v", view.machines)
	}
	if got := requests(); !slices.Equal(got, []string{"/v1/favorites", "/v1/machines", "/v1/terminal-sessions"}) {
		t.Fatalf("requests = %v", got)
	}
	for range 3 {
		if err := home.refresh(command.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if !home.snapshot().machines[0].Online || len(requests()) != 3 {
		t.Fatalf("status from the local service: online=%v, requests=%v", home.snapshot().machines[0].Online, requests())
	}
	home.expire()
	if err := home.refresh(command.Context()); err != nil || len(requests()) != 6 {
		t.Fatalf("an expired view was not reloaded: %v, %v", err, requests())
	}
}

func TestHomeRowsDoTheirMainJob(t *testing.T) {
	for _, test := range []struct {
		selection selector.Result
		want      []string
	}{
		{selector.Result{Item: selector.Item{ID: "machine:m_build"}}, nil}, // its menu opens
		{selector.Result{Item: selector.Item{ID: "session:m_build:s1"}}, []string{"session attach m_build s1"}},
		{selector.Result{Item: selector.Item{ID: "machine:m_nas"}}, nil},
		{selector.Result{Item: selector.Item{ID: "loading"}}, nil},
	} {
		script := &menuScript{t: t}
		command := script.command(t.Context())
		client, _ := homeTestServer(t)
		home := &homeData{command: command, client: client, view: testHomeView()}
		if err := runHomeSelection(command, home, test.selection); err != nil {
			t.Fatal(err)
		}
		assertRuns(t, script.runs, test.want...)
		if wantMenu := test.want == nil && test.selection.Item.ID != "loading"; wantMenu != (len(script.titles) == 1) {
			t.Errorf("%+v opened %q", test.selection, script.titles)
		}
	}
}

// Every row of home opens its own screen or runs its own command. A new row needs a line here.
func TestEveryHomeRowOpens(t *testing.T) {
	opens := map[string]string{
		"session:m_build:s1": "pb session attach m_build s1", "session:m_nas:s2": "pb session attach m_nas s2",
		"machine:m_build": "build", "machine:m_nas": "nas", "machine:m_here": "laptop", "machines": "Machines", "add-machine": "Add machine",
		"share": "Share a port", "share:3000": "pb tunnel 3000 --background --json", "send": "Send files", "services": "Services", "exit-node": "Exit node",
		"all-sessions": "Sessions", "environment-variables": "Environment variables", "transfers": "Sent files", "inbox": "Team Inbox", "team": "Teams",
		"doctor": "Diagnostics", "settings": "terminal", "login": "pb login", "setup": "pb setup", "retry": "", "loading": "",
	}
	rows := append(homeRows(t.Context(), testHomeView()), homeTypedRows("3000")...)
	rows = append(rows, homeItems()...)
	for _, err := range []error{config.ErrNoCredentials, errors.New("offline")} {
		rows = append(rows, homeRows(t.Context(), homeView{loaded: true, err: err})...)
	}
	for _, row := range rows {
		want, listed := opens[row.ID]
		if row.ID == "sessions" {
			continue // stands for the session rows
		}
		if !listed {
			t.Errorf("row %q is not in this test", row.ID)
			continue
		}
		client, _ := homeTestServer(t)
		script := &menuScript{t: t}
		opened := ""
		ctx := withEnvDependencies(t.Context(), func(d *envDependencies) {
			d.backendForCommand = func(*cobra.Command) (*api.Client, error) { return client, nil }
		})
		command := script.command(ctx)
		command.SetContext(withHomeDependencies(command.Context(), func(d *homeDependencies) {
			d.backend = func(*cobra.Command) (*api.Client, error) { return client, nil }
			d.loading = func(command *cobra.Command, title, _ string, work func(context.Context) error) error {
				if title == "Paperboat" { // the page around a pb command
					return work(command.Context())
				}
				opened = title
				return selector.ErrCanceled
			}
		}))
		home := &homeData{command: command, client: client, view: testHomeView()}
		command.SetContext(context.WithValue(command.Context(), homeDataKey{}, home))
		err := runHomeSelection(command, home, selector.Result{Item: row})
		switch {
		case opened != "":
		case len(script.runs) > 0:
			opened = "pb " + strings.Join(script.runs[0], " ")
		case len(script.titles) > 0:
			opened = script.titles[0]
		case err != nil:
			opened = err.Error()
		}
		if want != opened && (want == "" || !strings.Contains(opened, want)) {
			t.Errorf("row %q opens %q, want %q (%v)", row.ID, opened, want, err)
		}
	}
}

// The commands stay on the screen until the person leaves it, and Enter copies the one they picked.
func TestAddMachineCopiesTheCommand(t *testing.T) {
	script := &menuScript{t: t, steps: []menuStep{{pick: "curl one"}, {pick: "irm two"}}, output: func([]string) (string, error) {
		return `{"data":{"expires_at":"2026-12-25T10:00:00Z","linux_macos_command":"curl one","windows_command":"irm two"}}`, nil
	}}
	command := script.command(t.Context())
	if err := runHomeSelection(command, &homeData{command: command}, selector.Result{Item: addMachineItem}); !errors.Is(err, selector.ErrCanceled) {
		t.Fatal(err)
	}
	assertRuns(t, script.runs, "machine add --json")
	if !slices.Equal(script.copied, []string{"curl one", "irm two"}) || len(script.menus) != 3 {
		t.Fatalf("copied %q in %d screens", script.copied, len(script.menus))
	}
}

func TestSendListsFilesHereAndFindsDroppedPaths(t *testing.T) {
	directory := t.TempDir()
	for _, name := range []string{"report one.pdf", ".hidden"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	items := sendItems(directory, directory, []string{filepath.Join(directory, "report one.pdf"), filepath.Join(directory, "deep", "notes.txt")})
	if len(items) != 2 || items[0].Title != "report one.pdf" || items[0].Hidden || !items[1].Hidden {
		t.Fatalf("items = %+v", items)
	}
	if expandHome("~/x", "/home/me") != "/home/me/x" || expandHome("~other/x", "/home/me") != "~other/x" {
		t.Fatal("home folder expansion")
	}
	for value, want := range map[string]bool{"report": false, "~/report.pdf": true, "./report.pdf": true, "": false} {
		if looksLikePath(value) != want {
			t.Errorf("looksLikePath(%q) = %v", value, !want)
		}
	}
}
