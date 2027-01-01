package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/tray"
)

// trayFeedCommand is the menu bar app's data side (internal/tray/protocol.go): pb-tray runs it as its child and draws
// what it sends. Everything it shows and does goes through pb's own code: the local API, paperboatd's admin socket,
// the workspace selection of `pb switch`, and pb subcommands for sign-in, sign-out, switching and bug reports.
func trayFeedCommand() *cobra.Command {
	command := &cobra.Command{Use: "__tray-feed", Hidden: true, Args: commandArgs(cobra.NoArgs), RunE: actionTrayFeed}
	command.Flags().Bool("login", false, "")
	command.Flags().Bool("updated", false, "")
	return command
}

// trayLocalInterval is how often the feed reads paperboatd and this account's settings. The feed reads only local
// state (the daemon's snapshot stream carries it all), so the menu asks the server nothing.
const trayLocalInterval = 10 * time.Second

// trayFeedDeps are the feed's outside effects, replaced in tests.
type trayFeedDeps struct {
	admin     func(context.Context, adminapi.Request) (adminapi.Response, error)
	cuts      func(context.Context) string // what an update started now ends (updateCuts)
	open      func(string) error
	terminal  func(argv []string) error                                 // runs argv in a new terminal window of this desktop; errNoTerminal without one
	pb        func(ctx context.Context, args ...string) ([]byte, error) // runs this pb binary, stdout only
	guard     func(context.Context) (trustPending bool, err error)
	workspace func() (string, error) // the active workspace (pb switch), from this account's own settings
	snapshots func(ctx context.Context) (<-chan localapi.Snapshot, <-chan error)
	exitNode  func(context.Context) tray.Exit // this account's exit node choice (pb exit use) and system proxy setting
	prefPath  func() (string, error)
	now       func() time.Time
	command   func(ctx context.Context, args ...string) (*exec.Cmd, error) // a child of this pb binary (sign-in streams its output)
	elevated  func(ctx context.Context, args ...string) error              // this pb binary with args as administrator (the OS asks for the password)
	// teamPage is the page of the team's company sign-in, "" when none is needed; teamSignedIn waits until it is done.
	teamPage     func(ctx context.Context, team string) (string, error)
	teamSignedIn func(ctx context.Context, team string) error
}

type trayFeed struct {
	command *cobra.Command
	base    context.Context
	deps    trayFeedDeps
	login   bool

	mu         sync.Mutex
	out        io.Writer
	state      tray.State
	account    *localapi.AccountStatus // the daemon's, from the snapshot
	workspace  string                  // the active workspace
	sentMenu   string
	sentClick  int
	busy       map[string]bool
	lastUpdate string // "result to" of the last update outcome seen
	// refused is set once paperboatd refused this account an operation (adminapi.RoleError): the controls stay off
	// even when install.json names no login user to compare with.
	refused      bool
	inboxSeen    int                // -1 until the first read
	switching    sync.Mutex         // held while pb switch runs
	switchMu     sync.Mutex         // held while the connection is turned on or off
	switched     int                // counts switch clicks and finished switches: a status read before one is old news
	switchFailed time.Time          // when the last switch click failed
	reopen       chan struct{}      // the daemon was just turned on: open its snapshot stream without the long backoff
	stopTeam     context.CancelFunc // ends the wait for a team's company sign-in
	cutsTold     time.Time          // when a click on Update was answered with what the update ends
	exitUsed     string             // the exit node seen carrying this computer's web browsing; "" once its loss was told
	refresh      chan struct{}
	sendMu       sync.Mutex // serialises update()
	// updated: the app started this feed right after an update (pb-tray -updated): say so once it is confirmed.
	updated  bool
	done     chan struct{}
	doneOnce sync.Once
}

func actionTrayFeed(command *cobra.Command, _ []string) error {
	login, _ := command.Flags().GetBool("login")
	f := newTrayFeed(command, command.OutOrStdout(), defaultTrayFeedDeps(command), login)
	f.updated, _ = command.Flags().GetBool("updated")
	return f.run(command.InOrStdin())
}

