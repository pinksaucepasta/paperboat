package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/tray"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// Bounds of the menu's longer actions: an update as `pb update` allows, a sign-in as long as the server's
// device grant (30 min by default) and a bug report's upload.
const (
	trayUpdateTimeout = 17*time.Minute + 30*time.Second
	traySignInTimeout = 35 * time.Minute
	trayReportTimeout = 5 * time.Minute
	trayActionTimeout = 2 * time.Minute
)

// do runs one menu item. An action already running ignores repeated clicks.
func (f *trayFeed) do(ctx context.Context, action string) {
	id, target, _ := strings.Cut(action, ":")
	if id == tray.ActionConnect || id == tray.ActionDisconnect {
		f.runSwitch(ctx)
		return
	}
	f.mu.Lock()
	if f.busy[id] {
		f.mu.Unlock()
		return
	}
	f.busy[id] = true
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.busy, id)
		f.mu.Unlock()
	}()
	if err := f.act(ctx, id, target); err != nil {
		f.notify(trayFailureTitle(id), err.Error(), "")
	}
}

// wantSwitch records a click on the connection switch; the menu shows it until runSwitch reached it or failed.
func (f *trayFeed) wantSwitch(on bool, click int) {
	f.update(func(s *tray.State) {
		f.switched++
		s.Switch = tray.Switch{Pending: true, On: on, Click: click}
	})
}

// runSwitch brings the connection to the last click, one change at a time: clicks made meanwhile end in the last one.
func (f *trayFeed) runSwitch(ctx context.Context) {
	f.switchMu.Lock()
	defer f.switchMu.Unlock()
	f.mu.Lock()
	want, turn := f.state.Switch, f.switched
	f.mu.Unlock()
	if !want.Pending {
		return // an earlier run already took the last click
	}
	op := adminapi.OpOnline
	if !want.On {
		op = adminapi.OpOffline
	}
	err := f.admin(ctx, adminapi.Request{Op: op}, trayActionTimeout)
	last := false
	f.update(func(s *tray.State) {
		if last = turn == f.switched; !last {
			return // clicked again: that click's run follows
		}
		f.switched++
		switch {
		case err != nil:
			s.Switch.Pending, s.Switch.Error, f.switchFailed = false, err.Error(), f.deps.now()
		case want.On:
			s.Switch.Pending = false
			if s.Service != tray.ServiceReady || s.Snapshot.DaemonState == "" {
				s.Service = tray.ServiceStarting // ready once the daemon's snapshot comes
			}
		default:
			s.Switch.Pending = false
			s.Service, s.Snapshot = tray.ServiceOff, localapi.Snapshot{}
		}
	})
	switch {
	case !last:
		return
	case err != nil:
		f.notify(trayFailureTitle(tray.SwitchAction(want.On)), err.Error(), "")
	case want.On:
		select {
		case f.reopen <- struct{}{}:
		default:
		}
	}
	f.askRefresh()
}

func trayFailureTitle(id string) string {
	switch id {
	case tray.ActionConnect:
		return "Couldn't connect Paperboat"
	case tray.ActionDisconnect:
		return "Couldn't disconnect Paperboat"
	case tray.ActionUpdate:
		return "Couldn't update Paperboat"
	case tray.ActionSignIn:
		return "Couldn't sign in"
	case tray.ActionSignOut:
		return "Couldn't sign out"
	case tray.ActionWorkspace:
		return "Couldn't switch workspace"
	case tray.ActionExitNode:
		return "Couldn't change the exit node"
	case tray.ActionTrust:
		return "Browser HTTPS isn't set up"
	case tray.ActionReport:
		return "Couldn't send the problem report"
	case tray.ActionHide:
		return "Couldn't hide Paperboat from the menu bar"
	}
	return "Paperboat couldn't do that"
}

// trayCutsAgreed is how long a second click on Update counts as the answer to what the first one said.
const trayCutsAgreed = 2 * time.Minute

