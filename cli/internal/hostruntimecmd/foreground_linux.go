//go:build linux

package hostruntimecmd

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// The container layout belongs to whoever runs pb daemon --foreground (root, or the uid a container runs with):
// applyUserForegroundLayout sets it from that user's HOME/XDG directories before anything is created. A deployment
// cannot select a socket, token or state path any other way; they are variables only for that and for tests.
var (
	foregroundUID, foregroundGID         int
	foregroundRootUID, foregroundRootGID int // owner of the directories the supervisor alone writes
	foregroundState                      string
	foregroundWorkspace                  string
	foregroundHostdDir                   string
	foregroundUpdatedDir                 string
	foregroundHost                       string
	// foregroundRuntime holds the enrolled machine's identity: the same state root as the user's pb login and
	// pb pair, so a machine they enrolled is the one the supervisor runs (no second enrollment).
	foregroundRuntime string
)

const (
	foregroundExitConfig = 78 // sysexits EX_CONFIG: the environment or state is wrong, not the machine
	foregroundStopLimit  = 60 * time.Second
	foregroundPairLimit  = 5 * time.Minute
)

// errForegroundRefused marks a start the deployment has to fix (its settings, its state volume, a second start) or
// an enrollment whose child already reported itself.
var errForegroundRefused = errors.New("pb daemon --foreground was refused")

type foregroundRefusal string

func (e foregroundRefusal) Error() string { return string(e) }
func (foregroundRefusal) Unwrap() error   { return errForegroundRefused }

// reportForegroundStartFailure prints and reports a failed start. It is the only report: pb's final classifier sees
// the exit status alone. A refusal, a stop or a full or read-only disk (and whatever else the failing step names as
// expected) is observed; anything else, or anything joined beside those, is sent with a support reference.
func reportForegroundStartFailure(ctx context.Context, stderr io.Writer, err error, expected ...error) {
	message := "paperboat container: " + err.Error()
	expected = append(expected, errForegroundRefused, context.Canceled, context.DeadlineExceeded, syscall.EROFS, syscall.ENOSPC, syscall.EDQUOT)
	if ctx.Err() != nil || runtimeCausesOnly(err, expected...) {
		fmt.Fprintln(stderr, message)
		observeRuntimeFailure(ctx, "daemon", err)
		return
	}
	fault := errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "daemon", "command", "unexpected_cli_failure", err)
	fmt.Fprintln(stderr, message+"\npaperboat container: Support reference: "+fault.SupportReference+". Run `pb bugreport --upload` to send the details.")
}

// ForegroundDiagnosticsDirectory is where the supervisor keeps its own diagnostics, under its state directory
// (the supplied image puts that on its state volume through XDG_STATE_HOME).
func ForegroundDiagnosticsDirectory() string {
	state, _, err := foregroundDirs(os.Getenv)
	if err != nil {
		return ""
	}
	return filepath.Join(state, "diagnostics")
}

// systemdRunDir exists only while systemd runs as init (sd_booted(3)); a variable for tests.
var systemdRunDir = "/run/systemd/system"

// NoSystemd reports a Linux machine that cannot run Paperboat as a service, typically a container. It is a
// variable so tests choose the answer.
var NoSystemd = func() bool {
	_, err := os.Stat(systemdRunDir)
	return err != nil
}

type foregroundConfig struct {
	controlURL string
	token      string
	machineID  string
}