func newTrayFeed(command *cobra.Command, out io.Writer, deps trayFeedDeps, login bool) *trayFeed {
	return &trayFeed{
		command: command, base: command.Context(), deps: deps, login: login, out: out,
		state: tray.State{Version: buildinfo.Version, Controls: true},
		busy:  map[string]bool{}, inboxSeen: -1, refresh: make(chan struct{}, 1), reopen: make(chan struct{}, 1), done: make(chan struct{}),
	}
}

func (f *trayFeed) run(in io.Reader) error {
	pref, err := f.readPref()
	if err != nil {
		return err
	}
	if f.login && (!pref.OpenAtLogin || pref.Hidden) {
		return f.send(tray.Message{Quit: true})
	}
	if pref.Hidden { // started by hand: the app is back in the menu bar
		if err := f.writePref(func(p *trayPref) { p.Hidden = false }); err != nil {
			return err
		}
	}
	f.mu.Lock()
	f.state.OpenAtLogin = pref.OpenAtLogin
	f.mu.Unlock()
	ctx, cancel := context.WithCancel(f.base)
	defer cancel()
	go f.watchLoop(ctx)
	go f.localLoop(ctx)
	readErr := tray.Lines(in, func(request tray.Request) error {
		if request.Action == tray.ActionConnect || request.Action == tray.ActionDisconnect {
			f.wantSwitch(request.Action == tray.ActionConnect, request.Click) // here, so clicks count in their order
		}
		go f.do(ctx, request.Action)
		return nil
	})
	f.finish()
	if readErr != nil {
		return fmt.Errorf("read the menu bar app's requests: %w", readErr)
	}
	return nil
}

func (f *trayFeed) finish() { f.doneOnce.Do(func() { close(f.done) }) }

// send writes one protocol line.
func (f *trayFeed) send(message tray.Message) error {
	line, err := json.Marshal(message)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	_, err = f.out.Write(append(line, '\n'))
	return err
}

func (f *trayFeed) notify(title, body, action string) {
	_ = f.send(tray.Message{Notify: &tray.Notification{Title: title, Body: body, Action: action}})
}

// update changes the state under the lock and sends the menu when it changed.
func (f *trayFeed) update(change func(*tray.State)) {
	// One update at a time from change to send, so a menu built from older state never overwrites a newer one.
	f.sendMu.Lock()
	defer f.sendMu.Unlock()
	f.mu.Lock()
	change(&f.state)
	state := f.state
	state.Now = f.deps.now().Truncate(time.Minute)
	exitLost := f.exitLost(state)
	f.mu.Unlock()
	if exitLost != "" {
		defer f.notify("Exit node unavailable", exitLost, "")
	}
	menu := tray.Build(state)
	text := menu.Text()
	f.mu.Lock()
	if text == f.sentMenu && menu.Click == f.sentClick {
		f.mu.Unlock()
		return
	}
	f.sentMenu, f.sentClick = text, menu.Click
	f.mu.Unlock()
	_ = f.send(tray.Message{Menu: &menu})
}

// exitLost is the notice that the exit node this computer's web browsing went through carries nothing any more: once per
// loss, and never for one found that way when the app starts or the user chooses it. f.mu is held.
func (f *trayFeed) exitLost(state tray.State) string {
	machine, lost := tray.ExitUse(state)
	switch {
	case machine == "": // none, or the daemon has not read the account: what was seen before still counts
		return ""
	case lost == "":
		f.exitUsed = machine
		return ""
	}
	news := f.exitUsed == machine
	f.exitUsed = ""
	if !news {
		return ""
	}
	return lost
}

func (f *trayFeed) askRefresh() {
	select {
	case f.refresh <- struct{}{}:
	default:
	}
}

// watchLoop follows the daemon's live snapshot; a broken stream (daemon restart, update) is reopened with backoff.
func (f *trayFeed) watchLoop(ctx context.Context) {
	wait := time.Second
	for ctx.Err() == nil {
		snapshots, failures := f.deps.snapshots(ctx)
		for snapshot := range snapshots {
			wait = time.Second
			f.observeSnapshot(snapshot)
		}
		if err := <-failures; err != nil && ctx.Err() == nil {
			f.update(func(s *tray.State) { s.Snapshot = localapi.Snapshot{} })
		}
		select {
		case <-ctx.Done():
			return
		case <-f.reopen:
			wait = time.Second
			continue
		case <-time.After(wait):
		}
		wait = min(2*wait, 30*time.Second)
	}
}

