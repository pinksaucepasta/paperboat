package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/tray"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// The tray feed's tests drive the real trayFeed with fake outside effects (trayFeedDeps) and read what it sends as the
// menu bar app would: JSON lines of tray.Message. Menus are checked by substrings of Menu.Text, not goldens.

const testConsole = "https://console.example.test"

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) messages(t *testing.T) []tray.Message {
	t.Helper()
	s.mu.Lock()
	data := slices.Clone(s.b.Bytes())
	s.mu.Unlock()
	var out []tray.Message
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var message tray.Message
		if err := json.Unmarshal([]byte(line), &message); err != nil {
			t.Fatalf("the feed wrote a line that is not a protocol message: %q: %v", line, err)
		}
		out = append(out, message)
	}
	return out
}

func (s *syncBuffer) notifications(t *testing.T) []tray.Notification {
	var out []tray.Notification
	for _, message := range s.messages(t) {
		if message.Notify != nil {
			out = append(out, *message.Notify)
		}
	}
	return out
}

func (s *syncBuffer) copies(t *testing.T) []string {
	var out []string
	for _, message := range s.messages(t) {
		if message.Copy != "" {
			out = append(out, message.Copy)
		}
	}
	return out
}

// menuText is the last menu the feed sent, as text ("" before any).
func (s *syncBuffer) menuText(t *testing.T) string {
	messages := s.messages(t)
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Menu != nil {
			return messages[i].Menu.Text()
		}
	}
	return ""
}

// menuTexts is every menu the feed sent, in order, as text.
func (s *syncBuffer) menuTexts(t *testing.T) []string {
	var out []string
	for _, message := range s.messages(t) {
		if message.Menu != nil {
			out = append(out, message.Menu.Text())
		}
	}
	return out
}

func (s *syncBuffer) menuCount(t *testing.T) int {
	count := 0
	for _, message := range s.messages(t) {
		if message.Menu != nil {
			count++
		}
	}
	return count
}

// feedFake is every outside effect of the feed, recorded.
type feedFake struct {
	cuts         string
	mu           sync.Mutex
	version      string // what paperboatd reports as its version
	loginUser    string
	offline      bool
	starting     bool
	updateState  string // JSON of the update state; "" makes the read fail
	trustPending bool
	exitNode     func(context.Context) tray.Exit
	// override answers an admin request itself (handled true) or leaves it to the defaults.
	override     func(adminapi.Request) (handled bool, response adminapi.Response, err error)
	requests     []adminapi.Request
	deadlines    map[adminapi.Op]time.Duration
	opened       []string
	openErr      error
	terminals    [][]string
	terminalErr  error
	pbCalls      [][]string
	pbFn         func(args []string) ([]byte, error)
	elevated     [][]string
	elevatedErr  error
	commandMode  string
	commandArgs  [][]string
	commands     []*exec.Cmd
	active       string // the active workspace this account's settings name
	snapshots    func(ctx context.Context) (<-chan localapi.Snapshot, <-chan error)
	snapshotRun  int
	prefPath     string
	teamPage     string // the company sign-in page of a team that needs one
	teamSignedIn func(context.Context) error
}

func (f *feedFake) admin(ctx context.Context, request adminapi.Request) (adminapi.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, request)
	if deadline, ok := ctx.Deadline(); ok {
		f.deadlines[request.Op] = time.Until(deadline)
	}
	override, version, loginUser, offline, starting, updateState := f.override, f.version, f.loginUser, f.offline, f.starting, f.updateState
	f.mu.Unlock()
	if override != nil {
		if handled, response, err := override(request); handled {
			return response, err
		}
	}
	switch request.Op {
	case adminapi.OpStatus:
		result, _ := json.Marshal(adminapi.Status{Version: version, LoginUser: loginUser, Online: !offline, HostReady: !starting})
		return adminapi.Response{OK: true, Result: result}, nil
	case adminapi.OpUpdateState:
		if updateState == "" {
			return adminapi.Response{}, errors.New("no update state")
		}
		return adminapi.Response{OK: true, Result: json.RawMessage(updateState)}, nil
	}
	return adminapi.Response{OK: true}, nil
}

// ops are the operations the actions asked for, without the feed's own polling of status and update state.
func (f *feedFake) ops() []adminapi.Op {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []adminapi.Op
	for _, request := range f.requests {
		if request.Op != adminapi.OpStatus && request.Op != adminapi.OpUpdateState {
			out = append(out, request.Op)
		}
	}
	return out
}

func (f *feedFake) count(op adminapi.Op) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, request := range f.requests {
		if request.Op == op {
			n++
		}
	}
	return n
}

func (f *feedFake) lastRequest(op adminapi.Op) adminapi.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.requests) - 1; i >= 0; i-- {
		if f.requests[i].Op == op {
			return f.requests[i]
		}
	}
	return adminapi.Request{}
}

func (f *feedFake) deadline(op adminapi.Op) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deadlines[op]
}

func (f *feedFake) openedLinks() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.opened)
}

func (f *feedFake) pbRuns() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.pbCalls)
}

func (f *feedFake) deps() trayFeedDeps {
	return trayFeedDeps{
		cuts:  func(context.Context) string { return f.cuts },
		admin: f.admin,
		terminal: func(argv []string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.terminals = append(f.terminals, argv[1:])
			return f.terminalErr
		},
		open: func(link string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.opened = append(f.opened, link)
			return f.openErr
		},
		pb: func(_ context.Context, args ...string) ([]byte, error) {
			f.mu.Lock()
			f.pbCalls = append(f.pbCalls, args)
			fn := f.pbFn
			f.mu.Unlock()
			if fn != nil {
				return fn(args)
			}
			return nil, nil
		},
		teamPage: func(context.Context, string) (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.teamPage, nil
		},
		teamSignedIn: func(ctx context.Context, _ string) error { return f.teamSignedIn(ctx) },
		guard: func(context.Context) (bool, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.trustPending, nil
		},
		workspace: func() (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.active, nil
		},
		snapshots: func(ctx context.Context) (<-chan localapi.Snapshot, <-chan error) {
			f.mu.Lock()
			f.snapshotRun++
			fn := f.snapshots
			f.mu.Unlock()
			if fn != nil {
				return fn(ctx)
			}
			snapshots, failures := make(chan localapi.Snapshot), make(chan error)
			go func() { <-ctx.Done(); close(snapshots); close(failures) }() // a stream that stays quiet until the feed ends
			return snapshots, failures
		},
		exitNode: func(ctx context.Context) tray.Exit {
			if f.exitNode == nil {
				return tray.Exit{}
			}
			return f.exitNode(ctx)
		},
		prefPath: func() (string, error) {
			if f.prefPath == "" {
				return "", errors.New("no configuration folder")
			}
			return f.prefPath, nil
		},
		now: func() time.Time { return time.Date(2026, 12, 17, 12, 0, 30, 0, time.UTC) },
		command: func(ctx context.Context, args ...string) (*exec.Cmd, error) {
			self, err := os.Executable()
			if err != nil {
				return nil, err
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			f.commandArgs = append(f.commandArgs, args)
			command := exec.CommandContext(ctx, self)
			command.Env = append(os.Environ(), "PB_TRAY_FEED_HELPER="+f.commandMode)
			f.commands = append(f.commands, command)
			return command, nil
		},
		elevated: func(_ context.Context, args ...string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.elevated = append(f.elevated, args)
			return f.elevatedErr
		},
	}
}

func newTestFeed(t *testing.T, login bool) (*trayFeed, *feedFake, *syncBuffer) {
	t.Helper()
	fake := &feedFake{version: buildinfo.Version, active: "personal", deadlines: map[adminapi.Op]time.Duration{}, prefPath: filepath.Join(t.TempDir(), "config", "menu.json")}
	command := &cobra.Command{Use: "__tray-feed"}
	command.SetContext(t.Context())
	out := &syncBuffer{}
	return newTrayFeed(command, out, fake.deps(), login), fake, out
}

// readyFeed is a signed-in feed whose daemon is up, with the menu sent once.
func readyFeed(t *testing.T) (*trayFeed, *feedFake, *syncBuffer) {
	t.Helper()
	f, fake, out := newTestFeed(t, false)
	f.update(func(s *tray.State) {
		s.Service, s.SignedIn, s.Controls, s.MachinesKnown = tray.ServiceReady, true, true, true
		s.Snapshot = localapi.Snapshot{DaemonState: "ready", SSHDomain: "pb.example.test", SSHEndings: []string{"pb.example.test"}}
		s.Account, s.OpenAtLogin, s.ThisMachine = "dev@example.test", true, "laptop"
	})
	return f, fake, out
}

// click is one click the app sent, run to its end.
func (f *trayFeed) click(ctx context.Context, action string) {
	if action == tray.ActionConnect || action == tray.ActionDisconnect {
		f.wantSwitch(action == tray.ActionConnect, 0)
	}
	f.do(ctx, action)
}

func (f *trayFeed) setState(change func(*tray.State)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.state)
}

// setAccount gives the feed the daemon's account and the active workspace without a snapshot round.
func (f *trayFeed) setAccount(account *localapi.AccountStatus, workspace string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.account, f.workspace = account, workspace
}