// foregroundFromEnv reads and validates every setting before any child starts. The control server defaults to
// the build's, like a normal install.
func foregroundFromEnv(environ func(string) string) (foregroundConfig, error) {
	controlURL := strings.TrimSpace(environ("PAPERBOAT_CONTROL_URL"))
	if controlURL == "" {
		controlURL = strings.TrimSpace(buildinfo.DefaultServerURL)
	}
	parsed, err := url.Parse(controlURL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return foregroundConfig{}, foregroundRefusal("PAPERBOAT_CONTROL_URL must be an https URL (this build has no usable default)")
	}
	if workspace := environ("PAPERBOAT_WORKSPACE"); workspace != "" && workspace != foregroundWorkspace {
		return foregroundConfig{}, foregroundRefusal("PAPERBOAT_WORKSPACE must be " + foregroundWorkspace)
	}
	return foregroundConfig{controlURL: strings.TrimRight(controlURL, "/"), token: strings.TrimSpace(environ("PAPERBOAT_ENROLLMENT_CREDENTIAL")), machineID: environ("PAPERBOAT_MACHINE_ID")}, nil
}

// RunForeground is the container supervisor: it prepares the fixed state tree, pairs the machine on its first start
// from PAPERBOAT_ENROLLMENT_CREDENTIAL, then runs hostd as the invoking user until a stop signal or hostd's own exit.
// It never installs or changes a service. The return value is the process exit status.
func RunForeground(ctx context.Context, stdout, stderr io.Writer) int {
	// A stop signal during startup (pairing, the owner's start) ends it cleanly, not with the default kill that
	// would orphan a child already started.
	ctx, stopSignals := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stopSignals()
	fail := func(err error, expected ...error) int {
		reportForegroundStartFailure(ctx, stderr, err, expected...)
		if ctx.Err() != nil {
			return 0 // a stop signal ended the start; the error above is what it interrupted
		}
		return foregroundExitConfig
	}
	// One supervisor per machine: a second start (a detached start, an entrypoint) is refused.
	lock, held, _ := lockForeground()
	if !held {
		return fail(foregroundRefusal("pb daemon --foreground is already running on this machine"))
	}
	if lock != nil {
		defer lock.Close()
	}
	// Paperboat runs as whoever starts it, with no privilege drop and its state under that user's home, as
	// tailscaled does in a container: root by default, or the uid of a container started with --user.
	if err := applyUserForegroundLayout(os.Getenv); err != nil {
		return fail(err)
	}
	config, err := foregroundFromEnv(os.Getenv)
	if err != nil {
		return fail(err)
	}
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.EvalSymlinks(executable)
	}
	if err != nil {
		return fail(fmt.Errorf("resolving the pb executable failed: %w", err))
	}
	account, err := user.Current()
	if err != nil {
		return fail(err)
	}
	runtimeRoot, tokenFile := foregroundRuntime, filepath.Join(foregroundState, "hostd", "token")
	if err := prepareForegroundState(runtimeRoot, tokenFile); err != nil {
		return fail(err, os.ErrPermission) // a state volume this user may not write
	}
	environ := foregroundEnvironment(os.Environ(), map[string]string{
		"PAPERBOAT_RUNTIME_STATE_ROOT": runtimeRoot, "PAPERBOAT_RUNTIME_CURRENT": executable,
		"PAPERBOAT_HOSTD_SOCKET": filepath.Join(foregroundHostdDir, "hostd.sock"), "PAPERBOAT_HOSTD_TOKEN_FILE": tokenFile,
		"PAPERBOAT_UPDATED_SOCKET": filepath.Join(foregroundUpdatedDir, "control.sock"),
		"PAPERBOAT_WORKSPACE_ROOT": foregroundWorkspace, "PAPERBOAT_WORKSPACE": foregroundWorkspace, "HOME": foregroundWorkspace,
		"PAPERBOAT_CONTROL_URL": config.controlURL, usermode.Env: "1",
	}, "PAPERBOAT_ENROLLMENT_CREDENTIAL", "PAPERBOAT_ENROLLMENT_CREDENTIAL_ENV", "NOTIFY_SOCKET")
	// The machine guard starts first, before pairing and the owners, so its socket is open by the time the daemon
	// (and a pb login run right after docker run) asks for it.
	guardCtx, stopGuard := context.WithCancel(ctx)
	guardDone := startForegroundGuard(guardCtx, executable, config.controlURL, environ, stderr)
	defer func() { stopGuard(); <-guardDone }() // also when hostd exits by itself
	if _, err := enrollment.LoadRuntimeIdentityForRenewal(runtimeRoot, serverclock.Now().UTC()); err != nil {
		if err := pairForeground(ctx, executable, account, runtimeRoot, config, environ, stdout, stderr); err != nil {
			return fail(err)
		}
	}
	identity, err := enrollment.LoadRuntimeIdentityForRenewal(runtimeRoot, serverclock.Now().UTC())
	if err != nil {
		return fail(fmt.Errorf("reading the enrolled machine identity failed: %w", err))
	}
	if config.machineID != "" && config.machineID != identity.MachineID {
		return fail(foregroundRefusal("PAPERBOAT_MACHINE_ID is not the machine enrolled in this state volume; unset it or use a new volume"))
	}
	shell := foregroundShell()
	serveCtx, stopOwnerSocket := context.WithCancel(ctx)
	defer stopOwnerSocket()
	owners, catalogRoot, err := startForegroundOwners(ctx, serveCtx, executable, account, runtimeRoot, shell, filepath.Join(foregroundUpdatedDir, "control.sock"), stdout, stderr)
	if err != nil {
		return fail(err)
	}
	if ctx.Err() != nil {
		stopOwnerSocket()
		owners.stop(context.Background())
		return 0
	}
	environ = foregroundEnvironment(environ, map[string]string{"PAPERBOAT_MACHINE_ID": identity.MachineID, "PAPERBOAT_SESSION_OWNER_CATALOG": catalogRoot, "PAPERBOAT_SHELL": shell})
	sshTarget := foregroundSSHDTarget()
	if sshTarget.keyDir != "" {
		environ = foregroundEnvironment(environ, map[string]string{usermode.SSHHostKeyEnv: sshTarget.keyDir})
	}
	startForegroundSSHD(ctx, sshTarget, stderr)
	status := superviseHostd(ctx, executable, account, environ, stdout, stderr)
	// The control socket closes first, then the owners stop and refuse new starts: no request can begin a child
	// that outlives the supervisor.
	stopOwnerSocket()
	owners.stop(context.Background())
	return status
}