func (f *trayFeed) observeSnapshot(snapshot localapi.Snapshot) {
	signedIn := snapshot.DaemonState != "awaiting_enrollment"
	var lostSignIn bool
	f.update(func(s *tray.State) {
		lostSignIn = s.SignedIn && !signedIn && s.Snapshot.DaemonState != ""
		s.Snapshot, s.SignedIn = snapshot, signedIn
		if s.Service != tray.ServiceOff { // one sent before the daemon stopped never turns the switch on again
			s.Service = tray.ServiceReady
		}
	})
	f.mu.Lock()
	f.account = snapshot.Account
	off := f.state.Service == tray.ServiceOff
	f.mu.Unlock()
	if off { // turned on by somebody else, or an old one: paperboatd knows
		f.askRefresh()
	}
	f.showAccount()
	if lostSignIn {
		f.notify("Paperboat signed out", "Sign in again from the Paperboat menu to use this computer with Paperboat.", tray.ActionSignIn)
	}
}

// showAccount puts the daemon's account in the menu: its workspaces with the active one (this account's `pb switch`)
// checked, that workspace's machines under their names there, and its Inbox, telling the user when files arrive.
func (f *trayFeed) showAccount() {
	arrived, ownID := 0, ownMachineID()
	f.update(func(s *tray.State) {
		// f.mu is held: the account, the active workspace and the Inbox seen are read and written as one, so an older
		// view never replaces a newer one.
		var current *localapi.WorkspaceStatus
		s.Account, s.Workspace = "", nil
		if f.account != nil {
			s.Account = firstNonEmpty(f.account.Email, f.account.DisplayName)
			for i, workspace := range f.account.Workspaces {
				s.Workspace = append(s.Workspace, tray.Workspace{ID: workspace.ID, Name: workspace.Name, Kind: workspace.Kind, Active: workspace.ID == f.workspace, NeedsSignIn: workspace.NeedsSignIn, SignedInUntil: workspace.SignedInUntil})
				if workspace.ID == f.workspace {
					current = &f.account.Workspaces[i]
				}
			}
		}
		s.MachinesKnown, s.Machines, s.Inbox = current != nil, nil, 0
		if current != nil {
			s.Machines, s.Inbox = workspaceTrayMachines(s.Snapshot.Machines, current.Machines), current.Inbox
			if f.inboxSeen >= 0 && current.Inbox > f.inboxSeen {
				arrived = current.Inbox
			}
			f.inboxSeen = current.Inbox
		}
		s.ThisMachine = thisTrayMachine(ownID, s.Snapshot.Machines, current)
	})
	if arrived > 0 {
		files := "1 request waits"
		if arrived > 1 {
			files = fmt.Sprintf("%d requests wait", arrived)
		}
		f.notify("Files sent to you", files+" in your Paperboat Inbox.", tray.ActionInbox)
	}
}

// workspaceTrayMachines keeps the snapshot's machines the active workspace lists, under their names there (as
// serverWorkspaceStatusMachines does for pb status).
func workspaceTrayMachines(machines []localapi.MachineStatus, aliases map[string]string) []localapi.MachineStatus {
	var out []localapi.MachineStatus
	for _, machine := range machines {
		if alias, ok := aliases[machine.ID]; ok {
			machine.Alias = alias
			out = append(out, machine)
		}
	}
	return out
}

// localLoop reads paperboatd: whether the host runtime runs, who may control it, the update state and browser trust.
func (f *trayFeed) localLoop(ctx context.Context) {
	for {
		f.readLocal(ctx)
		select {
		case <-ctx.Done():
			return
		case <-f.refresh:
		case <-time.After(trayLocalInterval):
		}
	}
}

