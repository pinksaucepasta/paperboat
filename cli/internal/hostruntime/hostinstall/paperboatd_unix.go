//go:build linux || darwin

package hostinstall

// One-service installer for Linux and macOS (L9 contract, part P5). The installer runs as root (directly, or as the
// sudo'd `pb __runtime-service install` step) and does one simple transaction:
//
//	copy pb (/usr/lib/paperboat/pb on Linux, /Library/Application Support/Paperboat/bin/pb on macOS: root-only
//	folders; linked from /usr/local/bin/pb) -> write root/install.json -> statedir.Ensure -> write the one unit ->
//	start it -> wait until paperboatd reports the host child ready
//
// On any failure it removes or restores exactly what this install changed. Nothing it writes comes from the
// installing account's files or environment except the login user's identity (from sudo's SUDO_UID, resolved
// through the account database) and the control URL the installer was given.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/rootupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/ownerpath"
)

var (
	ErrInvalidRequest = errors.New("invalid privileged installation request")
	ErrNotPrivileged  = errors.New("privileged installation requires administrator approval")
	ErrNotInstalled   = statedir.ErrNotInstalled
)

// ServiceRequest is what the unprivileged CLI hands the root install step (JSON on stdin) and what a root CLI
// passes directly. The login user is never part of it: root takes it from sudo (SUDO_UID) or is itself the login
// user.
type ServiceRequest struct {
	Executable string               `json:"executable"`     // the verified pb to copy to the fixed path
	ControlURL string               `json:"control_url"`    // the server this machine uses (https, or http on loopback)
	Source     installsource.Source `json:"source"`         // what the caller verified: root copies only these bytes
	Path       string               `json:"path,omitempty"` // the caller's PATH, for the login user's terminals
	// ServerSelected: ControlURL is the caller's --server. Otherwise it is only the caller's configured server, and a
	// reinstall keeps the server the machine was installed with (pb pair records it nowhere else).
	ServerSelected bool `json:"server_selected,omitempty"`
	// NoMenuBar is pb install's --no-menu-bar. MenuBarSelected: pb install chose (with or without the flag); other
	// installs (pb login, pb pair) keep the recorded choice.
	NoMenuBar       bool `json:"no_menu_bar,omitempty"`
	MenuBarSelected bool `json:"menu_bar_selected,omitempty"`
}

// maxRecordedPath bounds the PATH an install records.
const maxRecordedPath = 8 << 10

// MaxServiceRequest bounds the request body read from stdin.
const MaxServiceRequest = 16 << 10

// DecodeServiceRequest reads and validates one bounded request.
func DecodeServiceRequest(r io.Reader) (ServiceRequest, error) {
	// Causes are kept typed but never formatted: a reader's or parser's text may hold the request's bytes.
	data, err := io.ReadAll(io.LimitReader(r, MaxServiceRequest+1))
	if err != nil {
		return ServiceRequest{}, hostInstallFailure("reading the installation request failed", ErrInvalidRequest, err)
	}
	if len(data) > MaxServiceRequest {
		return ServiceRequest{}, fmt.Errorf("%w: request larger than %d bytes", ErrInvalidRequest, MaxServiceRequest)
	}
	var request ServiceRequest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return ServiceRequest{}, hostInstallFailure("decoding the installation request failed", ErrInvalidRequest, err)
	}
	// Only whitespace may follow: More() reports a stray "}" or "]" as the end of input.
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return ServiceRequest{}, fmt.Errorf("%w: more than one request", ErrInvalidRequest)
	}
	return request, request.validate()
}

func (r ServiceRequest) validate() error {
	if !filepath.IsAbs(r.Executable) || filepath.Clean(r.Executable) != r.Executable || len(r.Executable) > 4096 {
		return fmt.Errorf("%w: the executable must be an absolute clean path", ErrInvalidRequest)
	}
	if err := ValidControlURL(r.ControlURL); err != nil {
		return err
	}
	if len(r.Path) > maxRecordedPath || strings.ContainsAny(r.Path, "\x00\r\n") {
		return fmt.Errorf("%w: PATH must be one line of at most %d bytes; shorten it and run pb install again", ErrInvalidRequest, maxRecordedPath)
	}
	// The children's PATH starts with it: an empty, relative or unclean entry would resolve per working directory.
	if r.Path != "" {
		for _, entry := range filepath.SplitList(r.Path) {
			if entry == "" || !filepath.IsAbs(entry) || filepath.Clean(entry) != entry {
				return fmt.Errorf("%w: PATH entry %q is not an absolute clean folder; remove it from PATH and run pb install again", ErrInvalidRequest, entry)
			}
		}
	}
	if err := r.Source.Validate(); err != nil || r.Source.Platform != runtime.GOOS || r.Source.Architecture != runtime.GOARCH {
		return fmt.Errorf("%w: the source of the executable is not a valid %s/%s build", ErrInvalidRequest, runtime.GOOS, runtime.GOARCH)
	}
	return nil
}