// foregroundShell is the account's login shell, as an absolute path with no symlink.
func foregroundShell() string {
	shell := "/bin/sh"
	if _, err := os.Stat("/bin/bash"); err == nil {
		shell = "/bin/bash"
	}
	if resolved, err := filepath.EvalSymlinks(shell); err == nil {
		return resolved
	}
	return shell
}

// foregroundEnvironment returns base with the drop keys removed and set applied; it is KEY=value entries.
func foregroundEnvironment(base []string, set map[string]string, drop ...string) []string {
	skip := map[string]bool{}
	for _, key := range drop {
		skip[key] = true
	}
	for key := range set {
		skip[key] = true
	}
	result := make([]string, 0, len(base)+len(set))
	for _, entry := range base {
		if key, _, _ := strings.Cut(entry, "="); !skip[key] {
			result = append(result, entry)
		}
	}
	for key, value := range set {
		result = append(result, key+"="+value)
	}
	return result
}

// prepareForegroundState creates the fixed state tree with its owners and modes and the hostd capability token.
// Every path is checked after it is made: a symlink or another owner is refused, never followed.
func prepareForegroundState(runtimeRoot, tokenFile string) error {
	owner, root := [2]int{foregroundUID, foregroundGID}, [2]int{foregroundRootUID, foregroundRootGID}
	for _, dir := range []struct {
		path  string
		mode  os.FileMode
		owner [2]int
	}{
		{foregroundState, 0o755, root}, {runtimeRoot, 0o700, owner}, {filepath.Dir(tokenFile), 0o700, owner},
		{foregroundWorkspace, 0o700, owner}, {foregroundHostdDir, 0o700, owner}, {foregroundUpdatedDir, 0o755, root},
	} {
		if err := ensureForegroundDir(dir.path, dir.mode, dir.owner[0], dir.owner[1]); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(tokenFile); errors.Is(err, os.ErrNotExist) {
		secret := make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return fmt.Errorf("creating the service capability token failed: %w", err)
		}
		file, err := os.OpenFile(tokenFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("creating the service capability token failed: %w", err)
		}
		_, writeErr := file.Write(secret)
		chownErr := file.Chown(foregroundUID, foregroundGID)
		if err := errors.Join(writeErr, chownErr, file.Close()); err != nil {
			return fmt.Errorf("creating the service capability token failed: %w", err)
		}
	}
	info, err := os.Lstat(tokenFile)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() != 32 || !ownedBy(info, foregroundUID, foregroundGID) {
		return foregroundRefusal("unsafe service capability token: remove " + tokenFile + " and restart to create a new one")
	}
	return nil
}