func (f *trayFeed) readLocal(ctx context.Context) {
	f.mu.Lock()
	switched := f.switched
	f.mu.Unlock()
	response, err := f.deps.admin(ctx, adminapi.Request{Op: adminapi.OpStatus})
	var status adminapi.Status
	if err == nil {
		err = json.Unmarshal(response.Result, &status)
	}
	if err != nil {
		f.update(func(s *tray.State) {
			if switched == f.switched {
				s.Service, s.Snapshot = tray.ServiceMissing, localapi.Snapshot{}
			}
		})
		return
	}
	if status.Version != "" && status.Version != buildinfo.Version {
		// paperboatd runs another version: an update installed a new pb and menu bar app. Both start again.
		_ = f.send(tray.Message{Restart: true})
		f.finish()
		return
	}
	var update *tray.Update
	if response, err := f.deps.admin(ctx, adminapi.Request{Op: adminapi.OpUpdateState}); err == nil {
		var value tray.Update
		if json.Unmarshal(response.Result, &value) == nil {
			update = &value
		}
	}
	trustPending, _ := f.deps.guard(ctx)
	exit := f.deps.exitNode(ctx)
	f.mu.Lock()
	controls := !f.refused && sameLoginUser(status.LoginUser)
	f.mu.Unlock()
	f.update(func(s *tray.State) {
		before := s.Service
		switch {
		case switched != f.switched: // read before the last click or its end: a newer read follows
		case !status.Online:
			s.Service = tray.ServiceOff
		case !status.HostReady:
			s.Service = tray.ServiceStarting
		case !controls:
			s.Service = tray.ServiceReady // another account reads paperboatd's status only, never the login user's daemon
		case s.Snapshot.DaemonState == "":
			// Ready once the snapshot stream answers; until then the runtime is still coming up.
			s.Service = tray.ServiceStarting
		default:
			s.Service = tray.ServiceReady
		}
		if s.Service != before || f.deps.now().Sub(f.switchFailed) > time.Minute {
			s.Switch.Error = "" // the connection moved on, or the user had time to read it
		}
		s.Controls, s.Owner, s.Update, s.TrustPending, s.Exit = controls, status.LoginUser, update, trustPending, exit
	})
	f.noticeUpdate(update)
	// The active workspace is this account's own setting (pb switch), read here with the rest of the local state.
	if active, err := f.deps.workspace(); err == nil {
		f.mu.Lock()
		changed := active != f.workspace
		if changed {
			f.workspace, f.inboxSeen = active, -1 // another workspace's Inbox: its requests are not new arrivals
		}
		f.mu.Unlock()
		if changed {
			f.showAccount()
		}
	}
}

// noticeUpdate tells the user once about each finished update (installed, or failed and undone).
func (f *trayFeed) noticeUpdate(update *tray.Update) {
	if update == nil || update.Last == nil {
		return
	}
	key := update.Last.Result + " " + update.Last.To
	f.mu.Lock()
	previous, afterUpdate := f.lastUpdate, f.updated
	f.lastUpdate, f.updated = key, false
	f.mu.Unlock()
	// The feed that saw an update finish is the old version: it restarts the app, whose new feed says it.
	if afterUpdate && update.Last.Result == "updated" && update.Last.To == update.Version {
		previous = "after an update"
	}
	if previous == "" || previous == key {
		return
	}
	switch update.Last.Result {
	case "updated":
		f.notify("Paperboat updated", "Paperboat is now on "+update.Last.To+".", "")
	case "rolled_back", "failed":
		f.notify("Paperboat update failed", "The update to "+update.Last.To+" didn't work, so Paperboat kept "+update.Version+".", tray.ActionReport)
	}
}

// sameLoginUser reports whether this process runs as the installation's login user, the account paperboatd lets
// turn Paperboat on and off and update it. Windows names carry a domain (DOMAIN\name); install.json may not.
func sameLoginUser(loginUser string) bool {
	current, err := user.Current()
	if err != nil || loginUser == "" {
		return true // paperboatd decides; a refusal turns the controls off (trayFeed.admin)
	}
	base := func(name string) string {
		if i := strings.LastIndexAny(name, `\/`); i >= 0 {
			name = name[i+1:]
		}
		return strings.ToLower(name)
	}
	return base(current.Username) == base(loginUser)
}