// askedAboutCuts answers a click on Update that would end connections with what it ends (updateCuts, as `pb update` asks);
// a second click within trayCutsAgreed goes ahead.
func (f *trayFeed) askedAboutCuts(ctx context.Context) bool {
	text := f.deps.cuts(ctx)
	f.mu.Lock()
	now := f.deps.now()
	ask := text != "" && now.Sub(f.cutsTold) >= trayCutsAgreed
	f.cutsTold = time.Time{}
	if ask {
		f.cutsTold = now
	}
	f.mu.Unlock() // notify takes it
	if ask {
		f.notify("Update now?", text+" Choose Update again to go ahead.", "")
	}
	return ask
}

func (f *trayFeed) act(ctx context.Context, id, target string) error {
	switch id {
	case tray.ActionUpdate:
		if f.askedAboutCuts(ctx) {
			return nil
		}
		f.update(func(s *tray.State) { s.Updating = true })
		defer f.update(func(s *tray.State) { s.Updating = false })
		return f.admin(ctx, adminapi.Request{Op: adminapi.OpUpdateNow}, trayUpdateTimeout)
	case tray.ActionAutoUpdate:
		f.mu.Lock()
		known := f.state.Update != nil
		enabled := known && !f.state.Update.Automatic
		f.mu.Unlock()
		if !known { // the item is only shown once the update state was read
			return errors.New("paperboatd hasn't reported its update settings yet; try again in a moment")
		}
		args, _ := json.Marshal(adminapi.UpdateSettingsArgs{Enabled: &enabled})
		return f.admin(ctx, adminapi.Request{Op: adminapi.OpUpdateSettings, Args: args}, trayActionTimeout)
	case tray.ActionSignIn:
		return f.signIn(ctx)
	case tray.ActionSignOut:
		runCtx, cancel := context.WithTimeout(ctx, trayActionTimeout)
		defer cancel()
		if _, err := f.deps.pb(runCtx, "logout", "--json"); err != nil {
			return err
		}
		f.askRefresh()
		return nil
	case tray.ActionWorkspace:
		return f.switchWorkspace(ctx, target)
	case tray.ActionExitNode:
		runCtx, cancel := context.WithTimeout(ctx, trayActionTimeout)
		defer cancel()
		args := []string{"exit", "off"}
		if target != "" {
			f.mu.Lock()
			active := slices.IndexFunc(f.state.Workspace, func(w tray.Workspace) bool { return w.Active })
			workspace := ""
			if active >= 0 {
				workspace = f.state.Workspace[active].ID
			}
			f.mu.Unlock()
			if workspace == "" {
				return errors.New("the active workspace isn't known yet; try again in a moment")
			}
			args = []string{"exit", "use", "--workspace", workspace, "--", target}
		}
		if _, err := f.deps.pb(runCtx, args...); err != nil {
			return err
		}
		f.askRefresh()
		return nil
	case tray.ActionCopyMachine:
		f.mu.Lock()
		name := f.state.ThisMachine
		f.mu.Unlock()
		return f.send(tray.Message{Copy: name})
	case tray.ActionCopySSH:
		command, err := f.sshCommand(target)
		if err != nil {
			return err
		}
		return f.send(tray.Message{Copy: command})
	case tray.ActionTerminal:
		return f.openMachineTerminal(target)
	case tray.ActionMachinePage:
		return f.openConsole("/machines/"+url.PathEscape(target), nil)
	case tray.ActionMachines:
		return f.openConsole("/machines", nil)
	case tray.ActionInbox:
		return f.openConsole("/files", nil)
	case tray.ActionAccount:
		return f.openConsole("/account", nil)
	case tray.ActionConsole:
		return f.openConsole("/", nil)
	case tray.ActionTrust:
		return f.trust(ctx)
	case tray.ActionOpenAtLogin:
		return f.toggleOpenAtLogin()
	case tray.ActionReport:
		return f.report(ctx)
	case tray.ActionCopyReport:
		return f.copyReport()
	case tray.ActionHide:
		return f.hide()
	}
	return errors.New("this menu item is unknown to this pb (" + id + ")")
}