func ownedBy(info os.FileInfo, uid, gid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == uid && int(stat.Gid) == gid
}

func ensureForegroundDir(path string, mode os.FileMode, uid, gid int) error {
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return foregroundRefusal("unsafe path " + path + ": it must be a plain directory")
		}
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("creating %s failed: %w", path, err)
		}
		if err := os.Mkdir(path, mode); err != nil {
			return fmt.Errorf("creating %s failed: %w", path, err)
		}
	default:
		return fmt.Errorf("checking %s failed: %w", path, err)
	}
	if err := errors.Join(os.Lchown(path, uid, gid), os.Chmod(path, mode)); err != nil {
		return fmt.Errorf("securing %s failed: %w", path, err)
	}
	if info, err := os.Lstat(path); err != nil || !info.IsDir() || info.Mode().Perm() != mode || !ownedBy(info, uid, gid) {
		return foregroundRefusal("unsafe path " + path + ": wrong owner or mode")
	}
	return nil
}

func runtimeCommand(ctx context.Context, executable string, account *user.User, environ []string, stdout, stderr io.Writer, args ...string) (*exec.Cmd, error) {
	uid, uidErr := strconv.ParseUint(account.Uid, 10, 32)
	gid, gidErr := strconv.ParseUint(account.Gid, 10, 32)
	if err := errors.Join(uidErr, gidErr); err != nil {
		return nil, err
	}
	command := exec.CommandContext(ctx, executable, args...)
	command.Env, command.Stdout, command.Stderr = environ, stdout, stderr
	if uint32(os.Geteuid()) != uint32(uid) || uint32(os.Getegid()) != uint32(gid) {
		command.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	}
	return command, nil
}

// pairForeground enrolls a machine whose state volume holds no identity yet, as the runtime user so every file it
// writes belongs to hostd. The one-shot token goes through an owner-only file, never a command line.
func pairForeground(ctx context.Context, executable string, account *user.User, runtimeRoot string, config foregroundConfig, environ []string, stdout, stderr io.Writer) error {
	if config.token == "" {
		return foregroundRefusal("this machine is not enrolled: set PAPERBOAT_ENROLLMENT_CREDENTIAL to a token from pb machine add for the first start")
	}
	tokenPath := filepath.Join(runtimeRoot, "enrollment-token")
	file, err := os.OpenFile(tokenPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("staging the enrollment token failed: %w", err)
	}
	_, writeErr := file.WriteString(config.token)
	chownErr := file.Chown(foregroundUID, foregroundGID)
	defer os.Remove(tokenPath)
	if err := errors.Join(writeErr, chownErr, file.Close()); err != nil {
		return fmt.Errorf("staging the enrollment token failed: %w", err)
	}
	pairCtx, cancel := context.WithTimeout(ctx, foregroundPairLimit)
	defer cancel()
	command, err := runtimeCommand(pairCtx, executable, account, environ, stdout, stderr,
		"daemon", "__runtime-bootstrap", "--server", config.controlURL, "--enrollment-token-file", tokenPath, "--state-root", runtimeRoot)
	if err != nil {
		return err
	}
	if err := command.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.Exited() {
			// The enrollment printed and reported its own reason just above; an exit status alone says nothing.
			return foregroundRefusal("enrolling this machine failed: the reason is printed above")
		}
		if pairCtx.Err() != nil {
			err = pairCtx.Err() // killed by the stop or the pairing limit, before it could say anything
		}
		return fmt.Errorf("enrolling this machine failed (create a new token with pb machine add and restart): %w", err)
	}
	return nil
}