// accountSnapshot is a ready snapshot whose account has Personal (with inbox requests and machines, id: name) and
// Team One.
func accountSnapshot(inbox int, machines map[string]string, local ...localapi.MachineStatus) localapi.Snapshot {
	return localapi.Snapshot{DaemonState: "ready", Machines: local, Account: &localapi.AccountStatus{
		Email: "dev@example.test", ConsoleURL: testConsole,
		Workspaces: []localapi.WorkspaceStatus{
			{ID: "personal", Name: "Personal", Kind: "personal", Machines: machines, Inbox: inbox},
			{ID: "team-1", Name: "Team One", Kind: "team", Machines: map[string]string{}, Inbox: 5},
		},
	}}
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func oneNotification(t *testing.T, out *syncBuffer) tray.Notification {
	t.Helper()
	notes := out.notifications(t)
	if len(notes) != 1 {
		t.Fatalf("notifications %+v, want exactly one", notes)
	}
	return notes[0]
}

func TestTrayFeedConnectAndDisconnectUseTheOnlineAndOfflineOperations(t *testing.T) {
	f, fake, out := readyFeed(t)
	f.click(t.Context(), tray.ActionConnect)
	f.click(t.Context(), tray.ActionDisconnect)
	if got := fake.ops(); !slices.Equal(got, []adminapi.Op{adminapi.OpOnline, adminapi.OpOffline}) {
		t.Fatalf("operations %v", got)
	}
	if notes := out.notifications(t); len(notes) != 0 {
		t.Fatalf("a successful action notified: %+v", notes)
	}
	// Each action refreshes what the menu shows from paperboatd.
	waitFor(t, "the status read after each action", func() bool { return fake.count(adminapi.OpStatus) >= 2 })
	// The admin call is bounded.
	if d := fake.deadline(adminapi.OpOnline); d <= 0 || d > trayActionTimeout {
		t.Fatalf("online call deadline %v, want within %v", d, trayActionTimeout)
	}
}

func TestTrayFeedAFailedActionNotifiesWithItsOwnTitleAndTheError(t *testing.T) {
	for action, title := range map[string]string{
		tray.ActionConnect:    "Couldn't connect Paperboat",
		tray.ActionDisconnect: "Couldn't disconnect Paperboat",
		tray.ActionUpdate:     "Couldn't update Paperboat",
	} {
		t.Run(action, func(t *testing.T) {
			f, fake, out := readyFeed(t)
			fake.override = func(request adminapi.Request) (bool, adminapi.Response, error) {
				if request.Op == adminapi.OpStatus || request.Op == adminapi.OpUpdateState {
					return false, adminapi.Response{}, nil
				}
				return true, adminapi.Response{}, errors.New("paperboatd said no")
			}
			f.click(t.Context(), action)
			if note := oneNotification(t, out); note.Title != title || note.Body != "paperboatd said no" || note.Action != "" {
				t.Fatalf("notification %+v, want %q", note, title)
			}
		})
	}
}

func TestTrayFeedUnknownActionIsReportedNotIgnored(t *testing.T) {
	f, _, out := readyFeed(t)
	f.do(t.Context(), "make-coffee:now")
	if note := oneNotification(t, out); note.Title != "Paperboat couldn't do that" || !strings.Contains(note.Body, "make-coffee") {
		t.Fatalf("notification %+v", note)
	}
}

func TestTrayFeedUpdateRunsUpdateNowAndShowsUpdatingWhileItRuns(t *testing.T) {
	f, fake, out := readyFeed(t)
	f.setState(func(s *tray.State) {
		s.Update = &tray.Update{Version: "2026.12.17.0", Available: "2026.12.18.0", State: "waiting", Supported: true}
	})
	fake.updateState = `{"version":"2026.12.17.0","available":"2026.12.18.0","state":"waiting","supported":true}` // what each status read after the call finds
	started, release := make(chan struct{}), make(chan struct{})
	fake.override = func(request adminapi.Request) (bool, adminapi.Response, error) {
		if request.Op == adminapi.OpUpdateNow {
			close(started)
			<-release
			return true, adminapi.Response{OK: true}, nil
		}
		return false, adminapi.Response{}, nil
	}
	done := make(chan struct{})
	go func() { f.do(t.Context(), tray.ActionUpdate); close(done) }()
	<-started
	if text := out.menuText(t); !strings.Contains(text, "Updating to 2026.12.18.0…") || strings.Contains(text, "<update>") {
		t.Fatalf("menu while updating:\n%s", text)
	}
	close(release)
	<-done
	if text := out.menuText(t); strings.Contains(text, "Updating to") || !strings.Contains(text, "Update waiting: 2026.12.18.0  <update>") {
		t.Fatalf("menu after the update call returned:\n%s", text)
	}
	if got := fake.ops(); !slices.Equal(got, []adminapi.Op{adminapi.OpUpdateNow}) {
		t.Fatalf("operations %v", got)
	}
	if d := fake.deadline(adminapi.OpUpdateNow); d <= trayActionTimeout || d > trayUpdateTimeout {
		t.Fatalf("update-now deadline %v, want the update bound %v", d, trayUpdateTimeout)
	}
}

// An update that ends connections from this computer says so first; the second click goes ahead.
func TestTrayFeedUpdateSaysWhatItEndsFirst(t *testing.T) {
	f, fake, out := readyFeed(t)
	fake.cuts = "This ends 1 pb ssh connection from this computer."
	f.do(t.Context(), tray.ActionUpdate)
	if note := oneNotification(t, out); note.Title != "Update now?" || note.Body != "This ends 1 pb ssh connection from this computer. Choose Update again to go ahead." || len(fake.ops()) != 0 {
		t.Fatalf("notification %+v, operations %v", note, fake.ops())
	}
	f.do(t.Context(), tray.ActionUpdate)
	if got := fake.ops(); !slices.Contains(got, adminapi.OpUpdateNow) {
		t.Fatalf("the second click did not update: %v", got)
	}
}

func TestTrayFeedAFailedUpdateStopsShowingUpdating(t *testing.T) {
	f, fake, out := readyFeed(t)
	f.setState(func(s *tray.State) {
		s.Update = &tray.Update{Available: "2026.12.18.0", State: "waiting", Supported: true}
	})
	fake.override = func(request adminapi.Request) (bool, adminapi.Response, error) {
		return request.Op == adminapi.OpUpdateNow, adminapi.Response{}, errors.New("download failed")
	}
	f.do(t.Context(), tray.ActionUpdate)
	if text := out.menuText(t); strings.Contains(text, "Updating to") {
		t.Fatalf("still updating after the failure:\n%s", text)
	}
	if note := oneNotification(t, out); note.Title != "Couldn't update Paperboat" || note.Body != "download failed" {
		t.Fatalf("notification %+v", note)
	}
}

func TestTrayFeedAutoUpdateTogglesTheUpdateSettings(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		t.Run(fmt.Sprintf("automatic=%v", automatic), func(t *testing.T) {
			f, fake, _ := readyFeed(t)
			f.setState(func(s *tray.State) { s.Update = &tray.Update{Supported: true, Automatic: automatic} })
			f.do(t.Context(), tray.ActionAutoUpdate)
			request := fake.lastRequest(adminapi.OpUpdateSettings)
			var args adminapi.UpdateSettingsArgs
			if request.Op != adminapi.OpUpdateSettings || json.Unmarshal(request.Args, &args) != nil || args.Enabled == nil || *args.Enabled != !automatic || args.LocalTime != "" {
				t.Fatalf("request %+v args %+v, want enabled=%v and nothing else", request, args, !automatic)
			}
		})
	}
}

func TestTrayFeedARoleRefusalTurnsTheControlsOffSoTheMenuShowsStatusOnly(t *testing.T) {
	f, fake, out := readyFeed(t)
	f.update(func(s *tray.State) {
		s.Update = &tray.Update{Available: "2026.12.18.0", State: "waiting", Supported: true}
	}) // sends the menu
	fake.loginUser = "owner-account" // the account paperboatd belongs to is not this one
	fake.override = func(request adminapi.Request) (bool, adminapi.Response, error) {
		if request.Op == adminapi.OpOnline {
			return true, adminapi.Response{}, &adminapi.RoleError{Need: adminapi.RoleUser, LoginUser: "owner-account", Message: "Paperboat on this computer is used by owner-account"}
		}
		return false, adminapi.Response{}, nil
	}
	if text := out.menuText(t); !strings.Contains(text, "<disconnect>") || !strings.Contains(text, "<update>") {
		t.Fatalf("fixture: the owner's menu offers the controls:\n%s", text)
	}
	f.click(t.Context(), tray.ActionConnect)
	text := out.menuText(t)
	for _, controlled := range []string{"<connect>", "<disconnect>", "<update>", "<auto-update>"} {
		if strings.Contains(text, controlled) {
			t.Errorf("menu still offers %s after the refusal:\n%s", controlled, text)
		}
	}
	if !strings.Contains(text, "Set up for owner-account on this computer") || !strings.Contains(text, "<console>") {
		t.Fatalf("menu after the refusal:\n%s", text)
	}
	if note := oneNotification(t, out); note.Title != "Couldn't connect Paperboat" || !strings.Contains(note.Body, "owner-account") {
		t.Fatalf("notification %+v", note)
	}
}

func TestTrayFeedAnotherAccountsMenuIsStatusOnlyFromTheFirstRead(t *testing.T) {
	f, fake, out := newTestFeed(t, false)
	fake.loginUser = "owner-account"
	f.readLocal(t.Context())
	text := out.menuText(t)
	if strings.Contains(text, "<connect>") || strings.Contains(text, "<disconnect>") || strings.Contains(text, "<sign-in>") || !strings.Contains(text, "Set up for owner-account on this computer") {
		t.Fatalf("menu of an account that does not own Paperboat here:\n%s", text)
	}
}