// LoginUser is the account resolved for the install record.
type LoginUser struct {
	Name string
	UID  int
	GID  int
	Home string
}

// ResolveLoginUser names the login user for a root install: the sudo caller (SUDO_UID, looked up in the account
// database; SUDO_USER must agree when set), or root itself when root ran the installer without sudo. It refuses to
// run without root.
func ResolveLoginUser(euid int, getenv func(string) string, lookupID func(string) (*user.User, error)) (LoginUser, error) {
	if euid != 0 {
		return LoginUser{}, ErrNotPrivileged
	}
	id := strings.TrimSpace(getenv("SUDO_UID"))
	if id == "" {
		id = "0"
	}
	if _, err := strconv.ParseUint(id, 10, 32); err != nil {
		return LoginUser{}, fmt.Errorf("%w: SUDO_UID %q", ErrInvalidRequest, id)
	}
	account, err := lookupID(id)
	if err != nil {
		return LoginUser{}, fmt.Errorf("looking up the account that ran the installer (uid %s): %w", id, err)
	}
	if name := strings.TrimSpace(getenv("SUDO_USER")); id != "0" && name != "" && name != account.Username {
		return LoginUser{}, fmt.Errorf("%w: SUDO_USER %q is not uid %s (%s)", ErrInvalidRequest, name, id, account.Username)
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return LoginUser{}, err
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil {
		return LoginUser{}, err
	}
	if account.Username == "" || !filepath.IsAbs(account.HomeDir) {
		return LoginUser{}, fmt.Errorf("the account %s has no name or home directory", id)
	}
	return LoginUser{Name: account.Username, UID: uid, GID: gid, Home: account.HomeDir}, nil
}

// unixHost is the machine the installer acts on; tests replace its fields.
type unixHost struct {
	platform string
	binary   string
	unitPath string
	// restarting is the marker startUnit writes before it restarts a running paperboatd (statedir.RestartingFile);
	// "" writes none (tests).
	restarting string
	// launchdGoneWait bounds startUnit's wait for launchd to remove the job bootout stopped (waitLaunchdJobGone);
	// 0 skips it (tests).
	launchdGoneWait time.Duration
	run             func(ctx context.Context, name string, args ...string) error
	ready           func(ctx context.Context) error
	readyWait       time.Duration
	// launchdDisabled reads the owner's `launchctl disable` of paperboatd's job (macOS; LaunchdController.Disabled).
	launchdDisabled func(context.Context) bool
	now             func() time.Time
	ensure          func(statedir.Install) error
	// copyExecutable writes the checked bytes of the supplied pb to target (copySuppliedExecutable).
	copyExecutable func(path string, loginUID int, source installsource.Source, target string) error
	// readInstall reads the root-owned record (statedir.ReadInstall checks its owner and mode).
	readInstall func() (statedir.Install, error)
	// uninstall
	managedUnit  bool // systemd runs here (unit cgroup to kill)
	stopSessions func(context.Context, statedir.Install) error
	cleanHome    func(context.Context, statedir.Install) error
	link         string // the pb command on PATH, a link to binary
	manDir       string // the manual directory install writes (documentation.Install); "" = none
	processes    func(ctx context.Context, binary string, loginUID int) ([]int, error)
	// drain lets the running service's file transfers finish before the restart (rootupdate.DrainForSwap); nil skips.
	drain    func(ctx context.Context, from, to, digest string) (abort func(), err error)
	signal   func(pid int, sig syscall.Signal) error
	stopWait time.Duration
	// startReload starts the detached step that reloads the unit (startDetachedReload); a variable for tests.
	startReload func() error
}

func defaultUnixHost() unixHost {
	h := unixHost{platform: runtime.GOOS, binary: service.PaperboatdServiceBinary(runtime.GOOS), restarting: statedir.RestartingFile(), launchdGoneWait: launchdJobGoneLimit, run: runCommand, ready: hostReady, readyWait: 90 * time.Second, now: time.Now, ensure: statedir.Ensure, copyExecutable: copySuppliedExecutable, readInstall: statedir.ReadInstall,
		processes: installedProcesses, signal: syscall.Kill, stopWait: 5 * time.Second,
		drain: func(ctx context.Context, from, to, digest string) (func(), error) {
			return rootupdate.DrainForSwap(ctx, rootupdate.HostGate(""), from, to, digest, func(note string) { fmt.Fprintln(os.Stderr, note) })
		}}
	h.startReload = startDetachedReload(h.binary)
	h = h.withLoginUserSteps()
	h.manDir = ManualDirectory
	h.link = service.PaperboatdBinary
	if h.platform == "darwin" {
		h.unitPath = service.PaperboatdLaunchdPath
		h.launchdDisabled = service.LaunchdController{Runner: service.ExecRunner{}, Label: service.PaperboatdLaunchdLabel}.Disabled
	} else {
		h.unitPath = service.PaperboatdSystemdPath
		h.managedUnit = systemdRunning()
	}
	return h
}

// systemdRunDir exists only while systemd runs as init (sd_booted(3)); a variable for tests.
var systemdRunDir = "/run/systemd/system"

// systemdRunning reports a booted systemd (sd_booted: /run/systemd/system exists).
func systemdRunning() bool {
	info, err := os.Stat(systemdRunDir)
	return err == nil && info.IsDir()
}

var newUnixHost = defaultUnixHost

// withLoginUserSteps runs the login user's uninstall steps with h.binary.
func (h unixHost) withLoginUserSteps() unixHost {
	binary := h.binary
	if usermode.Enabled() { // no root install, so no service binary: the pb that uninstalls is the login user's own
		if self, err := os.Executable(); err == nil {
			binary = self
		}
	}
	h.stopSessions = stopSessionsAsLoginUser(binary)
	h.cleanHome = cleanHomeAsLoginUser(binary, func(note string) { fmt.Fprintln(os.Stderr, note) })
	return h
}

// serviceCommandLimit bounds one systemctl or launchctl call: a wedged service manager must not hold the root step.
const serviceCommandLimit = time.Minute

func runCommand(ctx context.Context, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, serviceCommandLimit)
	defer cancel()
	command := exec.CommandContext(ctx, name, args...)
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	command.WaitDelay = 5 * time.Second
	if err := command.Run(); err != nil {
		detail := strings.TrimSpace(output.String())
		if len(detail) > 512 {
			detail = detail[len(detail)-512:]
		}
		return fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, detail)
	}
	return nil
}