// superviseHostd runs hostd as the runtime user. A stop signal asks it to drain (SIGTERM, then SIGKILL after the
// limit) and exits 0; hostd ending by itself exits with its own status so the container restarts.
func superviseHostd(ctx context.Context, executable string, account *user.User, environ []string, stdout, stderr io.Writer) int {
	stop, cancel := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer cancel()
	// `pb service stop`/`start` flip hostd's owner flag and hostd exits to restart in the new mode (owner_park.go);
	// without a service manager this supervisor is the one that restarts it.
	ownerFlag := filepath.Join(foregroundState, "hostd", hostdproto.OwnerStoppedFile)
	for {
		parked := hostdproto.OwnerStoppedAt(ownerFlag)
		status, signalled := superviseHostdOnce(stop, executable, account, environ, stdout, stderr)
		if signalled || status == 0 || hostdproto.OwnerStoppedAt(ownerFlag) == parked {
			return status
		}
	}
}

func superviseHostdOnce(stop context.Context, executable string, account *user.User, environ []string, stdout, stderr io.Writer) (int, bool) {
	command, err := runtimeCommand(context.Background(), executable, account, environ, stdout, stderr, "daemon", "__runtime-hostd")
	if err == nil {
		err = command.Start()
	}
	if err != nil {
		reportForegroundStartFailure(stop, stderr, fmt.Errorf("starting the Paperboat service failed: %w", err))
		return foregroundExitConfig, false
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	select {
	case err := <-exited:
		return exitStatus(err), false
	case <-stop.Done():
	}
	_ = command.Process.Signal(syscall.SIGTERM)
	select {
	case <-exited:
	case <-time.After(foregroundStopLimit):
		_ = command.Process.Kill()
		<-exited
	}
	return 0, true
}

func exitStatus(err error) int {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		return exit.ExitCode()
	default:
		return 1
	}
}

// foregroundDirs is the supervisor's state directory (XDG_STATE_HOME, or ~/.local/state) and the parent of its
// sockets (XDG_RUNTIME_DIR, or that state) for the user whose environment it is.
func foregroundDirs(environ func(string) string) (state, run string, err error) {
	home := environ("HOME")
	if !filepath.IsAbs(home) || filepath.Clean(home) == "/" {
		// the home becomes the 0700 workspace: never "/"
		return "", "", foregroundRefusal("pb daemon --foreground needs HOME set to an absolute directory other than /")
	}
	stateBase := filepath.Join(home, ".local", "state")
	if base := environ("XDG_STATE_HOME"); filepath.IsAbs(base) {
		stateBase = base
	}
	state = filepath.Join(filepath.Clean(stateBase), "paperboat-container")
	run = filepath.Join(state, "run")
	if base := environ("XDG_RUNTIME_DIR"); filepath.IsAbs(base) {
		run = filepath.Join(filepath.Clean(base), "paperboat")
	}
	return state, run, nil
}

