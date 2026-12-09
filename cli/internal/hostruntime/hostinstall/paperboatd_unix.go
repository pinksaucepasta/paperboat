//go:build linux || darwin

package hostinstall

// One-service installer for Linux and macOS (L9 contract, part P5). The installer runs as root (directly, or as the
// sudo'd `pb __runtime-service install` step) and does one simple transaction:
//
//	copy pb to /usr/local/bin/pb -> write root/install.json -> statedir.Ensure -> write the one unit -> start it ->
//	wait until paperboatd reports the host child ready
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
	"net/url"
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
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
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
	Executable string               `json:"executable"`  // the verified pb to copy to the fixed path
	ControlURL string               `json:"control_url"` // the server this machine uses (https, or http on loopback)
	Source     installsource.Source `json:"source"`      // what the caller verified: root copies only these bytes
}

// MaxServiceRequest bounds the request body read from stdin.
const MaxServiceRequest = 16 << 10

// DecodeServiceRequest reads and validates one bounded request.
func DecodeServiceRequest(r io.Reader) (ServiceRequest, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxServiceRequest+1))
	if err != nil {
		return ServiceRequest{}, err
	}
	if len(data) > MaxServiceRequest {
		return ServiceRequest{}, fmt.Errorf("%w: request larger than %d bytes", ErrInvalidRequest, MaxServiceRequest)
	}
	var request ServiceRequest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return ServiceRequest{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if decoder.More() {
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
	if err := r.Source.Validate(); err != nil || r.Source.Platform != runtime.GOOS || r.Source.Architecture != runtime.GOARCH {
		return fmt.Errorf("%w: the source of the executable is not a valid %s/%s build", ErrInvalidRequest, runtime.GOOS, runtime.GOARCH)
	}
	return nil
}

// ValidControlURL accepts an https URL with a host, or http to a loopback host (development servers).
func ValidControlURL(raw string) error {
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, "\x00\r\n\t ") {
		return fmt.Errorf("%w: control URL", ErrInvalidRequest)
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("%w: control URL %q", ErrInvalidRequest, raw)
	}
	switch parsed.Scheme {
	case "https":
		return nil
	case "http":
		host := parsed.Hostname()
		if host == "localhost" || host == "127.0.0.1" || host == "::1" {
			return nil
		}
	}
	return fmt.Errorf("%w: control URL %q must use https", ErrInvalidRequest, raw)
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
	platform  string
	binary    string
	unitPath  string
	run       func(ctx context.Context, name string, args ...string) error
	ready     func(ctx context.Context) error
	readyWait time.Duration
	now       func() time.Time
	ensure    func(statedir.Install) error
	// readExecutable returns the checked bytes of the supplied pb (readSuppliedExecutable).
	readExecutable func(path string, loginUID int, source installsource.Source) ([]byte, error)
	// readInstall reads the root-owned record (statedir.ReadInstall checks its owner and mode).
	readInstall func() (statedir.Install, error)
	// uninstall
	managedUnit  bool // systemd runs here (unit cgroup to kill)
	stopSessions func(context.Context, statedir.Install) error
	cleanHome    func(context.Context, statedir.Install) error
	manDir       string // the manual directory install writes (documentation.Install); "" = none
	processes    func(ctx context.Context, binary string, loginUID int) ([]int, error)
	signal       func(pid int, sig syscall.Signal) error
	stopWait     time.Duration
}

func defaultUnixHost() unixHost {
	h := unixHost{platform: runtime.GOOS, binary: service.PaperboatdBinary, run: runCommand, ready: hostReady, readyWait: 90 * time.Second, now: time.Now, ensure: statedir.Ensure, readExecutable: readSuppliedExecutable, readInstall: statedir.ReadInstall,
		processes: installedProcesses, signal: syscall.Kill, stopWait: 5 * time.Second}
	h.stopSessions = stopSessionsAsLoginUser(h.binary)
	h.cleanHome = cleanHomeAsLoginUser(h.binary, func(note string) { fmt.Fprintln(os.Stderr, note) })
	h.manDir = ManualDirectory
	if h.platform == "darwin" {
		h.unitPath = service.PaperboatdLaunchdPath
	} else {
		h.unitPath = service.PaperboatdSystemdPath
		h.managedUnit = systemdRunning()
	}
	return h
}

// systemdRunning reports a booted systemd (sd_booted: /run/systemd/system exists).
func systemdRunning() bool {
	info, err := os.Stat("/run/systemd/system")
	return err == nil && info.IsDir()
}

var newUnixHost = defaultUnixHost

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