// adminStatusCall is adminapi.Call; tests replace it.
var adminStatusCall = adminapi.Call

// hostReady asks paperboatd once whether the host child answers.
func hostReady(ctx context.Context) error {
	response, err := adminStatusCall(ctx, adminapi.Request{Op: adminapi.OpStatus})
	if err != nil { // a refusal (OK false) is an error here: adminapi.Call returns responseError
		return err
	}
	var status adminapi.Status
	if err := json.Unmarshal(response.Result, &status); err != nil {
		return fmt.Errorf("paperboatd status: %w", err)
	}
	return readyFrom(status)
}

// readyFrom: the host child answers, or the machine is switched off (`pb daemon stop`, signed out): paperboatd
// answering is then all an install can wait for, and installing over an offline machine must succeed.
func readyFrom(status adminapi.Status) error {
	if !status.HostReady && status.Online {
		if status.HostFailure != "" {
			return errors.New("the Paperboat service is running but its host process is not ready: " + status.HostFailure)
		}
		return errors.New("the Paperboat service is running but its host process is not ready yet")
	}
	return nil
}

// InstallService installs or reinstalls paperboatd. progress (may be nil) is told each step's name.
func InstallService(ctx context.Context, request ServiceRequest, progress func(step string)) error {
	if err := request.validate(); err != nil {
		return err
	}
	account, err := ResolveLoginUser(os.Geteuid(), os.Getenv, user.LookupId)
	if err != nil {
		return err
	}
	return newUnixHost().install(ctx, request, account, progress)
}

