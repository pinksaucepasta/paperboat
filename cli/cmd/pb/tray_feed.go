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

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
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

// How often the feed reads each source. The local ones are cheap sockets; the server ones are one request each.
const (
	trayLocalInterval  = 10 * time.Second
	trayServerInterval = time.Minute
	trayWorkspaceEvery = 5 // server rounds between workspace list reads (5 min); a switch reads it at once
)

// trayFeedDeps are the feed's outside effects, replaced in tests.
type trayFeedDeps struct {
	admin     func(context.Context, adminapi.Request) (adminapi.Response, error)
	open      func(string) error
	pb        func(ctx context.Context, args ...string) ([]byte, error) // runs this pb binary, stdout only
	guard     func(context.Context) (trustPending bool, err error)
	server    func(f *trayFeed) (trayServerState, error)
	snapshots func(ctx context.Context) (<-chan localapi.Snapshot, <-chan error)
	prefPath  func() (string, error)
	now       func() time.Time
	command   func(ctx context.Context, args ...string) (*exec.Cmd, error) // a child of this pb binary (sign-in streams its output)
	elevated  func(ctx context.Context, args ...string) error              // this pb binary with args as administrator (the OS asks for the password)
}

// trayServerState is what the feed reads from the Paperboat server for the active workspace.
type trayServerState struct {
	Account    string
	Workspaces []tray.Workspace
	Workspace  string
	// Aliases are the active workspace's machines as the server lists them (id: name); the menu shows the daemon's
	// live view of exactly those, so a team workspace and Personal follow the same path as `pb status`.
	Aliases    map[string]string
	Inbox      int
	ConsoleURL string
}

type trayFeed struct {
	command *cobra.Command
	base    context.Context
	deps    trayFeedDeps
	login   bool

	mu         sync.Mutex
	out        io.Writer
	state      tray.State
	server     trayServerState
	sentMenu   string
	busy       map[string]bool
	lastUpdate string // "result to" of the last update outcome seen
	// refused is set once paperboatd refused this account an operation (adminapi.RoleError): the controls stay off
	// even when install.json names no login user to compare with.
	refused   bool
	inboxSeen int // -1 until the first read
	refresh   chan struct{}
	sendMu    sync.Mutex // serialises update()
	// updated: the app started this feed right after an update (pb-tray -updated): say so once it is confirmed.
	updated  bool
	rounds   int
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
		busy:  map[string]bool{}, inboxSeen: -1, refresh: make(chan struct{}, 1), done: make(chan struct{}),
	}
}

func (f *trayFeed) run(in io.Reader) error {
	open, err := f.openAtLogin()
	if err != nil {
		return err
	}
	if f.login && !open {
		return f.send(tray.Message{Quit: true})
	}
	f.mu.Lock()
	f.state.OpenAtLogin = open
	f.mu.Unlock()
	ctx, cancel := context.WithCancel(f.base)
	defer cancel()
	go f.watchLoop(ctx)
	go f.localLoop(ctx)
	go f.serverLoop(ctx)
	readErr := tray.Lines(in, func(request tray.Request) error {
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
	f.mu.Unlock()
	menu := tray.Build(state)
	text := menu.Text()
	f.mu.Lock()
	if text == f.sentMenu {
		f.mu.Unlock()
		return
	}
	f.sentMenu = text
	f.mu.Unlock()
	_ = f.send(tray.Message{Menu: &menu})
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
		case <-time.After(wait):
		}
		wait = min(2*wait, 30*time.Second)
	}
}

func (f *trayFeed) observeSnapshot(snapshot localapi.Snapshot) {
	signedIn := snapshot.DaemonState != "awaiting_enrollment"
	var lostSignIn, gainedSignIn bool
	f.update(func(s *tray.State) {
		lostSignIn = s.SignedIn && !signedIn && s.Snapshot.DaemonState != ""
		gainedSignIn = !s.SignedIn && signedIn
		s.Snapshot, s.SignedIn = snapshot, signedIn
		s.Service = tray.ServiceReady
		s.Machines = workspaceTrayMachines(snapshot.Machines, f.server.Aliases)
	})
	if gainedSignIn { // signed in (here or with pb login): read the account and machines now, not at the next round
		f.askRefresh()
	}
	if lostSignIn {
		f.notify("Paperboat signed out", "Sign in again from the Paperboat menu to use this computer with Paperboat.", tray.ActionSignIn)
	}
}

// workspaceTrayMachines keeps the snapshot's machines the server lists for the active workspace, under the server's
// names (serverWorkspaceStatusMachines).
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
		case <-time.After(trayLocalInterval):
		}
	}
}