// switchWorkspace makes target the active workspace. A team that needs company sign-in opens its page in the browser, and
// the switch follows once that is done; choosing any workspace meanwhile ends the wait.
func (f *trayFeed) switchWorkspace(ctx context.Context, target string) error {
	f.mu.Lock()
	if f.stopTeam != nil {
		f.stopTeam()
		f.stopTeam = nil
	}
	f.mu.Unlock()
	if target == "personal" {
		return f.switchTo(ctx, target)
	}
	pageCtx, cancel := context.WithTimeout(ctx, trayActionTimeout)
	defer cancel()
	page, err := f.deps.teamPage(pageCtx, target)
	if err != nil {
		return err
	}
	if page == "" {
		return f.switchTo(ctx, target)
	}
	name, account := target, ""
	signIn, stop := context.WithCancel(ctx)
	f.mu.Lock()
	f.stopTeam = stop
	if f.account != nil {
		account = firstNonEmpty(f.account.Email, f.account.DisplayName)
		for _, workspace := range f.account.Workspaces {
			if workspace.ID == target {
				name = workspace.Name
			}
		}
	}
	f.mu.Unlock()
	if f.openWeb(page) != nil {
		f.notify("Sign in to "+name, strings.TrimSpace("Open this page on any device with the Paperboat account "+account)+": "+page, "")
	}
	go func() {
		defer stop()
		if err := f.deps.teamSignedIn(signIn, target); err != nil {
			// Another choice, the app ends, or the login itself has ended: observeSnapshot says that.
			if signIn.Err() == nil && !loginEnded(err) {
				f.notify("Couldn't sign in to "+name, err.Error(), "")
			}
			return
		}
		if err := f.switchTo(signIn, target); err != nil && signIn.Err() == nil {
			f.notify(trayFailureTitle(tray.ActionWorkspace), err.Error(), "")
		}
	}()
	return nil
}

// switchTo runs one switch at a time. A click ends the wait for a sign-in before it comes here, so its choice is the last.
func (f *trayFeed) switchTo(ctx context.Context, target string) error {
	f.switching.Lock()
	defer f.switching.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	runCtx, cancel := context.WithTimeout(ctx, trayActionTimeout)
	defer cancel()
	if _, err := f.deps.pb(runCtx, "switch", "--", target); err != nil {
		return err
	}
	f.askRefresh()
	return nil
}

// admin runs one paperboatd operation as this account. A role refusal means another account installed Paperboat
// here: the menu stops offering what only that account may do.
func (f *trayFeed) admin(ctx context.Context, request adminapi.Request, timeout time.Duration) error {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err := f.deps.admin(callCtx, request)
	var role *adminapi.RoleError
	if errors.As(err, &role) {
		f.mu.Lock()
		f.refused = true
		f.mu.Unlock()
		f.update(func(s *tray.State) { s.Controls, s.Owner = false, role.LoginUser })
	}
	go f.readLocal(ctx)
	return err
}

// openWeb opens an http(s) link: links come from the server (Console URL, sign-in approval), and the OS opener
// would launch any other scheme's handler.
func (f *trayFeed) openWeb(link string) error {
	parsed, err := url.Parse(link)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return errors.New("the Paperboat server sent a link that isn't a web address; not opening it")
	}
	return f.deps.open(link)
}

func (f *trayFeed) openConsole(path string, query url.Values) error {
	link := f.consoleLink(path, query)
	if link == "" {
		return errors.New("the Paperboat server hasn't said where its Console is yet; try again in a minute")
	}
	return f.openWeb(link)
}