func (h unixHost) install(ctx context.Context, request ServiceRequest, account LoginUser, progress func(string)) (resultErr error) {
	release, err := installlock.Try()
	if err != nil {
		return err
	}
	defer func() { _ = release() }() // after the undo below; a failed close still drops the lock with the descriptor
	if progress == nil {
		progress = func(string) {}
	}
	if _, _, err := h.recoverInterrupted(ctx); err != nil { // startUnit below loads whatever unit is in place
		return err
	}
	// Any kept previous copy left now is debris (a failed best-effort removal): only this install's may be restored.
	finishReplace(h.binary, statedir.InstallFile(), h.unitPath, h.link)
	baseExisted, runExisted := exists(statedir.Base()), exists(statedir.RunDir())
	// The record keeps the login user and the server a reinstall must not change: one it cannot read stops the install
	// before anything changes, as uninstall does (a fresh install has none).
	previous, recordErr := h.readInstall()
	if recordErr != nil && !errors.Is(recordErr, statedir.ErrNotInstalled) {
		refusal := unreadableRecord(recordErr)
		refusal.install = true
		return refusal
	}
	var changes []installChange
	defer func() {
		if resultErr == nil {
			return
		}
		if err := undoChanges(ctx, changes, time.Minute); err != nil {
			resultErr = errors.Join(resultErr, err)
		}
		// The undo ran (whatever it could not restore it reported): nothing is left for recovery to put back.
		if err := os.Remove(installPendingFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
			resultErr = errors.Join(resultErr, err)
		}
	}()

	// A reinstall keeps the owner's choice of whether paperboatd starts at boot; a first install enables it.
	keepDisabled := exists(h.unitPath) && h.unitDisabled(ctx)
	runningVersion := ""    // the version the running service serves, whose file transfers the restart must not cut
	serviceTouched := false // set before the unit is replaced (its undo stops the service) and restarted
	if exists(h.unitPath) && exists(h.binary) {
		if previous, err := h.readInstall(); err == nil {
			runningVersion = previous.Version
		}
		// Undone last, after every file is back: the previous installation runs again on its own binary and record.
		changes = append(changes, installChange{"the previous service", func(ctx context.Context) error {
			if !serviceTouched {
				return nil // still running on its own (restored) files: starting it again would only cut its work
			}
			if err := h.startUnit(ctx, keepDisabled); err != nil {
				return err
			}
			return h.waitReady(ctx)
		}})
	}
	if !runExisted {
		changes = append(changes, installChange{statedir.RunDir(), func(ctx context.Context) error { return removeTree(ctx, statedir.RunDir()) }})
	}
	if !baseExisted {
		changes = append(changes, installChange{"the state directory", removeStateKeepingLog})
		// The started service places the menu bar app (EnsureTray); a first install that fails takes it away again.
		changes = append(changes, installChange{"the menu bar app", removeTray})
	}
	// root/ is private from the start (statedir.Ensure keeps it so); the pending mark is there before any file changes.
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", statedir.RootDir(), err)
	}
	if err := atomicfile.Write(installPendingFile(), nil, ownedBy(0o600)); err != nil {
		return fmt.Errorf("marking the install as started: %w", err)
	}

	progress("Copying pb to " + h.binary)
	binaryDir := filepath.Dir(h.binary)
	top := firstMissing(binaryDir)
	if top != "" {
		changes = append(changes, installChange{binaryDir, func(context.Context) error { return removeEmptyDirs(binaryDir, top) }})
	}
	if err := os.MkdirAll(binaryDir, 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", binaryDir, err)
	}
	if err := openToLoginUser(binaryDir, top); err != nil {
		return fmt.Errorf("making %s reachable for %s: %w", binaryDir, account.Name, err)
	}
	if err := checkBinaryLocation(h.binary); err != nil {
		return err
	}
	undo, err := replaceFile(h.binary, func(target string) error {
		if same, err := sameFile(request.Executable, target); err == nil && same {
			return nil // installing the service binary over itself
		}
		return h.copyExecutable(request.Executable, account.UID, request.Source, target)
	})
	if err != nil {
		return fmt.Errorf("copying pb to %s: %w", h.binary, err)
	}
	changes = append(changes, installChange{h.binary, undo})
	if err := checkBinaryLocation(h.binary); err != nil {
		return err
	}
	if h.link != "" {
		progress("Linking " + h.link + " to " + h.binary)
		undo, err := h.installLink()
		if err != nil {
			return fmt.Errorf("linking %s to %s: %w", h.link, h.binary, err)
		}
		changes = append(changes, installChange{h.link, undo})
	}

	progress("Recording the login user " + account.Name)
	record := statedir.Install{LoginUser: account.Name, UID: account.UID, GID: account.GID, Home: account.Home, ControlURL: request.ControlURL, Path: request.Path, Version: request.Source.Version, Installed: h.now().UTC(),
		NoMenuBar: request.NoMenuBar}
	if recordErr == nil {
		// A reinstall keeps the recorded login user; `sudo pb set --user` changes it. Another account's PATH is not
		// the login user's: theirs stays.
		if previous.UID != account.UID {
			record.Path = previous.Path
		}
		record.LoginUser, record.UID, record.GID, record.Home = previous.LoginUser, previous.UID, previous.GID, previous.Home
		if !request.ServerSelected && previous.ControlURL != "" {
			record.ControlURL = previous.ControlURL
		}
		if !request.MenuBarSelected {
			record.NoMenuBar = previous.NoMenuBar
		}
	}
	undo, err = replaceFile(statedir.InstallFile(), func(target string) error {
		data, err := json.MarshalIndent(record, "", "  ")
		if err != nil {
			return err
		}
		return atomicfile.Write(target, data, ownedBy(0o600))
	})
	if err != nil {
		return fmt.Errorf("writing the install record: %w", err)
	}
	changes = append(changes, installChange{"the install record", undo})

	progress("Preparing " + statedir.Base())
	if err := h.ensure(record); err != nil {
		return fmt.Errorf("preparing %s: %w", statedir.Base(), err)
	}

	if h.drain != nil && runningVersion != "" {
		progress("Letting file transfers in progress finish")
		abort, err := h.drain(ctx, runningVersion, request.Source.Version, request.Source.SHA256)
		if err != nil {
			return fmt.Errorf("restarting the Paperboat service: %w", err)
		}
		// The restart ends the drained worker (the next one serves transfers); an undo before it reopens them.
		changes = append(changes, installChange{"the file transfer fence", func(context.Context) error { abort(); return nil }})
	}

	progress("Registering the Paperboat service")
	unitExisted := exists(h.unitPath)
	undo, err = replaceFile(h.unitPath, func(target string) error {
		return atomicfile.Write(target, h.unitText(), ownedBy(0o644))
	})
	if err != nil {
		return fmt.Errorf("writing %s: %w", h.unitPath, err) // replaceFile put the old unit back: the service is untouched
	}
	serviceTouched = true // from here the undo stops the unit, so the previous service must be started again
	changes = append(changes, installChange{h.unitPath, func(ctx context.Context) error {
		stopErr := h.stopUnit(ctx)
		// As uninstall: what still answers was not stopped, so nothing it runs on is removed.
		if answering := answeringSockets(ctx, []string{statedir.AdminSocket(), statedir.WorkSocket()}); len(answering) > 0 {
			return errors.Join(stopErr, fmt.Errorf("%w: %s; pb and its files were kept: run `sudo pb uninstall`", ErrStillAnswering, strings.Join(answering, ", ")))
		}
		if err := undo(ctx); err != nil {
			return errors.Join(stopErr, err)
		}
		if unitExisted {
			return nil // "the previous service" starts it once the binary and the record are back
		}
		return errors.Join(stopErr, h.forgetUnit(ctx))
	}})

	progress("Starting the Paperboat service")
	if err := h.startUnit(ctx, keepDisabled); err != nil {
		return fmt.Errorf("starting the Paperboat service: %w", err)
	}

	progress("Waiting for the Paperboat service to be ready")
	if err := h.waitReady(ctx); err != nil {
		return err
	}
	// Committed: from here a killed install keeps the new files (the kept copies are debris the next install drops).
	if err := os.Remove(installPendingFile()); err != nil {
		return fmt.Errorf("finishing the install: %w", err)
	}
	finishReplace(h.binary, statedir.InstallFile(), h.unitPath, h.link)
	return nil
}