// applyUserForegroundLayout points the container layout at the invoking user: foregroundDirs, the home directory as
// the workspace, every directory owned by the user. It also declares the supervisor to its children (usermode.Env;
// user mode itself stays off for root, see usermode.Enabled).
func applyUserForegroundLayout(environ func(string) string) error {
	state, runBase, err := foregroundDirs(environ)
	if err != nil {
		return err
	}
	// XDG_STATE_HOME / XDG_RUNTIME_DIR are created into: an existing one must be the user's own directory, not a link
	// another user planted (a shared /tmp), as tailscaled refuses a state directory it does not own.
	for _, key := range []string{"XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		if base := environ(key); filepath.IsAbs(base) {
			if info, err := os.Lstat(base); err == nil && (!info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid())) {
				return foregroundRefusal(key + " " + base + " is not a directory this user owns; point it at one, or unset it")
			}
		}
	}
	// The home becomes the 0700 workspace it owns: never another user's (sudo keeping the caller's HOME).
	if info, err := os.Lstat(environ("HOME")); err == nil && info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return foregroundRefusal("HOME " + environ("HOME") + " belongs to another user; run pb daemon --foreground with that user's own HOME (sudo -H)")
	}
	foregroundUID, foregroundGID = os.Geteuid(), os.Getegid()
	foregroundRootUID, foregroundRootGID = foregroundUID, foregroundGID
	foregroundState, foregroundWorkspace = state, filepath.Clean(environ("HOME"))
	foregroundHostdDir, foregroundUpdatedDir = filepath.Join(runBase, "hostd"), filepath.Join(runBase, "updated")
	foregroundHost = filepath.Join(state, "host")
	// User mode first: statedir (the runtime root below) resolves the user-mode layout only once it is declared.
	if err := os.Setenv(usermode.Env, "1"); err != nil {
		return err
	}
	runtimeRoot, err := userForegroundRuntime(environ)
	if err != nil {
		return err
	}
	foregroundRuntime = runtimeRoot
	return nil
}

func userForegroundRuntime(environ func(string) string) (string, error) {
	runtimeRoot, err := helperconfig.DefaultStateRoot(environ)
	if err != nil {
		return "", err
	}
	if root := environ("PAPERBOAT_RUNTIME_STATE_ROOT"); filepath.IsAbs(root) {
		runtimeRoot = root
	}
	return filepath.Clean(runtimeRoot), nil
}

// foregroundGuardRestartMax bounds the wait before the container guard is started again.
var foregroundGuardRestartMax = 30 * time.Second

// foregroundGuardEUID is the supervisor's effective uid; tests replace it.
var foregroundGuardEUID = os.Geteuid

// startForegroundGuard runs the machine guard that systemd runs on a system install, in container mode, and starts
// it again when it stops: the local daemon dials it for local access (127.100.x.y listeners, page certificates).
// pb runs as root; a non-root container runs without local access (pb doctor says so). The returned channel closes
// once the guard has stopped after ctx ends.
func startForegroundGuard(ctx context.Context, executable, controlURL string, environ []string, stderr io.Writer) <-chan struct{} {
	done := make(chan struct{})
	if foregroundGuardEUID() != 0 {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		wait := time.Second
		for ctx.Err() == nil {
			started := time.Now()
			command := exec.Command(executable, "daemon", "machine-guard", "run", "--container", "--control-url", controlURL)
			command.Stdout, command.Stderr = stderr, stderr
			command.Env = foregroundEnvironment(environ, nil, "NOTIFY_SOCKET") // no enrollment credential
			if err := command.Start(); err != nil {
				fmt.Fprintln(stderr, "paperboat container: starting the machine guard failed:", err)
			} else {
				exited := make(chan struct{})
				go func() { _ = command.Wait(); close(exited) }()
				select {
				case <-exited:
				case <-ctx.Done():
					_ = command.Process.Signal(syscall.SIGTERM)
					select {
					case <-exited:
					case <-time.After(foregroundStopLimit):
						_ = command.Process.Kill()
						<-exited
					}
					return
				}
			}
			if time.Since(started) > time.Minute {
				wait = time.Second
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait = min(wait*2, foregroundGuardRestartMax)
		}
	}()
	return done
}