// openMachineTerminal runs pb connect in a terminal window; the Console's terminal is opened only where this desktop
// has no terminal program.
func (f *trayFeed) openMachineTerminal(machineID string) error {
	f.mu.Lock()
	machines, workspace := f.state.Machines, f.workspace
	f.mu.Unlock()
	for _, machine := range machines {
		if machine.ID != machineID {
			continue
		}
		err := f.deps.terminal([]string{envHookExecutable(), "connect", "--", machine.Alias})
		if !errors.Is(err, errNoTerminal) {
			return err
		}
		return f.openConsole("/terminals/new", url.Values{"machine": {machineID}, "workspace": {workspace}})
	}
	return errors.New("that machine is no longer in this workspace")
}

var errNoTerminal = errors.New("no terminal program was found")

// sshCommand is the command that reaches a machine with the managed SSH configuration (`pb ssh` before it is set up).
func (f *trayFeed) sshCommand(machineID string) (string, error) {
	f.mu.Lock()
	machines, names := f.state.Machines, f.state.Snapshot.SSHNames()
	f.mu.Unlock()
	for _, machine := range machines {
		if machine.ID != machineID {
			continue
		}
		return traySSHCommand(machine, names), nil
	}
	return "", errors.New("that machine is no longer in this workspace")
}

func traySSHCommand(machine localapi.MachineStatus, names sshnames.Endings) string {
	if names.Canonical() == "" {
		return "pb ssh " + machine.Alias
	}
	command := "ssh "
	if machine.SSHPort != 0 && machine.SSHPort != 22 {
		command += "-p " + strconv.Itoa(int(machine.SSHPort)) + " "
	}
	if machine.SSHUser != "" {
		command += machine.SSHUser + "@"
	}
	return command + strings.ToLower(names.Hosts(machine.Alias)[0])
}