// ManualDirectory is where install writes pb's manual pages and uninstall removes exactly those.
const ManualDirectory = "/usr/local/share/man"

// fileOwner is the owner of every file the installer writes: root. Tests (not root) set -1 to keep their own.
var fileOwner = 0

func ownedBy(mode os.FileMode) atomicfile.Options {
	return atomicfile.Options{Mode: mode, OwnerUID: fileOwner, OwnerGID: fileOwner}
}

func (h unixHost) unitText() []byte {
	if h.platform == "darwin" {
		return service.PaperboatdLaunchdPlistText(filepath.Join(statedir.RootDir(), "paperboatd.log"))
	}
	return service.PaperboatdSystemdUnitText()
}

func (h unixHost) launchdTarget() string { return "system/" + service.PaperboatdLaunchdLabel }

// waitLaunchdJobGone polls until launchctl print no longer finds paperboatd's job, at most launchdGoneWait; a job
// still there after that is left to bootstrap, which then reports launchd's refusal.
func (h unixHost) waitLaunchdJobGone(ctx context.Context) {
	deadline := time.Now().Add(h.launchdGoneWait)
	for time.Now().Before(deadline) && h.run(ctx, "/bin/launchctl", "print", h.launchdTarget()) == nil {
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// launchdJobGoneLimit covers launchd's SIGTERM-to-SIGKILL wait (ExitTimeOut, 20 s by default) for the old paperboatd.
const launchdJobGoneLimit = 30 * time.Second

// startUnit (re)starts the unit on the unit file now in place. keepDisabled leaves an owner's disable in place: the
// unit runs now but does not start at boot (systemd restarts a disabled unit; launchd refuses to bootstrap a disabled
// job, so it is enabled for the bootstrap and disabled again, which keeps the loaded job running).
func (h unixHost) startUnit(ctx context.Context, keepDisabled bool) error {
	// A running paperboatd stopped by the restart below leaves its host child to hand over to the next one's (L15).
	// Nothing runs on a first install, and the next paperboatd removes the marker: an error here only costs that.
	if h.restarting != "" {
		_ = statedir.WriteRootFile(h.restarting, nil)
	}
	if h.platform == "darwin" {
		// Not loaded on a first install. bootout returns before launchd has removed the job, and a bootstrap while
		// it is still there fails (exit status 5): wait for it like service.LaunchdController.bootoutService does.
		if h.run(ctx, "/bin/launchctl", "bootout", h.launchdTarget()) == nil {
			h.waitLaunchdJobGone(ctx)
		}
		if err := h.run(ctx, "/bin/launchctl", "enable", h.launchdTarget()); err != nil {
			return err
		}
		if err := h.run(ctx, "/bin/launchctl", "bootstrap", "system", h.unitPath); err != nil || !keepDisabled {
			return err
		}
		return h.run(ctx, "/bin/launchctl", "disable", h.launchdTarget())
	}
	if err := h.run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	if !keepDisabled {
		if err := h.run(ctx, "systemctl", "enable", service.PaperboatdSystemdUnit); err != nil {
			return err
		}
	}
	return h.run(ctx, "systemctl", "restart", service.PaperboatdSystemdUnit)
}

// unitDisabled reports the owner's `systemctl disable` or `launchctl disable` of the installed unit. A systemctl
// that cannot answer counts as disabled: nothing is enabled behind the owner's back, and the restart reports its own
// failure.
func (h unixHost) unitDisabled(ctx context.Context) bool {
	if h.platform == "darwin" {
		return h.launchdDisabled(ctx)
	}
	return h.run(ctx, "systemctl", "is-enabled", "--quiet", service.PaperboatdSystemdUnit) != nil
}

// stopUnit stops the unit and keeps it from starting again at boot.
func (h unixHost) stopUnit(ctx context.Context) error {
	if h.platform == "darwin" {
		if err := h.run(ctx, "/bin/launchctl", "bootout", h.launchdTarget()); err != nil && exists(h.unitPath) {
			return err
		}
		return nil
	}
	_ = h.run(ctx, "systemctl", "disable", service.PaperboatdSystemdUnit)
	return h.run(ctx, "systemctl", "stop", service.PaperboatdSystemdUnit)
}

// forgetUnit tells the service manager the unit file is gone.
func (h unixHost) forgetUnit(ctx context.Context) error {
	if h.platform == "darwin" {
		return nil
	}
	return h.run(ctx, "systemctl", "daemon-reload")
}

// removeStateKeepingLog undoes a first install's state directory but keeps paperboatd's log (launchd writes it to
// root/paperboatd.log): it holds why the service did not start, which support and pb doctor need after the
// rollback (macOS 2026-12-11: the host child's fork/exec error was deleted with it). Without a log it is all removed.
func removeStateKeepingLog(ctx context.Context) error {
	root := statedir.RootDir()
	log := filepath.Join(root, "paperboatd.log")
	if !exists(log) {
		return removeTree(ctx, statedir.Base())
	}
	keep := map[string]bool{root: true, log: true, log + ".1": true}
	var result error
	for _, dir := range []string{statedir.Base(), root} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return errors.Join(result, err)
		}
		for _, entry := range entries {
			if path := filepath.Join(dir, entry.Name()); !keep[path] {
				result = errors.Join(result, removeTree(ctx, path))
			}
		}
	}
	if result == nil {
		fmt.Fprintln(os.Stderr, "The Paperboat service log of this failed install is kept at "+log+".")
	}
	return result
}