// hostReady asks paperboatd once whether the host child answers.
func hostReady(ctx context.Context) error {
	response, err := adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpStatus})
	if err != nil {
		return err
	}
	if !response.OK {
		return fmt.Errorf("paperboatd: %s", response.Error)
	}
	var status adminapi.Status
	if err := json.Unmarshal(response.Result, &status); err != nil {
		return fmt.Errorf("paperboatd status: %w", err)
	}
	if !status.HostReady {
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

// installChange is one thing this install changed and how to undo it.
type installChange struct {
	what string
	undo func(context.Context) error
}

func (h unixHost) install(ctx context.Context, request ServiceRequest, account LoginUser, progress func(string)) (resultErr error) {
	if progress == nil {
		progress = func(string) {}
	}
	var changes []installChange
	defer func() {
		if resultErr == nil {
			return
		}
		// Undo in reverse order with a fresh bound: a cancelled install still cleans up after itself.
		undoCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		for i := len(changes) - 1; i >= 0; i-- {
			if err := changes[i].undo(undoCtx); err != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("undoing %s: %w", changes[i].what, err))
			}
		}
	}()

	baseExisted, runExisted := exists(statedir.Base()), exists(statedir.RunDir())
	if exists(h.unitPath) && exists(h.binary) {
		// Undone last, after every file is back: the previous installation runs again on its own binary and record.
		changes = append(changes, installChange{"the previous service", h.startUnit})
	}
	if !runExisted {
		changes = append(changes, installChange{statedir.RunDir(), func(context.Context) error { return removeTree(statedir.RunDir()) }})
	}
	if !baseExisted {
		changes = append(changes, installChange{"the state directory", func(context.Context) error { return removeTree(statedir.Base()) }})
	}

	progress("Copying pb to " + h.binary)
	undo, err := replaceFile(h.binary, func(target string) error {
		if same, err := sameFile(request.Executable, target); err == nil && same {
			return nil // installing /usr/local/bin/pb over itself
		}
		data, err := h.readExecutable(request.Executable, account.UID, request.Source)
		if err != nil {
			return err
		}
		return atomicfile.Write(target, data, ownedBy(0o755))
	})
	if err != nil {
		return fmt.Errorf("copying pb to %s: %w", h.binary, err)
	}
	changes = append(changes, installChange{h.binary, undo})

	progress("Recording the login user " + account.Name)
	record := statedir.Install{LoginUser: account.Name, UID: account.UID, GID: account.GID, Home: account.Home, ControlURL: request.ControlURL, Version: request.Source.Version, Installed: h.now().UTC()}
	if previous, err := h.readInstall(); err == nil {
		// A reinstall keeps the recorded login user; `sudo pb set --user` changes it.
		record.LoginUser, record.UID, record.GID, record.Home = previous.LoginUser, previous.UID, previous.GID, previous.Home
	}
	// root/ is private from the start (statedir.Ensure keeps it so).
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", statedir.RootDir(), err)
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

	progress("Registering the Paperboat service")
	unitExisted := exists(h.unitPath)
	undo, err = replaceFile(h.unitPath, func(target string) error {
		return atomicfile.Write(target, h.unitText(), ownedBy(0o644))
	})
	if err != nil {
		return fmt.Errorf("writing %s: %w", h.unitPath, err)
	}
	changes = append(changes, installChange{h.unitPath, func(ctx context.Context) error {
		stopErr := h.stopUnit(ctx)
		if err := undo(ctx); err != nil {
			return errors.Join(stopErr, err)
		}
		if unitExisted {
			return nil // "the previous service" starts it once the binary and the record are back
		}
		return errors.Join(stopErr, h.forgetUnit(ctx))
	}})

	progress("Starting the Paperboat service")
	if err := h.startUnit(ctx); err != nil {
		return fmt.Errorf("starting the Paperboat service: %w", err)
	}

	progress("Waiting for the Paperboat service to be ready")
	if err := h.waitReady(ctx); err != nil {
		return err
	}
	finishReplace(h.binary, statedir.InstallFile(), h.unitPath)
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

// startUnit (re)starts the unit on the unit file now in place.
func (h unixHost) startUnit(ctx context.Context) error {
	if h.platform == "darwin" {
		_ = h.run(ctx, "/bin/launchctl", "bootout", h.launchdTarget()) // not loaded on a first install
		if err := h.run(ctx, "/bin/launchctl", "enable", h.launchdTarget()); err != nil {
			return err
		}
		return h.run(ctx, "/bin/launchctl", "bootstrap", "system", h.unitPath)
	}
	if err := h.run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	if err := h.run(ctx, "systemctl", "enable", service.PaperboatdSystemdUnit); err != nil {
		return err
	}
	return h.run(ctx, "systemctl", "restart", service.PaperboatdSystemdUnit)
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
			return fmt.Errorf("the Paperboat service did not become ready within %s: %w", h.readyWait, last)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// replaceFile puts a new file at path through write(target) and returns how to undo it: the previous file is moved
// aside first and restored by undo; without one, undo removes the new file. Nothing follows a link at path.
func replaceFile(path string, write func(target string) error) (undo func(context.Context) error, _ error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	aside := ""
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", path)
		}
		aside = filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".pb-install-previous")
		_ = os.Remove(aside)
		if err := os.Link(path, aside); err != nil {
			return nil, fmt.Errorf("keeping the previous %s: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := write(path); err != nil {
		if aside != "" {
			//paperboat:allow-source-policy atomic-replacement owner=hostinstall reason=install-rollback-restores-previous-file
			_ = os.Rename(aside, path)
		}
		return nil, err
	}
	return func(context.Context) error {
		if aside != "" {
			//paperboat:allow-source-policy atomic-replacement owner=hostinstall reason=install-rollback-restores-previous-file
			return os.Rename(aside, path)
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}, nil
}

// finishReplace removes the kept previous copies after a successful install (best effort).
func finishReplace(paths ...string) {
	for _, path := range paths {
		_ = os.Remove(filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".pb-install-previous"))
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

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