func TestTrayFeedWorkspaceSwitchesThroughPbSwitchAndTheMenuFollowsAtOnce(t *testing.T) {
	f, fake, out := readyFeed(t)
	fake.pbFn = func(args []string) ([]byte, error) {
		if len(args) == 3 && args[0] == "switch" {
			fake.mu.Lock()
			fake.active = args[2]
			fake.mu.Unlock()
		}
		return nil, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.observeSnapshot(accountSnapshot(0, map[string]string{}))
	go f.localLoop(ctx)
	waitFor(t, "the active workspace", func() bool { return strings.Contains(out.menuText(t), "Workspace: Personal") })

	f.do(ctx, tray.ActionWorkspace+":team-1")
	if runs := fake.pbRuns(); len(runs) != 1 || !slices.Equal(runs[0], []string{"switch", "--", "team-1"}) {
		t.Fatalf("pb runs %v, want exactly `pb switch -- team-1` (an id is never read as a flag)", runs)
	}
	// The local loop wakes at once (not after its 10 s) and shows the new workspace from the daemon's account.
	waitFor(t, "the menu after the switch", func() bool {
		text := out.menuText(t)
		return strings.Contains(text, "Workspace: Team One") && strings.Contains(text, "[x] Team One  <workspace:team-1>") && strings.Contains(text, "[ ] Personal  <workspace:personal>")
	})
	// Team One's 5 waiting requests were there before: a switch is not an arrival.
	if notes := out.notifications(t); len(notes) != 0 {
		t.Fatalf("notifications %+v", notes)
	}
}

func TestTrayFeedAFailedWorkspaceSwitchNotifiesAndDoesNotRefresh(t *testing.T) {
	f, fake, out := readyFeed(t)
	fake.pbFn = func([]string) ([]byte, error) { return nil, errors.New("workspace not found") }
	f.do(t.Context(), tray.ActionWorkspace+":gone")
	if note := oneNotification(t, out); note.Title != "Couldn't switch workspace" || note.Body != "workspace not found" {
		t.Fatalf("notification %+v", note)
	}
	if len(f.refresh) != 0 {
		t.Fatal("a failed switch asked for a refresh")
	}
}

// A team that needs company sign-in opens its page; the switch follows once the server says it is done.
func TestTrayFeedSwitchesAfterTheCompanySignIn(t *testing.T) {
	f, fake, out := readyFeed(t)
	page := "https://console.example.test/login/team/team-1"
	fake.teamPage = page
	signedIn := make(chan struct{})
	fake.teamSignedIn = func(ctx context.Context) error {
		select {
		case <-signedIn:
			fake.mu.Lock()
			fake.teamPage = ""
			fake.mu.Unlock()
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.do(t.Context(), tray.ActionWorkspace+":team-1")
	fake.mu.Lock()
	opened := slices.Clone(fake.opened)
	fake.mu.Unlock()
	if !slices.Equal(opened, []string{page}) || len(fake.pbRuns()) != 0 {
		t.Fatalf("opened %v, pb runs %v; want the page and no switch yet", opened, fake.pbRuns())
	}
	close(signedIn)
	waitFor(t, "the switch after the sign-in", func() bool { return len(fake.pbRuns()) == 1 })
	if run := fake.pbRuns()[0]; !slices.Equal(run, []string{"switch", "--", "team-1"}) || len(out.notifications(t)) != 0 {
		t.Fatalf("pb run %v, notifications %v", run, out.notifications(t))
	}
}

func TestTrayFeedAccountRowShowsTheNameWhileTheEmailIsHidden(t *testing.T) {
	f, _, _ := readyFeed(t)
	for _, want := range []struct{ email, name, row string }{
		{"dev@example.test", "Dev", "dev@example.test"},
		{"", "Dev", "Dev"},
		{"", "", ""}, // the menu says "Account"
	} {
		f.setAccount(&localapi.AccountStatus{Email: want.email, DisplayName: want.name}, "personal")
		f.showAccount()
		f.mu.Lock()
		row := f.state.Account
		f.mu.Unlock()
		if row != want.row {
			t.Errorf("email %q name %q: row %q, want %q", want.email, want.name, row, want.row)
		}
	}
}

func TestTrayFeedWithoutABrowserShowsTheSignInLinkAndWaits(t *testing.T) {
	f, fake, out := readyFeed(t)
	f.setAccount(accountSnapshot(0, map[string]string{}).Account, "personal")
	fake.teamPage, fake.openErr = "https://console.example.test/login/team/team-1", errors.New("no browser")
	fake.teamSignedIn = func(context.Context) error { return nil } // signed in on another device
	f.do(t.Context(), tray.ActionWorkspace+":team-1")
	waitFor(t, "the switch", func() bool { return len(fake.pbRuns()) == 1 })
	if note := oneNotification(t, out); note.Title != "Sign in to Team One" || !strings.Contains(note.Body, fake.teamPage) || !strings.Contains(note.Body, "dev@example.test") {
		t.Fatalf("notification %+v", note)
	}
}

func TestTrayFeedAnotherChoiceEndsTheWaitForACompanySignIn(t *testing.T) {
	f, fake, out := readyFeed(t)
	fake.teamPage = "https://console.example.test/login/team/team-1"
	ended := make(chan struct{})
	fake.teamSignedIn = func(ctx context.Context) error { <-ctx.Done(); close(ended); return ctx.Err() }
	f.do(t.Context(), tray.ActionWorkspace+":team-1")
	f.do(t.Context(), tray.ActionWorkspace+":personal")
	<-ended
	if runs := fake.pbRuns(); len(runs) != 1 || runs[0][2] != "personal" || len(out.notifications(t)) != 0 {
		t.Fatalf("pb runs %v, notifications %v; want only the switch to Personal", runs, out.notifications(t))
	}
}

func TestTrayFeedSaysThatACompanySignInWasNotFinished(t *testing.T) {
	f, fake, out := readyFeed(t)
	fake.teamPage = "https://console.example.test/login/team/team-1"
	fake.teamSignedIn = func(context.Context) error { return errors.New("not finished in time") }
	f.do(t.Context(), tray.ActionWorkspace+":team-1")
	waitFor(t, "the notification", func() bool { return len(out.notifications(t)) == 1 })
	if note := oneNotification(t, out); note.Title != "Couldn't sign in to team-1" || note.Body != "not finished in time" || len(fake.pbRuns()) != 0 {
		t.Fatalf("notification %+v, pb runs %v", note, fake.pbRuns())
	}
}

// The login itself ended while it waited: only the signed-out notice of the daemon's snapshot says so.
func TestTrayFeedSaysOnceThatTheLoginEndedDuringACompanySignIn(t *testing.T) {
	f, fake, out := readyFeed(t)
	f.observeSnapshot(accountSnapshot(0, map[string]string{}))
	fake.teamPage = "https://console.example.test/login/team/team-1"
	waited := make(chan context.Context, 1)
	fake.teamSignedIn = func(ctx context.Context) error { waited <- ctx; return api.ErrUnauthenticated }
	f.do(t.Context(), tray.ActionWorkspace+":team-1")
	<-(<-waited).Done() // canceled once the wait is over and what it had to say is said
	f.observeSnapshot(localapi.Snapshot{DaemonState: "awaiting_enrollment"})
	if note := oneNotification(t, out); note.Title != "Paperboat signed out" || note.Action != tray.ActionSignIn || len(fake.pbRuns()) != 0 {
		t.Fatalf("notification %+v, pb runs %v", note, fake.pbRuns())
	}
}

func TestTrayFeedSignOutRunsPbLogoutJSONAndRefreshes(t *testing.T) {
	f, fake, out := readyFeed(t)
	f.do(t.Context(), tray.ActionSignOut)
	if runs := fake.pbRuns(); len(runs) != 1 || !slices.Equal(runs[0], []string{"logout", "--json"}) {
		t.Fatalf("pb runs %v", runs)
	}
	if len(f.refresh) != 1 || len(out.notifications(t)) != 0 {
		t.Fatalf("refresh queued %d, notifications %v", len(f.refresh), out.notifications(t))
	}
	fake.pbFn = func([]string) ([]byte, error) { return nil, errors.New("the server is unreachable") }
	f.do(t.Context(), tray.ActionSignOut)
	if note := oneNotification(t, out); note.Title != "Couldn't sign out" || note.Body != "the server is unreachable" {
		t.Fatalf("notification %+v", note)
	}
}

func TestTrayFeedCopyActionsPutTheRightTextOnTheClipboard(t *testing.T) {
	f, _, out := readyFeed(t)
	f.setState(func(s *tray.State) {
		s.Machines = []localapi.MachineStatus{
			{ID: "m1", Alias: "Build-Box", SSHUser: "dev", SSHPort: 2222},
			{ID: "m2", Alias: "Plain"},
		}
		s.Snapshot.SSHDomain, s.Snapshot.SSHEndings = "pb.example.test", []string{"box.test", "pb.example.test"}
	})
	f.do(t.Context(), tray.ActionCopyMachine)
	f.do(t.Context(), tray.ActionCopySSH+":m1")
	f.do(t.Context(), tray.ActionCopySSH+":m2")
	want := []string{"laptop", "ssh -p 2222 dev@build-box.box.test", "ssh plain.box.test"}
	if got := out.copies(t); !slices.Equal(got, want) {
		t.Fatalf("clipboard messages %q, want %q", got, want)
	}
	f.do(t.Context(), tray.ActionCopySSH+":gone")
	if note := oneNotification(t, out); note.Title != "Paperboat couldn't do that" || note.Body != "that machine is no longer in this workspace" {
		t.Fatalf("notification %+v", note)
	}
	if len(out.copies(t)) != len(want) {
		t.Fatal("a machine that is gone put something on the clipboard")
	}
}

func TestTraySSHCommandSuitsWhatTheMachineListsAndSSHDomain(t *testing.T) {
	for name, test := range map[string]struct {
		machine localapi.MachineStatus
		domain  string
		want    string
	}{
		"before the SSH setup": {localapi.MachineStatus{Alias: "Build-Box"}, "", "pb ssh Build-Box"},
		"user and port":        {localapi.MachineStatus{Alias: "Build-Box", SSHUser: "dev", SSHPort: 2222}, "pb.example.test", "ssh -p 2222 dev@build-box.pb.example.test"},
		"default port 22":      {localapi.MachineStatus{Alias: "Box", SSHUser: "dev", SSHPort: 22}, "pb.example.test", "ssh dev@box.pb.example.test"},
		"no port listed":       {localapi.MachineStatus{Alias: "Box", SSHUser: "dev"}, "pb.example.test", "ssh dev@box.pb.example.test"},
		"no user listed":       {localapi.MachineStatus{Alias: "Box", SSHPort: 2200}, "pb.example.test", "ssh -p 2200 box.pb.example.test"},
		"name is lower-cased":  {localapi.MachineStatus{Alias: "BOX"}, "pb.example.test", "ssh box.pb.example.test"},
	} {
		names, _ := sshnames.New(test.domain, []string{test.domain})
		if got := traySSHCommand(test.machine, names); got != test.want {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
	names, err := sshnames.New("pb.example.test", []string{"pb.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	names = names.WithDomains([]sshnames.Domain{{Name: "home.example.org", Machines: []string{"box"}}})
	for alias, want := range map[string]string{"Box": "ssh box.home.example.org", "other": "ssh other.pb.example.test"} {
		if got := traySSHCommand(localapi.MachineStatus{Alias: alias}, names); got != want {
			t.Errorf("with another shown domain: %q, want %q", got, want)
		}
	}
}

func TestTrayFeedConsoleActionsOpenTheRightPages(t *testing.T) {
	f, fake, out := readyFeed(t)
	f.setAccount(&localapi.AccountStatus{ConsoleURL: testConsole}, "ws 1")
	fake.terminalErr = errNoTerminal // only then is the Console's terminal opened
	f.setState(func(s *tray.State) { s.Machines = []localapi.MachineStatus{{ID: "m1", Alias: "build-box"}} })
	for action, want := range map[string]string{
		tray.ActionTerminal + ":m1":       testConsole + "/terminals/new?machine=m1&workspace=ws+1",
		tray.ActionMachinePage + ":a b/c": testConsole + "/machines/a%20b%2Fc",
		tray.ActionMachines:               testConsole + "/machines",
		tray.ActionInbox:                  testConsole + "/files",
		tray.ActionAccount:                testConsole + "/account",
		tray.ActionConsole:                testConsole + "/",
	} {
		before := len(fake.openedLinks())
		f.do(t.Context(), action)
		if links := fake.openedLinks(); len(links) != before+1 || links[len(links)-1] != want {
			t.Errorf("%s opened %v, want %s", action, links[before:], want)
		}
	}
	if len(out.notifications(t)) != 0 {
		t.Fatalf("notifications %+v", out.notifications(t))
	}
}

func TestTrayFeedOpenTerminalRunsPBConnectInATerminal(t *testing.T) {
	f, fake, out := readyFeed(t)
	f.setState(func(s *tray.State) { s.Machines = []localapi.MachineStatus{{ID: "m1", Alias: "build-box"}} })
	f.do(t.Context(), tray.ActionTerminal+":m1")
	if len(fake.terminals) != 1 || !slices.Equal(fake.terminals[0], []string{"connect", "--", "build-box"}) || len(fake.openedLinks()) != 0 {
		t.Fatalf("terminals %v, links %v", fake.terminals, fake.openedLinks())
	}
	if len(out.notifications(t)) != 0 {
		t.Fatalf("notifications %+v", out.notifications(t))
	}
}

func TestTrayFeedConsoleActionsSayWhyBeforeTheServerNamedItsConsole(t *testing.T) {
	f, fake, out := readyFeed(t)
	f.do(t.Context(), tray.ActionMachines)
	if len(fake.openedLinks()) != 0 {
		t.Fatalf("opened %v without a Console address", fake.openedLinks())
	}
	if note := oneNotification(t, out); note.Title != "Paperboat couldn't do that" || !strings.Contains(note.Body, "Console") {
		t.Fatalf("notification %+v", note)
	}
	// And a browser that cannot open is reported with its error.
	f.setAccount(&localapi.AccountStatus{ConsoleURL: testConsole}, "personal")
	fake.openErr = errors.New("no browser found")
	f.do(t.Context(), tray.ActionConsole)
	if notes := out.notifications(t); len(notes) != 2 || notes[1].Body != "no browser found" {
		t.Fatalf("notifications %+v", notes)
	}
}

func TestTrayFeedSignInStreamsPbLoginJSONAndOpensTheApprovalPage(t *testing.T) {
	f, fake, out := readyFeed(t)
	fake.commandMode = "login-ok"
	f.do(t.Context(), tray.ActionSignIn)
	if len(fake.commandArgs) != 1 || !slices.Equal(fake.commandArgs[0], []string{"login", "--json"}) {
		t.Fatalf("started %v, want `pb login --json`", fake.commandArgs)
	}
	if links := fake.openedLinks(); !slices.Equal(links, []string{testConsole + "/approve?user_code=ABCD-EFGH"}) {
		t.Fatalf("opened %v", links)
	}
	if note := oneNotification(t, out); note.Title != "Signed in to Paperboat" || note.Body != "Signed in as Dev." {
		t.Fatalf("notification %+v", note)
	}
	if len(f.refresh) != 1 {
		t.Fatal("a sign-in did not ask for a refresh")
	}
}

func TestTrayFeedAFailedSignInShowsTheLastLineOfWhatPbSaid(t *testing.T) {
	f, fake, out := readyFeed(t)
	fake.commandMode = "login-denied"
	f.do(t.Context(), tray.ActionSignIn)
	if note := oneNotification(t, out); note.Title != "Couldn't sign in" || note.Body != "sign-in was denied" {
		t.Fatalf("notification %+v", note)
	}
	if len(f.refresh) != 0 {
		t.Fatal("a failed sign-in asked for a refresh")
	}
}

func TestTrayFeedSignInEndsTheLoginWhenTheApprovalPageCannotBeOpened(t *testing.T) {
	f, fake, out := readyFeed(t)
	fake.commandMode = "login-hang"
	fake.openErr = errors.New("no browser found")
	f.do(t.Context(), tray.ActionSignIn)
	if note := oneNotification(t, out); note.Title != "Couldn't sign in" || note.Body != "open the approval page: no browser found" {
		t.Fatalf("notification %+v", note)
	}
	command := fake.commands[0]
	ended := make(chan error, 1)
	go func() { ended <- command.Wait() }()
	select {
	case <-ended:
	case <-time.After(15 * time.Second):
		t.Fatal("the `pb login` child was left running after the approval page failed to open")
	}
}

func TestTrayFeedTrustRunsPbTrustElevated(t *testing.T) {
	f, fake, out := readyFeed(t)
	f.do(t.Context(), tray.ActionTrust)
	if len(fake.elevated) != 1 || !slices.Equal(fake.elevated[0], []string{"trust"}) {
		t.Fatalf("elevated runs %v", fake.elevated)
	}
	waitFor(t, "the guard and status read after trust", func() bool { return fake.count(adminapi.OpStatus) >= 1 })
	if len(out.notifications(t)) != 0 {
		t.Fatalf("notifications %+v", out.notifications(t))
	}
	fake.elevatedErr = errors.New("the password prompt was cancelled")
	f.do(t.Context(), tray.ActionTrust)
	if note := oneNotification(t, out); note.Title != "Browser HTTPS isn't set up" || note.Body != "the password prompt was cancelled" {
		t.Fatalf("notification %+v", note)
	}
}

func TestTrayFeedReportCopiesTheSupportReference(t *testing.T) {
	f, fake, out := readyFeed(t)
	// The shape `pb bugreport --json` prints: the reference is server_correlation_id.
	fake.pbFn = func([]string) ([]byte, error) {
		return []byte(`{"schema":"x","bundle_created":true,"uploaded":true,"server_correlation_id":"PB-7Q2-M9","next":"Tell the admin of boat.example.test."}`), nil
	}
	f.do(t.Context(), tray.ActionReport)
	if runs := fake.pbRuns(); len(runs) != 1 || !slices.Equal(runs[0], []string{"bugreport", "--json"}) {
		t.Fatalf("pb runs %v", runs)
	}
	if got := out.copies(t); !slices.Equal(got, []string{"PB-7Q2-M9"}) {
		t.Fatalf("clipboard %q", got)
	}
	notes := out.notifications(t)
	if len(notes) != 2 || notes[0].Title != "Sending a problem report" || notes[1].Title != "Problem report sent" || notes[1].Body != "Support reference PB-7Q2-M9 (copied). Tell the admin of boat.example.test." {
		t.Fatalf("notifications %+v", notes)
	}
	// The menu shows progress and then the reference, so it is seen with notifications switched off.
	if texts := out.menuTexts(t); !strings.Contains(strings.Join(texts, "\n"), "Sending problem report…") || !strings.Contains(texts[len(texts)-1], "Report sent: PB-7Q2-M9 (copy)  <copy-report>") {
		t.Fatalf("menus while and after the report:\n%s", strings.Join(texts, "\n=====\n"))
	}
	// A click on the reference copies it again and clears the row.
	f.do(t.Context(), tray.ActionCopyReport)
	if got := out.copies(t); !slices.Equal(got, []string{"PB-7Q2-M9", "PB-7Q2-M9"}) {
		t.Fatalf("clipboard %q", got)
	}
	if text := out.menuText(t); strings.Contains(text, "Report sent") {
		t.Fatalf("the reference row stayed after it was copied:\n%s", text)
	}
}

func TestTrayFeedReportFailuresAreSaidAndCopyNothing(t *testing.T) {
	for name, test := range map[string]struct {
		output string
		err    error
		want   string
	}{
		"pb names the problem":     {`{"error":{"message":"the upload was refused"}}`, errors.New("exit status 1"), "the upload was refused"},
		"pb fails without details": {``, errors.New("exit status 1"), "exit status 1"},
		"no reference came back":   {`{"ok":true}`, nil, "the report was sent but no support reference came back"},
	} {
		t.Run(name, func(t *testing.T) {
			f, fake, out := readyFeed(t)
			fake.pbFn = func([]string) ([]byte, error) { return []byte(test.output), test.err }
			f.do(t.Context(), tray.ActionReport)
			notes := out.notifications(t)
			if len(notes) != 2 || notes[1].Title != "Couldn't send the problem report" || notes[1].Body != test.want {
				t.Fatalf("notifications %+v, want a failure saying %q", notes, test.want)
			}
			if text := out.menuText(t); !strings.Contains(text, "Report failed: "+test.want+" (click to retry)  <report>") {
				t.Fatalf("the menu does not say the report failed (%q):\n%s", test.want, text)
			}
			if len(out.copies(t)) != 0 {
				t.Fatalf("clipboard %q after a failed report", out.copies(t))
			}
		})
	}
}

func TestTrayFeedHideQuitsTheAppAndOnlyAStartByHandBringsItBack(t *testing.T) {
	f, fake, out := newTestFeed(t, false)
	if err := os.MkdirAll(filepath.Dir(fake.prefPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fake.prefPath, []byte(`{"open_at_login":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.do(t.Context(), tray.ActionHide)
	if data, _ := os.ReadFile(fake.prefPath); string(data) != `{"open_at_login":false,"hidden":true}`+"\n" {
		t.Fatalf("preference file %q: hiding must keep the other choices", data)
	}
	if messages := out.messages(t); len(messages) != 1 || !messages[0].Quit {
		t.Fatalf("messages %+v, want exactly {quit}", messages)
	}
	// The login start stays away, even with Open at Login on.
	if err := os.WriteFile(fake.prefPath, []byte(`{"open_at_login":true,"hidden":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	login, _, loginOut := newTestFeed(t, true)
	login.deps.prefPath = f.deps.prefPath
	if err := login.run(strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	if messages := loginOut.messages(t); len(messages) != 1 || !messages[0].Quit {
		t.Fatalf("login start messages %+v, want exactly {quit}", messages)
	}
	// A start by hand shows the app again and clears the choice, so the next login starts it.
	hand, _, _ := newTestFeed(t, false)
	hand.deps.prefPath = f.deps.prefPath
	if err := hand.run(strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(fake.prefPath); string(data) != `{"open_at_login":true}`+"\n" {
		t.Fatalf("preference file %q after a start by hand", data)
	}
}

func TestTrayFeedOpenAtLoginTogglesTheAccountsPrivatePreference(t *testing.T) {
	f, fake, out := readyFeed(t)
	f.do(t.Context(), tray.ActionOpenAtLogin)
	if data, err := os.ReadFile(fake.prefPath); err != nil || string(data) != `{"open_at_login":false}`+"\n" {
		t.Fatalf("preference file %q %v", data, err)
	}
	if runtime.GOOS != "windows" { // Windows has no mode bits: the folder's ACL is the account's
		if info, err := os.Stat(fake.prefPath); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("preference file mode %v %v, want 0600", info.Mode(), err)
		}
		if info, err := os.Stat(filepath.Dir(fake.prefPath)); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("preference folder mode %v %v, want 0700", info.Mode(), err)
		}
	}
	if text := out.menuText(t); !strings.Contains(text, "[ ] Open at Login  <open-at-login>") {
		t.Fatalf("menu after turning it off:\n%s", text)
	}
	f.do(t.Context(), tray.ActionOpenAtLogin)
	if data, _ := os.ReadFile(fake.prefPath); string(data) != `{"open_at_login":true}`+"\n" {
		t.Fatalf("preference file after toggling back: %q", data)
	}
	if text := out.menuText(t); !strings.Contains(text, "[x] Open at Login  <open-at-login>") {
		t.Fatalf("menu after turning it on again:\n%s", text)
	}
	// With no configuration folder the choice cannot be kept: said, and the menu does not claim it changed.
	fake.prefPath = ""
	f.do(t.Context(), tray.ActionOpenAtLogin)
	if note := oneNotification(t, out); note.Title != "Paperboat couldn't do that" || note.Body != "no configuration folder" {
		t.Fatalf("notification %+v", note)
	}
	if text := out.menuText(t); !strings.Contains(text, "[x] Open at Login") {
		t.Fatalf("menu changed although nothing was saved:\n%s", text)
	}
}

func TestTrayFeedReadsTheOpenAtLoginChoice(t *testing.T) {
	f, fake, _ := newTestFeed(t, false)
	for name, test := range map[string]struct {
		content *string
		want    bool
	}{
		"no file yet (the default is on)": {nil, true},
		"turned off":                      {ptr(`{"open_at_login":false}`), false},
		"turned on":                       {ptr(`{"open_at_login":true}`), true},
		"damaged file (default on)":       {ptr(`{"open_at_`), true},
	} {
		_ = os.Remove(fake.prefPath)
		if test.content != nil {
			if err := os.MkdirAll(filepath.Dir(fake.prefPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(fake.prefPath, []byte(*test.content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := f.readPref(); err != nil || got.OpenAtLogin != test.want {
			t.Errorf("%s: %v %v, want %v", name, got.OpenAtLogin, err, test.want)
		}
	}
	// A path that cannot be read as a file is an error, not a silent default: the app would then ignore the choice.
	_ = os.Remove(fake.prefPath)
	if err := os.MkdirAll(fake.prefPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.readPref(); err == nil {
		t.Fatal("an unreadable preference was treated as a choice")
	}
	fake.prefPath = ""
	if got, err := f.readPref(); err != nil || !got.OpenAtLogin {
		t.Fatalf("without a configuration folder: %v %v, want the default on", got.OpenAtLogin, err)
	}
}

func ptr[T any](v T) *T { return &v }

func TestTrayFeedStartedAtLoginQuitsWhenOpenAtLoginIsOff(t *testing.T) {
	f, fake, out := newTestFeed(t, true)
	if err := os.MkdirAll(filepath.Dir(fake.prefPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fake.prefPath, []byte(`{"open_at_login":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.run(strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	if messages := out.messages(t); len(messages) != 1 || !messages[0].Quit || messages[0].Menu != nil {
		t.Fatalf("messages %+v, want exactly {quit}", messages)
	}
	if len(fake.requests) != 0 || fake.snapshotRun != 0 {
		t.Fatalf("a feed that quits at once still read paperboatd (%d requests) or the daemon (%d)", len(fake.requests), fake.snapshotRun)
	}
}

func TestTrayFeedDoesNotQuitWhenOpenAtLoginIsOnOrItWasStartedByHand(t *testing.T) {
	for name, test := range map[string]struct {
		login bool
		pref  string
	}{
		"started at login, preference on":      {true, `{"open_at_login":true}`},
		"started at login, no preference file": {true, ""},
		"started from the launcher, off":       {false, `{"open_at_login":false}`},
	} {
		t.Run(name, func(t *testing.T) {
			f, fake, out := newTestFeed(t, test.login)
			if test.pref != "" {
				if err := os.MkdirAll(filepath.Dir(fake.prefPath), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(fake.prefPath, []byte(test.pref), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			input, closeInput := io.Pipe()
			finished := make(chan error, 1)
			go func() { finished <- f.run(input) }()
			waitFor(t, "the first menu", func() bool { return out.menuCount(t) > 0 })
			_ = closeInput.Close()
			if err := <-finished; err != nil {
				t.Fatal(err)
			}
			for _, message := range out.messages(t) {
				if message.Quit {
					t.Fatal("the feed told the app to quit")
				}
			}
			select {
			case <-f.done:
			default:
				t.Fatal("the feed's done channel stays open after its input ended")
			}
		})
	}
}

func TestTrayFeedRunsTheActionTheAppAsksFor(t *testing.T) {
	f, fake, out := newTestFeed(t, false)
	input, closeInput := io.Pipe()
	finished := make(chan error, 1)
	go func() { finished <- f.run(input) }()
	waitFor(t, "the first menu", func() bool { return out.menuCount(t) > 0 })
	if _, err := io.WriteString(closeInput, `{"action":"disconnect"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the offline operation", func() bool { return fake.count(adminapi.OpOffline) == 1 })
	_ = closeInput.Close()
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func TestTrayFeedEndsWithAnErrorWhenTheAppSendsAnUnreadableLine(t *testing.T) {
	f, _, _ := newTestFeed(t, false)
	err := f.run(strings.NewReader("this is not json\n"))
	if err == nil || !strings.Contains(err.Error(), "read the menu bar app's requests") {
		t.Fatalf("run = %v", err)
	}
}

func TestTrayFeedAskedToRestartWhenPaperboatdRunsAnotherVersion(t *testing.T) {
	f, fake, out := newTestFeed(t, false)
	fake.version = "2099.1.1.0" // an update installed a new pb
	f.readLocal(t.Context())
	messages := out.messages(t)
	if len(messages) != 1 || !messages[0].Restart || messages[0].Menu != nil {
		t.Fatalf("messages %+v, want exactly {restart}", messages)
	}
	select {
	case <-f.done:
	default:
		t.Fatal("the feed keeps running after it asked the app to restart")
	}
	if fake.count(adminapi.OpUpdateState) != 0 {
		t.Fatal("the feed read more state from a daemon it knows is another version")
	}
}

func TestTrayFeedStaysWhenPaperboatdRunsTheSameOrAnUnnamedVersion(t *testing.T) {
	for _, version := range []string{buildinfo.Version, ""} {
		f, fake, out := newTestFeed(t, false)
		fake.version = version
		f.readLocal(t.Context())
		for _, message := range out.messages(t) {
			if message.Restart {
				t.Errorf("version %q: restart requested", version)
			}
		}
		if out.menuCount(t) == 0 {
			t.Errorf("version %q: no menu", version)
		}
	}
}

func TestTrayFeedShowsWhatPaperboatdIsDoing(t *testing.T) {
	for name, test := range map[string]struct {
		change func(*feedFake)
		want   string
	}{
		"not answering": {func(f *feedFake) {
			f.override = func(adminapi.Request) (bool, adminapi.Response, error) {
				return true, adminapi.Response{}, errors.New("connect: no such file")
			}
		}, "Paperboat isn't running"},
		"turned off":           {func(f *feedFake) { f.offline = true }, "Disconnected"},
		"host child not ready": {func(f *feedFake) { f.starting = true }, "Connecting…"},
		"up but no stream yet": {func(*feedFake) {}, "Connecting…"},
	} {
		t.Run(name, func(t *testing.T) {
			f, fake, out := newTestFeed(t, false)
			test.change(fake)
			f.readLocal(t.Context())
			if text := out.menuText(t); !strings.Contains(text, test.want) {
				t.Fatalf("menu lacks %q:\n%s", test.want, text)
			}
		})
	}
}

func TestTrayFeedOffersBrowserHTTPSSetupOnlyWhenTheGuardNeedsTheApproval(t *testing.T) {
	f, fake, out := readyFeed(t)
	f.readLocal(t.Context())
	if strings.Contains(out.menuText(t), "<trust>") {
		t.Fatal("trust offered without a pending approval")
	}
	fake.trustPending = true
	f.readLocal(t.Context())
	if !strings.Contains(out.menuText(t), "Set Up Browser HTTPS…  <trust>") {
		t.Fatalf("menu lacks the setup item:\n%s", out.menuText(t))
	}
}

func TestTrayFeedSendsAMenuOnlyWhenItChanged(t *testing.T) {
	f, _, out := readyFeed(t)
	before := out.menuCount(t)
	f.update(func(*tray.State) {})
	f.update(func(s *tray.State) { s.Inbox = 0 })
	if out.menuCount(t) != before {
		t.Fatalf("an unchanged menu was sent again (%d menus, was %d)", out.menuCount(t), before)
	}
	f.update(func(s *tray.State) { s.Inbox = 2 })
	if out.menuCount(t) != before+1 || !strings.Contains(out.menuText(t), "Inbox: 2 waiting") {
		t.Fatalf("a changed menu was not sent:\n%s", out.menuText(t))
	}
}

func TestTrayFeedNotifiesWhenTheInboxGrowsAndNeverOnTheFirstRead(t *testing.T) {
	f, _, out := readyFeed(t)
	f.setAccount(nil, "personal")
	steps := []struct {
		inbox int
		want  string // the notification body this snapshot sends, "" for none
	}{
		{3, ""}, // first read: files already waiting are not news
		{3, ""},
		{5, "5 requests wait in your Paperboat Inbox."},
		{4, ""}, // some were taken
		{5, "5 requests wait in your Paperboat Inbox."},
		{0, ""},
		{1, "1 request waits in your Paperboat Inbox."},
	}
	for i, step := range steps {
		before := len(out.notifications(t))
		f.observeSnapshot(accountSnapshot(step.inbox, map[string]string{}))
		notes := out.notifications(t)
		switch {
		case step.want == "" && len(notes) != before:
			t.Fatalf("step %d (inbox %d): unexpected notification %+v", i, step.inbox, notes[before:])
		case step.want != "" && (len(notes) != before+1 || notes[before].Title != "Files sent to you" || notes[before].Body != step.want || notes[before].Action != tray.ActionInbox):
			t.Fatalf("step %d (inbox %d): notifications %+v, want %q", i, step.inbox, notes[before:], step.want)
		}
	}
	if !strings.Contains(out.menuText(t), "Inbox: 1 waiting  <inbox>") {
		t.Fatalf("menu:\n%s", out.menuText(t))
	}
}

// The mark comes when the company sign-in runs out: the daemon has nothing new to say then.
func TestTrayFeedMarksATeamWhenItsCompanySignInRunsOut(t *testing.T) {
	f, _, out := readyFeed(t)
	now := f.deps.now()
	f.deps.now = func() time.Time { return now }
	until := now.Add(time.Hour)
	snapshot := accountSnapshot(0, map[string]string{})
	snapshot.Account.Workspaces[1].SignedInUntil = &until
	f.observeSnapshot(snapshot)
	const mark = "Team One (needs company sign-in)"
	if text := out.menuText(t); !strings.Contains(text, "Team One") || strings.Contains(text, mark) {
		t.Fatalf("before it runs out:\n%s", text)
	}
	now = until.Add(time.Minute)
	f.readLocal(t.Context())
	if text := out.menuText(t); !strings.Contains(text, mark) {
		t.Fatalf("after it ran out:\n%s", text)
	}
}

// Until the daemon has read the account (just signed in, or its first refresh), the menu says it is loading the
// machines; the account it then publishes fills the menu.
func TestTrayFeedShowsLoadingUntilTheDaemonHasTheAccount(t *testing.T) {
	f, _, out := readyFeed(t)
	f.setAccount(nil, "personal")
	f.observeSnapshot(localapi.Snapshot{DaemonState: "ready"})
	if text := out.menuText(t); strings.Contains(text, "Workspace:") || strings.Contains(text, "dev@example.test") {
		t.Fatalf("menu without the daemon's account:\n%s", text)
	}
	f.observeSnapshot(accountSnapshot(2, map[string]string{}))
	if text := out.menuText(t); !strings.Contains(text, "Workspace: Personal") || !strings.Contains(text, "Inbox: 2 waiting") {
		t.Fatalf("menu with the daemon's account:\n%s", text)
	}
}

// The menu bar app talks only to this computer: the feed's code holds no server client and builds none. The
// account, workspaces, machines and Inbox come from the daemon's snapshot; sign-in and switching run pb.
func TestTrayFeedHasNoServerClient(t *testing.T) {
	files, err := filepath.Glob("tray_feed*.go")
	if err != nil || len(files) < 2 {
		t.Fatalf("feed sources %v (%v)", files, err)
	}
	forbiddenImports := []string{"net/http", "github.com/pinksaucepasta/paperboat/cli/internal/api", "github.com/pinksaucepasta/paperboat/cli/internal/auth", "github.com/pinksaucepasta/paperboat/shared/client/api"}
	// pb's own helpers that make a server client or call the server.
	forbiddenCalls := []string{"backendClient", "e2eeWorkspaceIdentity", "pendingInboxCount", "serverWorkspaceStatusMachines", "installPreflightServer"}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range parsed.Imports {
			if path := strings.Trim(spec.Path.Value, `"`); slices.Contains(forbiddenImports, path) {
				t.Errorf("%s imports %s", file, path)
			}
		}
		ast.Inspect(parsed, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok && slices.Contains(forbiddenCalls, ident.Name) {
				t.Errorf("%s uses %s", file, ident.Name)
			}
			return true
		})
	}
	if field, ok := reflect.TypeFor[trayFeedDeps]().FieldByName("server"); ok {
		t.Errorf("the feed's dependencies still hold a server read: %v", field.Type)
	}
}

func TestTrayFeedNotifiesOnceForEachFinishedUpdate(t *testing.T) {
	f, fake, out := newTestFeed(t, false)
	steps := []struct {
		state string
		want  *tray.Notification // nil: no notification
	}{
		{`{"version":"2026.12.17.0","last":{"result":"updated","to":"2026.12.17.0"}}`, nil}, // seen at start: not news
		{`{"version":"2026.12.17.0","last":{"result":"updated","to":"2026.12.17.0"}}`, nil},
		{`{"version":"2026.12.18.0","last":{"result":"updated","to":"2026.12.18.0"}}`, &tray.Notification{Title: "Paperboat updated", Body: "Paperboat is now on 2026.12.18.0."}},
		{`{"version":"2026.12.18.0","last":{"result":"updated","to":"2026.12.18.0"}}`, nil},
		{`{"version":"2026.12.18.0","last":{"result":"rolled_back","to":"2026.12.19.0"}}`, &tray.Notification{Title: "Paperboat update failed", Body: "The update to 2026.12.19.0 didn't work, so Paperboat kept 2026.12.18.0.", Action: tray.ActionReport}},
		{`{"version":"2026.12.18.0","last":{"result":"rolled_back","to":"2026.12.19.0"}}`, nil},
		{`{"version":"2026.12.18.0","last":{"result":"failed","to":"2026.12.20.0"}}`, &tray.Notification{Title: "Paperboat update failed", Body: "The update to 2026.12.20.0 didn't work, so Paperboat kept 2026.12.18.0.", Action: tray.ActionReport}},
		{`{"version":"2026.12.18.0"}`, nil}, // no outcome at all
	}
	for i, step := range steps {
		fake.updateState = step.state
		before := len(out.notifications(t))
		f.readLocal(t.Context())
		notes := out.notifications(t)
		switch {
		case step.want == nil && len(notes) != before:
			t.Fatalf("step %d: unexpected notification %+v", i, notes[before:])
		case step.want != nil && (len(notes) != before+1 || notes[before] != *step.want):
			t.Fatalf("step %d: notifications %+v, want %+v", i, notes[before:], *step.want)
		}
	}
}

func TestTrayFeedNotifiesOnceWhenTheSignInIsLost(t *testing.T) {
	f, _, out := newTestFeed(t, false)
	ready := localapi.Snapshot{DaemonState: "ready"}
	lost := localapi.Snapshot{DaemonState: "awaiting_enrollment"}
	f.observeSnapshot(lost) // starting out signed out is not news
	if len(out.notifications(t)) != 0 {
		t.Fatalf("notified for a feed that never was signed in: %+v", out.notifications(t))
	}
	f.observeSnapshot(ready)
	f.observeSnapshot(ready)
	if len(out.notifications(t)) != 0 {
		t.Fatalf("notified while signed in: %+v", out.notifications(t))
	}
	f.observeSnapshot(lost)
	f.observeSnapshot(lost)
	if note := oneNotification(t, out); note.Title != "Paperboat signed out" || note.Action != tray.ActionSignIn {
		t.Fatalf("notification %+v", note)
	}
	if text := out.menuText(t); !strings.Contains(text, "Sign In…  <sign-in>") {
		t.Fatalf("menu after the loss:\n%s", text)
	}
	f.observeSnapshot(ready)
	f.observeSnapshot(lost) // a second loss after signing in again is news again
	if notes := out.notifications(t); len(notes) != 2 {
		t.Fatalf("notifications %+v, want one per loss", notes)
	}
}

func TestTrayFeedWatchLoopShowsTheSnapshotAndReopensABrokenStream(t *testing.T) {
	f, fake, out := newTestFeed(t, false)
	f.setAccount(nil, "personal")
	stream := 0
	fake.snapshots = func(ctx context.Context) (<-chan localapi.Snapshot, <-chan error) {
		stream++
		snapshots, failures := make(chan localapi.Snapshot, 1), make(chan error, 1)
		if stream == 1 {
			snapshots <- accountSnapshot(0, map[string]string{"m1": "Build-Box"}, localapi.MachineStatus{ID: "m1", Alias: "local-name", RuntimeState: "ready"}, localapi.MachineStatus{ID: "other", Alias: "Other"})
			close(snapshots)
			failures <- errors.New("daemon restarted")
		} else {
			go func() { <-ctx.Done(); close(snapshots) }() // a healthy stream that stays quiet until the feed ends
		}
		close(failures)
		return snapshots, failures
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go f.watchLoop(ctx)
	waitFor(t, "the machine of the workspace in the menu", func() bool { return strings.Contains(out.menuText(t), "Build-Box") })
	if text := out.menuText(t); strings.Contains(text, "local-name") || strings.Contains(text, "Other") {
		t.Fatalf("the menu shows a machine of another workspace or under the local name:\n%s", text)
	}
	// The stream broke: it is opened again after a backoff.
	waitFor(t, "the broken stream to be reopened", func() bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.snapshotRun >= 2
	})
}

func TestWorkspaceTrayMachinesKeepsTheServersMachinesUnderTheServersNames(t *testing.T) {
	machines := []localapi.MachineStatus{{ID: "a", Alias: "local-a"}, {ID: "b", Alias: "local-b"}, {ID: "c", Alias: "local-c"}}
	got := workspaceTrayMachines(machines, map[string]string{"c": "Gamma", "a": "Alpha"})
	if len(got) != 2 || got[0].ID != "a" || got[0].Alias != "Alpha" || got[1].ID != "c" || got[1].Alias != "Gamma" {
		t.Fatalf("got %+v, want a as Alpha then c as Gamma (b is another workspace's)", got)
	}
	if machines[0].Alias != "local-a" {
		t.Fatal("the snapshot's own machine entries were renamed")
	}
	if got := workspaceTrayMachines(machines, nil); len(got) != 0 {
		t.Fatalf("with no server list every machine is hidden, got %+v", got)
	}
}

// Exit Node runs the real pb exit use and off, and the menu reads the file they write: one selection, one code path.
func TestTrayFeedExitNodeUsesAndLeavesThroughPbExit(t *testing.T) {
	server, serverURL := newExitFake(t)
	server.set(true, true, true)
	state := t.TempDir()
	ctx := withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.localProxy = func(context.Context) (string, string) { return "paperboat", "" }
		d.daemonPaths = func() (localapi.Paths, error) { return localapi.Paths{StateRoot: state}, nil }
	})
	f, fake, out := readyFeed(t)
	fake.exitNode = trayExitNode
	fake.pbFn = func(args []string) ([]byte, error) {
		if code, _, stderr := runExitCLI(t, serverURL, state, args...); code != 0 {
			return nil, errors.New(lastLine(stderr))
		}
		return nil, nil
	}
	snapshot := accountSnapshot(0, map[string]string{})
	nodes := func(online bool) localapi.Snapshot {
		account := *snapshot.Account
		account.ExitNodes = []localapi.ExitNode{{ID: "mch_exit1", Name: "exit-box", Online: online, Workspaces: []string{"personal"}}}
		next := snapshot
		next.Account = &account
		return next
	}
	see := func(step string, want ...string) {
		t.Helper()
		f.readLocal(ctx)
		for _, text := range want {
			if menu := out.menuText(t); !strings.Contains(menu, text) {
				t.Fatalf("%s: menu lacks %q:\n%s", step, text, menu)
			}
		}
	}
	f.observeSnapshot(nodes(true))
	see("nothing chosen", "[icon connected]", "Exit Node: None", "[x] None  <exit-node:>", "[ ] exit-box  <exit-node:mch_exit1>")
	f.do(ctx, tray.ActionExitNode+":mch_exit1")
	if runs := fake.pbRuns(); len(runs) != 1 || !slices.Equal(runs[0], []string{"exit", "use", "--workspace", "personal", "--", "mch_exit1"}) {
		t.Fatalf("pb runs %v, want exit use with --workspace personal and --", runs)
	}
	see("chosen", "[icon exit] Paperboat: Connected, exit node exit-box", "[ ] None", "[x] exit-box")
	f.observeSnapshot(nodes(false))
	see("its machine went offline", "[icon exit-blocked]", "Web browsing is blocked: exit node exit-box is offline", "[x] exit-box (offline)  (disabled)")
	lost := 0
	told := func(step string, want int) {
		t.Helper()
		lost += want
		notes := out.notifications(t)
		if len(notes) != lost || want == 1 && (notes[lost-1].Title != "Exit node unavailable" || !strings.HasPrefix(notes[lost-1].Body, "Web browsing is blocked: ")) {
			t.Fatalf("%s: notifications %+v, want %d", step, notes, lost)
		}
	}
	told("went offline", 1)
	f.observeSnapshot(nodes(false))
	f.observeSnapshot(localapi.Snapshot{DaemonState: "ready"}) // the daemon restarted and has not read the account
	f.observeSnapshot(nodes(false))
	f.readLocal(ctx)
	told("still offline", 0)
	f.observeSnapshot(nodes(true))
	told("back", 0)
	f.observeSnapshot(snapshot)
	told("no longer offered", 1)
	f.observeSnapshot(nodes(false))
	told("offered again, but offline", 0)
	f.do(ctx, tray.ActionExitNode+":")
	if runs := fake.pbRuns(); len(runs) != 2 || !slices.Equal(runs[1], []string{"exit", "off"}) {
		t.Fatalf("pb runs %v, want exit off", runs)
	}
	see("None", "[icon connected]", "[x] None  <exit-node:>")
	if _, selected, err := exitnode.Load(exitnode.Path(state)); selected || err != nil {
		t.Fatalf("still selected: %v %v", selected, err)
	}

	server.set(false, true, true) // withdrawn since the menu was drawn: pb's refusal is shown, nothing is saved
	f.do(ctx, tray.ActionExitNode+":mch_exit1")
	if notes := out.notifications(t); len(notes) != lost+1 {
		t.Fatalf("notifications %+v", notes)
	} else if note := notes[lost]; note.Title != "Couldn't change the exit node" || !strings.Contains(note.Body, "not an exit node you may use") {
		t.Fatalf("notification %+v", note)
	}
	see("refused", "[icon connected]")

	if err := os.WriteFile(exitnode.Path(state), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	see("a choice nobody can read is not None", "[icon exit-blocked]", "the exit node choice can't be read")
}

func TestTrayFeedExitNodePassesActiveWorkspace(t *testing.T) {
	f, fake, out := readyFeed(t)
	f.do(t.Context(), tray.ActionExitNode+":mch_exit1")
	if len(fake.pbRuns()) != 0 {
		t.Fatalf("pb ran without an active workspace: %v", fake.pbRuns())
	}
	if note := oneNotification(t, out); note.Title != "Couldn't change the exit node" || !strings.Contains(note.Body, "active workspace") {
		t.Fatalf("notification %+v", note)
	}
	f.setState(func(s *tray.State) {
		s.Workspace = []tray.Workspace{{ID: "personal", Name: "Personal"}, {ID: "team-1", Name: "Team One", Active: true}}
	})
	f.do(t.Context(), tray.ActionExitNode+":mch_exit1")
	if runs := fake.pbRuns(); len(runs) != 1 || !slices.Equal(runs[0], []string{"exit", "use", "--workspace", "team-1", "--", "mch_exit1"}) {
		t.Fatalf("pb runs %v, want exit use with the menu's active workspace", runs)
	}
}

// An exit node found offline when the app starts, or one whose traffic this computer's browsers do not use, is no news.
func TestTrayFeedExitNodeOfflineFromTheStartIsNoNews(t *testing.T) {
	for _, browser := range []string{"paperboat", "other"} {
		f, fake, out := readyFeed(t)
		fake.exitNode = func(context.Context) tray.Exit {
			return tray.Exit{Selection: exitnode.Selection{MachineID: "mch_exit1", Alias: "exit-box", Workspace: "personal"}, Selected: true, Browser: browser}
		}
		snapshot := accountSnapshot(0, map[string]string{})
		node := localapi.ExitNode{ID: "mch_exit1", Name: "exit-box", Online: browser != "paperboat", Workspaces: []string{"personal"}}
		snapshot.Account.ExitNodes = []localapi.ExitNode{node}
		f.observeSnapshot(snapshot)
		f.readLocal(t.Context())
		account := *snapshot.Account
		account.ExitNodes = []localapi.ExitNode{{ID: node.ID, Name: node.Name, Workspaces: node.Workspaces}}
		snapshot.Account = &account
		f.observeSnapshot(snapshot)
		if notes := out.notifications(t); len(notes) != 0 {
			t.Errorf("%s: notifications %+v", browser, notes)
		}
	}
}

func TestTrayFeedActionsAreSingleFlight(t *testing.T) {
	f, fake, _ := readyFeed(t)
	started, release := make(chan struct{}, 2), make(chan struct{})
	fake.pbFn = func([]string) ([]byte, error) {
		started <- struct{}{}
		<-release
		return nil, nil
	}
	first := make(chan struct{})
	go func() { f.do(t.Context(), tray.ActionSignOut); close(first) }()
	<-started
	f.do(t.Context(), tray.ActionSignOut) // a second click while the first runs returns at once and does nothing
	f.click(t.Context(), tray.ActionDisconnect)
	if runs, ops := fake.pbRuns(), fake.ops(); len(runs) != 1 || !slices.Equal(ops, []adminapi.Op{adminapi.OpOffline}) {
		t.Fatalf("while the first sign-out runs: pb runs %v, operations %v (the repeated click must not start another; another action may run)", runs, ops)
	}
	close(release)
	<-first
	f.do(t.Context(), tray.ActionSignOut) // finished: a new click runs again
	if runs := fake.pbRuns(); len(runs) != 2 {
		t.Fatalf("sign-out ran %d times, want 2 (the first, and one after it finished)", len(runs))
	}
}

// switchRow is the connection row of the last menu the feed sent: its status and whether the switch is on.
func (s *syncBuffer) switchRow(t *testing.T) string {
	t.Helper()
	text := s.menuText(t)
	line := strings.Split(text, "\n")[1]
	line, _, _ = strings.Cut(line, "  <")
	return line
}

const (
	rowConnected     = "[switch on] Paperboat  (Connected)"
	rowConnecting    = "[switch on] Paperboat  (Connecting…)"
	rowDisconnecting = "[switch off] Paperboat  (Disconnecting…)"
	rowDisconnected  = "[switch off] Paperboat  (Disconnected)"
)

// paperboatdSwitch makes the fake paperboatd follow the switch operations, as the real one does.
func (f *feedFake) paperboatdSwitch(before func(adminapi.Op)) {
	f.override = func(request adminapi.Request) (bool, adminapi.Response, error) {
		if request.Op == adminapi.OpOnline || request.Op == adminapi.OpOffline {
			before(request.Op)
			f.mu.Lock()
			f.offline = request.Op == adminapi.OpOffline
			f.mu.Unlock()
		}
		return false, adminapi.Response{}, nil
	}
}

// The line follows the switch from the click to the state it asked for, and nothing older moves it back on the way.
func TestTrayFeedSwitchAndLineMoveTogether(t *testing.T) {
	f, fake, out := readyFeed(t)
	expect := func(step, want string) {
		t.Helper()
		if got := out.switchRow(t); got != want {
			t.Fatalf("%s: %s, want %s", step, got, want)
		}
	}
	expect("at first", rowConnected)
	fake.paperboatdSwitch(func(op adminapi.Op) {
		if op == adminapi.OpOffline {
			expect("while it stops", rowDisconnecting)
			f.readLocal(t.Context()) // still online
			f.observeSnapshot(localapi.Snapshot{DaemonState: "ready"})
			expect("after the old state was read again", rowDisconnecting)
			return
		}
		expect("while it starts", rowConnecting)
	})
	f.click(t.Context(), tray.ActionDisconnect)
	expect("stopped", rowDisconnected)
	f.observeSnapshot(localapi.Snapshot{DaemonState: "ready"}) // sent before the daemon stopped
	expect("after a late snapshot", rowDisconnected)
	f.setState(func(s *tray.State) { s.Snapshot = localapi.Snapshot{} }) // its stream ended
	f.click(t.Context(), tray.ActionConnect)
	expect("started, the daemon not there yet", rowConnecting)
	f.observeSnapshot(localapi.Snapshot{DaemonState: "ready"})
	expect("the daemon answers", rowConnected)
}

// A status read that began before the click and ends after it says nothing about the connection.
func TestTrayFeedAStatusReadBeforeTheClickIsOldNews(t *testing.T) {
	f, fake, out := readyFeed(t)
	reading, answer, slow := make(chan struct{}), make(chan struct{}), true
	fake.override = func(request adminapi.Request) (bool, adminapi.Response, error) {
		fake.mu.Lock()
		first := slow && request.Op == adminapi.OpStatus
		if first {
			slow = false
		}
		if request.Op == adminapi.OpOffline {
			fake.offline = true
		}
		fake.mu.Unlock()
		if first {
			close(reading)
			<-answer
			result, _ := json.Marshal(adminapi.Status{Version: buildinfo.Version, Online: true, HostReady: true})
			return true, adminapi.Response{OK: true, Result: result}, nil
		}
		return false, adminapi.Response{}, nil
	}
	read := make(chan struct{})
	go func() { f.readLocal(t.Context()); close(read) }()
	<-reading
	f.click(t.Context(), tray.ActionDisconnect)
	close(answer)
	<-read
	if got := out.switchRow(t); got != rowDisconnected {
		t.Fatalf("%s, want %s", got, rowDisconnected)
	}
}

// Clicks made while a change runs end in the last one, never in two changes at once.
func TestTrayFeedQuickClicksEndInTheLastOne(t *testing.T) {
	f, fake, out := readyFeed(t)
	started, release := make(chan struct{}, 4), make(chan struct{})
	fake.paperboatdSwitch(func(adminapi.Op) { started <- struct{}{}; <-release })
	var runs sync.WaitGroup
	for click, on := range []bool{false, true, false, true, false} {
		f.wantSwitch(on, click+1)
		runs.Go(func() { f.do(t.Context(), tray.SwitchAction(on)) })
		if click == 0 {
			<-started
		}
	}
	if got := out.switchRow(t); got != rowDisconnecting {
		t.Fatalf("while the first change runs: %s", got)
	}
	close(release)
	runs.Wait()
	if got, ops := out.switchRow(t), fake.ops(); got != rowDisconnected || len(ops) != 2 || ops[1] != adminapi.OpOffline {
		t.Fatalf("%s after %v, want %s after the first and the last change", got, ops, rowDisconnected)
	}
	messages := out.messages(t)
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Menu != nil {
			if messages[i].Menu.Click != 5 {
				t.Fatalf("the last menu knows of click %d, want 5", messages[i].Menu.Click)
			}
			return
		}
	}
}

// A failed click puts the switch back and says why.
func TestTrayFeedAFailedSwitchGoesBackAndSaysWhy(t *testing.T) {
	f, fake, out := readyFeed(t)
	fake.override = func(request adminapi.Request) (bool, adminapi.Response, error) {
		return request.Op == adminapi.OpOffline, adminapi.Response{}, errors.New("paperboatd said no")
	}
	f.runSwitch(t.Context()) // nothing clicked: nothing to do
	f.wantSwitch(false, 1)
	f.runSwitch(t.Context())
	if text := out.menuText(t); !strings.Contains(text, "[switch on] Paperboat  (Couldn't disconnect)  <disconnect>\npaperboatd said no  (disabled)\n") {
		t.Fatalf("menu after the failure:\n%s", text)
	}
	f.readLocal(t.Context())
	if text := out.menuText(t); !strings.Contains(text, "paperboatd said no") {
		t.Fatalf("the reason was gone at the next read:\n%s", text)
	}
}

// Workspaces share one action ID (workspace:<id>): a switch under way ignores another click on any workspace.
func TestTrayFeedWorkspaceSwitchesDoNotOverlap(t *testing.T) {
	f, fake, _ := readyFeed(t)
	started, release := make(chan struct{}), make(chan struct{})
	fake.pbFn = func(args []string) ([]byte, error) {
		if args[len(args)-1] == "team-1" {
			close(started)
			<-release
		}
		return nil, nil
	}
	first := make(chan struct{})
	go func() { f.do(t.Context(), tray.ActionWorkspace+":team-1"); close(first) }()
	<-started
	f.do(t.Context(), tray.ActionWorkspace+":team-2")
	close(release)
	<-first
	if runs := fake.pbRuns(); len(runs) != 1 || runs[0][len(runs[0])-1] != "team-1" {
		t.Fatalf("pb runs %v, want only the first switch", runs)
	}
}

func TestTrayFeedAFailedActionLeavesItRunnableAgain(t *testing.T) {
	f, fake, out := readyFeed(t)
	fail := true
	fake.pbFn = func([]string) ([]byte, error) {
		if fail {
			return nil, errors.New("offline")
		}
		return nil, nil
	}
	f.do(t.Context(), tray.ActionSignOut)
	fail = false
	f.do(t.Context(), tray.ActionSignOut)
	if len(fake.pbRuns()) != 2 || len(out.notifications(t)) != 1 {
		t.Fatalf("pb runs %v, notifications %+v: the second click after a failure must run", fake.pbRuns(), out.notifications(t))
	}
}

func TestSameLoginUser(t *testing.T) {
	current, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	name := current.Username
	if i := strings.LastIndexAny(name, `\/`); i >= 0 {
		name = name[i+1:]
	}
	for input, want := range map[string]bool{
		"":                              true, // install.json without a name: paperboatd decides
		current.Username:                true,
		`DOMAIN\` + name:                true, // Windows names carry a domain
		strings.ToUpper(name):           true,
		name + "-someone-else":          false,
		`DOMAIN\` + name + "-different": false,
	} {
		if got := sameLoginUser(input); got != want {
			t.Errorf("sameLoginUser(%q) = %v, want %v", input, got, want)
		}
	}
}

func TestThisTrayMachineFollowsARename(t *testing.T) {
	host, err := os.Hostname()
	if err != nil || host == "" {
		t.Skip("no host name")
	}
	short := strings.SplitN(host, ".", 2)[0]
	// Another machine carries this host name: only the ID tells which one this is.
	machines := []localapi.MachineStatus{{ID: "other", Alias: short}, {ID: "own", Alias: "renamed"}}
	workspace := &localapi.WorkspaceStatus{Machines: map[string]string{"own": "team-name"}}
	for _, tc := range []struct {
		ownID     string
		workspace *localapi.WorkspaceStatus
		want      string
	}{
		{"own", workspace, "team-name"},
		{"own", &localapi.WorkspaceStatus{}, "renamed"},
		{"own", nil, "renamed"},
		{"gone", workspace, short},
		{"", workspace, short},
	} {
		if got := thisTrayMachine(tc.ownID, machines, tc.workspace); got != tc.want {
			t.Errorf("thisTrayMachine(%q, %+v) = %q, want %q", tc.ownID, tc.workspace, got, tc.want)
		}
	}
}

func TestTrayPrefPathIsInTheAccountsConfigurationFolder(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	}
	path, err := trayPrefPath()
	if err != nil {
		t.Skip(err)
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Skip(err)
	}
	name := "Paperboat"
	if runtime.GOOS == "linux" {
		name = "paperboat"
	}
	if want := filepath.Join(dir, name, "menu.json"); path != want {
		t.Fatalf("trayPrefPath = %q, want %q", path, want)
	}
}

func TestTrayConsoleLinkIsEmptyBeforeTheDaemonNamedIt(t *testing.T) {
	f, _, _ := newTestFeed(t, false)
	if got := f.consoleLink("/machines", nil); got != "" {
		t.Fatalf("link %q before the daemon named the console", got)
	}
	f.setAccount(&localapi.AccountStatus{ConsoleURL: testConsole}, "personal")
	if got := f.consoleLink("/x", map[string][]string{"a": {"b c"}}); got != testConsole+"/x?a=b+c" {
		t.Fatalf("link %q", got)
	}
}

// trayFeedHelperMain is the `pb login --json` child of the sign-in tests. The tests re-exec the test binary with
// PB_TRAY_FEED_HELPER set to a mode; TestMain runs this before any test and exits with its status, so the child speaks the
// protocol of that mode and runs nothing else.
func trayFeedHelperMain(mode string) int {
	approval := `{"state":"waiting","approval_url":"` + testConsole + `/approve?user_code=ABCD-EFGH"}`
	switch mode {
	case "login-ok":
		fmt.Println(approval)
		fmt.Println("this line is not JSON and is skipped")
		fmt.Println(`{"state":"approved","signed_in":true,"account":{"email":"dev@example.test","display_name":"Dev"}}`)
	case "login-denied":
		fmt.Println(approval)
		fmt.Fprintln(os.Stderr, "warning: something unrelated\nsign-in was denied")
		return 1
	case "login-hang":
		fmt.Println(approval)
		time.Sleep(time.Minute) // ended by the test's feed
	}
	return 0
}