func (h unixHost) waitReady(ctx context.Context) error {
	waitCtx, cancel := context.WithTimeout(ctx, h.readyWait)
	defer cancel()
	var last error
	for {
		callCtx, callCancel := context.WithTimeout(waitCtx, 5*time.Second)
		last = h.ready(callCtx)
		callCancel()
		if last == nil {
			return nil
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("the Paperboat service did not become ready within %s; run `pb doctor`: %w", h.readyWait, last)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// replaceFile puts a new file at path through write(target) and returns how to undo it: the previous file is moved
// aside first and restored by undo; without one, undo removes the new file. Nothing follows a link at path. undo
// changes path only while it still holds the file this install wrote: a file something else put there since (a
// concurrent update, the owner) stays, and the previous copy is kept for recovery.
func replaceFile(path string, write func(target string) error) (undo func(context.Context) error, _ error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	aside := ""
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", path)
		}
		aside = previousCopy(path)
		_ = os.Remove(aside)
		if err := os.Link(path, aside); err != nil {
			return nil, fmt.Errorf("keeping the previous %s: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	err := write(path)
	var written os.FileInfo
	if err == nil {
		written, err = os.Lstat(path)
	}
	if err != nil {
		if aside != "" {
			//paperboat:allow-source-policy atomic-replacement owner=hostinstall reason=install-rollback-restores-previous-file
			_ = os.Rename(aside, path)
		}
		return nil, err
	}
	return func(context.Context) error {
		current, err := os.Lstat(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && !os.SameFile(current, written) {
			if aside != "" {
				return fmt.Errorf("%s was changed by something else after this install wrote it, so it was left as it is; the previous file is kept at %s", path, aside)
			}
			return fmt.Errorf("%s was changed by something else after this install wrote it, so it was left as it is", path)
		}
		if aside != "" {
			//paperboat:allow-source-policy atomic-replacement owner=hostinstall reason=install-rollback-restores-previous-file
			return os.Rename(aside, path)
		}
		if err == nil {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	}, nil
}

// finishReplace removes the kept previous copies after a successful install (best effort).
func finishReplace(paths ...string) {
	for _, path := range paths {
		if path == "" {
			continue
		}
		_ = os.Remove(previousCopy(path))
	}
}

func sameFile(a, b string) (bool, error) {
	ai, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	return os.SameFile(ai, bi), nil
}

// ErrUnsafeBinaryLocation means the binary the service runs as root, or a folder above it, can be changed by an
// account other than root.
var ErrUnsafeBinaryLocation = errors.New("the Paperboat service binary is in a place other accounts can change")

// checkBinaryLocation refuses a service binary another account could swap: the file (when present), its folder and
// every folder above it must be owned by root and writable only by root (the updater, rootupdate, checks the same).
func checkBinaryLocation(binary string) error {
	dir := filepath.Dir(binary)
	err := ownerpath.CheckAncestors(dir, trustedUID())
	if err == nil {
		err = rootOnly(dir)
	}
	if _, statErr := os.Lstat(binary); err == nil && statErr == nil {
		err = rootOnly(binary)
	}
	if err != nil {
		return fmt.Errorf("%w: %v. pb runs as root from %s, so it and every folder above it must be owned by root and writable only by root; fix the owner and mode (for example `sudo chown root %s && sudo chmod go-w %s`) and run pb install again", ErrUnsafeBinaryLocation, err, binary, dir, dir)
	}
	return nil
}

func rootOnly(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode()&os.ModeSymlink != 0 || (stat.Uid != 0 && int(stat.Uid) != trustedUID()) || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is not owned by root or is writable by others (mode %s)", path, info.Mode())
	}
	return nil
}

// installLink points h.link (the pb command on PATH) at h.binary, atomically. Its folder is created root-owned 0755
// only when missing; an existing one is never changed. undo puts back what was there.
func (h unixHost) installLink() (undo func(context.Context) error, _ error) {
	dir := filepath.Dir(h.link)
	if !exists(dir) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if err := os.Chmod(dir, 0o755); err != nil { // not the root umask's mode: the login user runs pb from here
			return nil, err
		}
		if fileOwner >= 0 {
			if err := os.Chown(dir, fileOwner, fileOwner); err != nil { // root:wheel
				return nil, err
			}
		}
	}
	previousTarget, aside := "", ""
	info, err := os.Lstat(h.link)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	case info.Mode()&os.ModeSymlink != 0:
		if previousTarget, err = os.Readlink(h.link); err != nil {
			return nil, err
		}
		if previousTarget == h.binary {
			return func(context.Context) error { return nil }, nil
		}
	case info.Mode().IsRegular():
		// An older pb copied here: kept aside until the install succeeds.
		aside = filepath.Join(dir, "."+filepath.Base(h.link)+".pb-install-previous")
		_ = os.Remove(aside)
		if err := os.Link(h.link, aside); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%s is not a file or a link; left in place", h.link)
	}
	if err := replaceLink(h.link, h.binary); err != nil {
		return nil, err
	}
	return func(context.Context) error {
		switch {
		case aside != "":
			//paperboat:allow-source-policy atomic-replacement owner=hostinstall reason=install-rollback-restores-previous-file
			return os.Rename(aside, h.link)
		case previousTarget != "":
			return replaceLink(h.link, previousTarget)
		}
		return removeOurLink(h.link, h.binary)
	}, nil
}

// replaceLink makes path a symlink to target in one rename.
func replaceLink(path, target string) error {
	temporary := linkTemporary(path)
	_ = os.Remove(temporary)
	if err := os.Symlink(target, temporary); err != nil {
		return err
	}
	//paperboat:allow-source-policy atomic-replacement owner=hostinstall reason=atomic-command-link-swap
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

// linkTemporary is where replaceLink builds the new link before renaming it over path.
func linkTemporary(path string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".pb-install-link")
}

// removeOurLink removes path only while it is a link to target: a pb command someone else put there stays.
func removeOurLink(path, target string) error {
	if current, err := os.Readlink(path); err != nil || current != target {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// openToLoginUser gives dir, and each folder this install created up to top ("" = none), read and search for
// everyone: the host child runs pb as the login user, and a strict root umask (077) or a host left 0700 would keep it
// out (old ensureInstallTree). Only root-owned real folders are changed; checkBinaryLocation refuses the rest.
func openToLoginUser(dir, top string) error {
	for current := dir; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !info.IsDir() || !ok || (stat.Uid != 0 && int(stat.Uid) != trustedUID()) {
			return nil
		}
		if perm := info.Mode().Perm(); perm&0o055 != 0o055 {
			if err := os.Chmod(current, perm|0o055); err != nil {
				return err
			}
		}
		if top == "" || current == top || filepath.Dir(current) == current {
			return nil
		}
	}
}

// firstMissing is the topmost missing directory on the way to dir ("" when dir exists).
func firstMissing(dir string) string {
	top := ""
	for current := dir; !exists(current); current = filepath.Dir(current) {
		top = current
		if filepath.Dir(current) == current {
			break
		}
	}
	return top
}

// removeEmptyDirs removes dir and its parents up to and including top, each only while empty (os.Remove refuses a
// non-empty one): the folders an install created, nothing above them.
func removeEmptyDirs(dir, top string) error {
	for {
		if err := os.Remove(dir); err != nil {
			return nil
		}
		if dir == top || filepath.Dir(dir) == dir {
			return nil
		}
		dir = filepath.Dir(dir)
	}
}