func (f *trayFeed) readLocal(ctx context.Context) {
	response, err := f.deps.admin(ctx, adminapi.Request{Op: adminapi.OpStatus})
	var status adminapi.Status
	if err == nil {
		err = json.Unmarshal(response.Result, &status)
	}
	if err != nil {
		f.update(func(s *tray.State) { s.Service = tray.ServiceMissing; s.Snapshot = localapi.Snapshot{} })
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
	f.mu.Lock()
	controls := !f.refused && sameLoginUser(status.LoginUser)
	f.mu.Unlock()
	f.update(func(s *tray.State) {
		switch {
		case !status.Online:
			s.Service = tray.ServiceOff
		case !status.HostReady:
			s.Service = tray.ServiceStarting
		case !controls:
			s.Service = tray.ServiceReady // another account reads paperboatd's status only, never the login user's daemon
		case s.Service != tray.ServiceReady || s.Snapshot.DaemonState == "":
			// Ready once the snapshot stream answers; until then the runtime is still coming up.
			s.Service = tray.ServiceStarting
		}
		s.Controls, s.Owner, s.Update, s.TrustPending = controls, status.LoginUser, update, trustPending
	})
	f.noticeUpdate(update)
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

// serverLoop reads the account, workspaces, machines and Inbox for the active workspace.
func (f *trayFeed) serverLoop(ctx context.Context) {
	for {
		f.readServer()
		select {
		case <-ctx.Done():
			return
		case <-f.refresh:
		case <-time.After(trayServerInterval):
		}
	}
}

func (f *trayFeed) readServer() {
	f.mu.Lock()
	signedIn := f.state.SignedIn
	f.mu.Unlock()
	if !signedIn {
		return
	}
	server, err := f.deps.server(f)
	if err != nil {
		// The menu keeps what it showed; the daemon's health line says when the server is unreachable.
		fmt.Fprintf(f.command.ErrOrStderr(), "Paperboat menu: reading the account from the server: %v\n", err)
		return
	}
	f.mu.Lock()
	previousInbox := f.inboxSeen
	f.inboxSeen = server.Inbox
	f.server = server
	f.mu.Unlock()
	f.update(func(s *tray.State) {
		s.Account, s.Workspace, s.Inbox, s.MachinesKnown = server.Account, server.Workspaces, server.Inbox, true
		s.Machines = workspaceTrayMachines(s.Snapshot.Machines, server.Aliases)
		s.ThisMachine = thisTrayMachine(s.Snapshot)
	})
	if previousInbox >= 0 && server.Inbox > previousInbox {
		files := "1 request waits"
		if server.Inbox > 1 {
			files = fmt.Sprintf("%d requests wait", server.Inbox)
		}
		f.notify("Files sent to you", files+" in your Paperboat Inbox.", tray.ActionInbox)
	}
}

// thisTrayMachine is this computer's machine name: its entry in the snapshot, else the host name.
func thisTrayMachine(snapshot localapi.Snapshot) string {
	host, _ := os.Hostname()
	for _, machine := range snapshot.Machines {
		if strings.EqualFold(machine.Alias, host) || strings.EqualFold(strings.SplitN(host, ".", 2)[0], machine.Alias) {
			return machine.Alias
		}
	}
	return strings.SplitN(host, ".", 2)[0]
}

// readTrayServer is the production server read: the same workspace resolution, clients and calls as pb's commands.
func readTrayServer(f *trayFeed) (trayServerState, error) {
	f.command.SetContext(f.base)
	if err := captureWorkspaceInvocation(f.command, nil); err != nil {
		return trayServerState{}, err
	}
	ctx := actionContext(f.command, nil)
	workspace, err := effectiveWorkspace(f.command)
	if err != nil {
		return trayServerState{}, err
	}
	cfg, store, profile, err := e2eeWorkspaceIdentity(ctx)
	if err != nil {
		return trayServerState{}, err
	}
	client, err := backendClient(ctx)
	if err != nil {
		return trayServerState{}, err
	}
	out := trayServerState{Account: firstNonEmpty(profile.Account.Email, profile.Account.DisplayName), Workspace: workspace}
	f.mu.Lock()
	previous, round := f.server, f.rounds
	f.rounds++
	f.mu.Unlock()
	out.ConsoleURL, out.Workspaces = previous.ConsoleURL, previous.Workspaces
	if out.ConsoleURL == "" {
		if configuration, err := client.ClientConfiguration(ctx.Context); err == nil {
			out.ConsoleURL = strings.TrimRight(configuration.ConsoleURL, "/")
		}
	}
	if round%trayWorkspaceEvery == 0 || previous.Workspace != workspace || len(out.Workspaces) == 0 {
		credential, err := (&sessionauth.Source{Store: store, Issuer: cfg.ServerURL}).WithContext(ctx.Context).Credential()
		if err != nil {
			return trayServerState{}, err
		}
		page, err := api.New(cfg.ServerURL, credential, nil).ListWorkspaces(ctx.Context)
		if err != nil {
			return trayServerState{}, err
		}
		out.Workspaces = nil
		for _, w := range page.Items {
			out.Workspaces = append(out.Workspaces, tray.Workspace{ID: w.ID, Name: w.Name, Kind: w.Kind})
		}
	}
	for i := range out.Workspaces {
		out.Workspaces[i].Active = out.Workspaces[i].ID == workspace
	}
	listed, err := client.ListUserMachines(ctx.Context)
	if err != nil {
		return trayServerState{}, err
	}
	out.Aliases = make(map[string]string, len(listed))
	for _, machine := range listed {
		out.Aliases[machine.ID] = machine.Alias
	}
	if out.Inbox, err = pendingInboxCount(ctx.Context, client); err != nil {
		out.Inbox = previous.Inbox
	}
	return out, nil
}

func defaultTrayFeedDeps(command *cobra.Command) trayFeedDeps {
	base := command.Context() // readTrayServer re-sets the command's context each round; the snapshot stream keeps this one
	return trayFeedDeps{
		admin: adminapi.Call,
		open:  platformOpenBrowser,
		pb:    runTrayPB,
		guard: func(ctx context.Context) (bool, error) {
			status, err := installedGuardStatus(ctx)
			return err == nil && status.Ready && !status.TrustReady && status.DefaultBrowserDomain != "", err
		},
		server: readTrayServer,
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

// consoleLink is a page of the account's Console, or "" before the server named its address.
func (f *trayFeed) consoleLink(path string, query url.Values) string {
	f.mu.Lock()
	base := f.server.ConsoleURL
	f.mu.Unlock()
	if base == "" {
		return ""
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return base + path
}