// thisTrayMachine is this computer's machine name, found by its machine ID because a rename leaves the host name as it
// was: its name in the active workspace, else in the snapshot, else the host name.
func thisTrayMachine(ownID string, machines []localapi.MachineStatus, workspace *localapi.WorkspaceStatus) string {
	if ownID != "" {
		if workspace != nil && workspace.Machines[ownID] != "" {
			return workspace.Machines[ownID]
		}
		for _, machine := range machines {
			if machine.ID == ownID {
				return machine.Alias
			}
		}
	}
	host, _ := os.Hostname()
	return strings.SplitN(host, ".", 2)[0]
}

func defaultTrayFeedDeps(command *cobra.Command) trayFeedDeps {
	base := command.Context()
	return trayFeedDeps{
		admin: adminapi.Call,
		cuts:  func(context.Context) string { return updateCuts(base) },
		open:  platformOpenBrowser,
		pb:    runTrayPB,

		terminal: openTerminal,
		guard: func(ctx context.Context) (bool, error) {
			status, err := installedGuardStatus(ctx)
			return err == nil && status.Ready && !status.TrustReady && status.BrowserDomain != "", err
		},
		workspace: func() (string, error) { return resolveWorkspaceInvocation(command) },
		snapshots: func(ctx context.Context) (<-chan localapi.Snapshot, <-chan error) {
			paths, err := hostDependenciesOf(base).daemonPaths()
			var client *localapi.Client
			if err == nil {
				client, err = localapi.NewClient(paths.SocketPath, 5*time.Second)
			}
			if err != nil {
				snapshots, failures := make(chan localapi.Snapshot), make(chan error, 1)
				close(snapshots)
				failures <- err
				close(failures)
				return snapshots, failures
			}
			return client.Watch(ctx, 0)
		},
		teamPage: func(ctx context.Context, team string) (string, error) {
			return companySignInPageHere(ctx, command, team)
		},
		teamSignedIn: func(ctx context.Context, team string) error {
			client, err := backendForCommand(command)
			if err != nil {
				return err
			}
			return awaitCompanySignIn(ctx, client, team)
		},
		exitNode: trayExitNode,
		prefPath: trayPrefPath,
		now:      time.Now,
		command: func(ctx context.Context, args ...string) (*exec.Cmd, error) {
			executable, err := os.Executable()
			if err != nil {
				return nil, err
			}
			return trayCommand(ctx, executable, args...), nil
		},
		elevated: func(ctx context.Context, args ...string) error {
			executable, err := os.Executable()
			if err != nil {
				return err
			}
			return trayElevated(ctx, executable, args...)
		},
	}
}

// trayExitNode reads the exit node choice pb exit use saved and, with one chosen, whether this computer's browsers use
// Paperboat's proxy. A choice that cannot be read is one nobody can use: the daemon refuses its traffic too.
func trayExitNode(ctx context.Context) tray.Exit {
	path, err := exitSelectionPath(ctx)
	if err != nil {
		return tray.Exit{}
	}
	selection, selected, err := exitnode.Load(path)
	if err != nil {
		return tray.Exit{Selected: true}
	}
	exit := tray.Exit{Selection: selection, Selected: selected}
	if selected {
		exit.Browser = onThisComputer(ctx, exitnode.Evaluate(selection, true, true, true)).Browser
	}
	return exit
}

// runTrayPB runs this pb binary with args and no input, for the commands the menu shares with the CLI.
func runTrayPB(ctx context.Context, args ...string) ([]byte, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	command := trayCommand(ctx, executable, args...)
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		if message := strings.TrimSpace(stderr.String()); message != "" {
			return output, errors.New(lastLine(message))
		}
	}
	return output, err
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// consoleLink is a page of the account's Console, or "" before the daemon named its address.
func (f *trayFeed) consoleLink(path string, query url.Values) string {
	f.mu.Lock()
	base := ""
	if f.account != nil {
		base = f.account.ConsoleURL
	}
	f.mu.Unlock()
	if base == "" {
		return ""
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return base + path
}