// signIn runs `pb login --json`, opens the approval page it names and waits for the approval.
func (f *trayFeed) signIn(ctx context.Context) error {
	runCtx, cancel := context.WithTimeout(ctx, traySignInTimeout)
	defer cancel()
	command, err := f.deps.command(runCtx, "login", "--json")
	if err != nil {
		return err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr strings.Builder
	command.Stderr = &stderr
	if err := command.Start(); err != nil {
		return err
	}
	var account string
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		var line struct {
			State       string `json:"state"`
			ApprovalURL string `json:"approval_url"`
			SignedIn    bool   `json:"signed_in"`
			Account     struct {
				DisplayName string `json:"display_name"`
			} `json:"account"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) != nil {
			continue
		}
		if line.ApprovalURL != "" {
			if err := f.openWeb(line.ApprovalURL); err != nil {
				_ = command.Process.Kill()
				return errors.New("open the approval page: " + err.Error())
			}
		}
		if line.SignedIn {
			// Whether a new sign-in hides its email is not known yet, so the address is not said.
			account = line.Account.DisplayName
			if account == "" || strings.Contains(account, "@") {
				account = "Account"
			}
		}
	}
	if err := command.Wait(); err != nil {
		if message := strings.TrimSpace(stderr.String()); message != "" {
			return errors.New(lastLine(message))
		}
		return err
	}
	if account != "" {
		f.notify("Signed in to Paperboat", "Signed in as "+account+".", "")
	}
	f.askRefresh()
	return nil
}

// trust runs `pb trust` as an administrator (the OS asks for the password), the step that approves the machine
// guard's browser certificate.
func (f *trayFeed) trust(ctx context.Context) error {
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := f.deps.elevated(runCtx, "trust"); err != nil {
		return err
	}
	go f.readLocal(ctx)
	return nil
}

// report uploads a redacted diagnostic bundle (`pb bugreport --json`) and copies its support reference. The menu
// shows it running, then the reference or the failure, so it is seen with OS notifications switched off too.
func (f *trayFeed) report(ctx context.Context) error {
	f.update(func(s *tray.State) { s.Report = tray.Report{Sending: true} })
	f.notify("Sending a problem report", "Paperboat is collecting and uploading a redacted diagnostic bundle.", "")
	reference, next, err := f.uploadReport(ctx)
	if err != nil {
		f.update(func(s *tray.State) { s.Report = tray.Report{Error: err.Error()} })
		return err
	}
	f.update(func(s *tray.State) { s.Report = tray.Report{Reference: reference, Next: next} })
	_ = f.send(tray.Message{Copy: reference})
	f.notify("Problem report sent", "Support reference "+reference+" (copied). "+next, "")
	return nil
}

// uploadReport runs `pb bugreport --json` and returns the support reference the upload got (server_correlation_id)
// and what to do with it.
func (f *trayFeed) uploadReport(ctx context.Context) (reference, next string, err error) {
	runCtx, cancel := context.WithTimeout(ctx, trayReportTimeout)
	defer cancel()
	output, err := f.deps.pb(runCtx, "bugreport", "--json")
	var result struct {
		Uploaded  bool   `json:"uploaded"`
		Reference string `json:"server_correlation_id"`
		Next      string `json:"next"`
		Error     *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(output, &result)
	switch {
	case err != nil && result.Error != nil && result.Error.Message != "":
		return "", "", errors.New(result.Error.Message)
	case err != nil:
		return "", "", err
	case !result.Uploaded || result.Reference == "":
		return "", "", errors.New("the report was sent but no support reference came back")
	}
	return result.Reference, result.Next, nil
}

// copyReport puts the last report's support reference on the clipboard and clears its row.
func (f *trayFeed) copyReport() error {
	f.mu.Lock()
	reference := f.state.Report.Reference
	f.mu.Unlock()
	if reference == "" {
		return nil
	}
	f.update(func(s *tray.State) { s.Report = tray.Report{} })
	return f.send(tray.Message{Copy: reference})
}

// hide quits the app and keeps it away at the next login; starting the app by hand (the Paperboat app in the
// Applications folder, Start menu or launcher) brings it back.
func (f *trayFeed) hide() error {
	if err := f.writePref(func(p *trayPref) { p.Hidden = true }); err != nil {
		return err
	}
	return f.send(tray.Message{Quit: true})
}

// trayPref is the menu bar app's per-account setting. The autostart entry is installed for every account; one
// that turns Open at Login off keeps it here and the app quits when the login starts it.
type trayPref struct {
	OpenAtLogin bool `json:"open_at_login"`
	// Hidden: the user chose Hide from Menu Bar. The login start stays away until the app is started by hand.
	Hidden bool `json:"hidden,omitempty"`
}

// trayPrefPath is the setting's file in the account's own configuration folder.
func trayPrefPath() (string, error) {
	//paperboat:allow-source-policy raw-user-path owner=menubar reason=per-account-menu-preference
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	name := "Paperboat"
	if runtime.GOOS == "linux" {
		name = "paperboat"
	}
	return filepath.Join(dir, name, "menu.json"), nil
}

// readPref is the account's menu setting; a missing or damaged file is the defaults (Open at Login on).
func (f *trayFeed) readPref() (trayPref, error) {
	defaults := trayPref{OpenAtLogin: true}
	path, err := f.deps.prefPath()
	if err != nil {
		return defaults, nil // no configuration folder: the defaults
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return defaults, nil
	}
	if err != nil {
		return defaults, err
	}
	pref := defaults
	if json.Unmarshal(data, &pref) != nil {
		return defaults, nil // a damaged file is replaced at the next change
	}
	return pref, nil
}

// writePref changes the account's menu setting and writes it back.
func (f *trayFeed) writePref(change func(*trayPref)) error {
	path, err := f.deps.prefPath()
	if err != nil {
		return err
	}
	pref, err := f.readPref()
	if err != nil {
		return err
	}
	change(&pref)
	data, _ := json.Marshal(pref)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, append(data, '\n'), atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}

func (f *trayFeed) toggleOpenAtLogin() error {
	f.mu.Lock()
	next := !f.state.OpenAtLogin
	f.mu.Unlock()
	if err := f.writePref(func(p *trayPref) { p.OpenAtLogin = next }); err != nil {
		return err
	}
	f.update(func(s *tray.State) { s.OpenAtLogin = next })
	return nil
}
