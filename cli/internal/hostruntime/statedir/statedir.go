// Package statedir is the one place that names Paperboat's machine state (one-service design, ARCH-SIMPLIFY 1.4).
//
// Layout under Base():
//
//	root/  root or SYSTEM only (0700): install.json (login user, control URL), update/, recipe-binding.json,
//	       systemenv-applied.json, offline (present = the host child is stopped by choice)
//	user/  owned by the login user (0700): config/ (was ~/.config/paperboat), runtime/ (was the runtime state
//	       root: identity, hostd, sessions), logs/
//
// Sockets live under RunDir(): admin.sock (served by paperboatd, any local account may connect, every operation is
// checked with kernel peer credentials) and user/pb.sock (the work socket, served by the host child as the login
// user). On Windows these are named pipes (AdminPipe, WorkPipe).
//
// A process started in user mode (a container run with --user, no root) is the login user itself: Base() is under
// its own state home and root/ is owned by it (usermode.TrustedOwner).
package statedir

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// baseOverride is for tests only (set with SetBaseForTest). Production paths are fixed; no environment variable
// selects them, so paperboatd never takes its state location from something the login user controls. A test binary
// (and only a test binary: localtestroot.Root checks testing.Testing) with PAPERBOAT_TEST_LOCAL_ROOT set keeps its
// state below that root.
var baseOverride, runOverride string

// Base is the machine state directory: /var/lib/paperboat, /Library/Application Support/Paperboat,
// %ProgramData%\Paperboat; in user mode the user's own state home + /paperboat (userBase).
func Base() string {
	if baseOverride == "" && localtestroot.Root() == "" && usermode.Enabled() {
		return userBase(os.Getenv)
	}
	return SystemBase()
}

// SystemBase is where a system install keeps its state, whatever user mode says: an account cannot move it away
// with PAPERBOAT_USER_MODE (the operator gate looks here).
func SystemBase() string {
	if baseOverride != "" {
		return baseOverride
	}
	if root := localtestroot.Root(); root != "" {
		return filepath.Join(root, "statedir")
	}
	return platformBase()
}

// userBase is user mode's persistent state: $XDG_STATE_HOME/paperboat (absolute only), else
// ~/.local/state/paperboat, as the container supervisor's foregroundDirs picks its state home (the container image
// sets XDG_STATE_HOME to its state volume). pb daemon --foreground refuses a HOME that is not absolute before any
// child runs, so the last case is a process outside that supervisor.
func userBase(environ func(string) string) string {
	if base := environ("XDG_STATE_HOME"); filepath.IsAbs(base) {
		return filepath.Join(filepath.Clean(base), "paperboat")
	}
	if home := environ("HOME"); filepath.IsAbs(home) && filepath.Clean(home) != "/" {
		return filepath.Join(filepath.Clean(home), ".local", "state", "paperboat")
	}
	return filepath.Join(usermode.RuntimeDir(), "paperboat")
}

// RunDir holds the sockets: /run/paperboat (Linux), /var/run/paperboat (macOS); unused on Windows (pipes).
func RunDir() string {
	if runOverride != "" {
		return runOverride
	}
	if root := localtestroot.Root(); root != "" {
		return filepath.Join(root, "statedir-run")
	}
	if usermode.Enabled() {
		return filepath.Join(Base(), "run")
	}
	return platformRun()
}

func RootDir() string    { return filepath.Join(Base(), "root") }
func UserDir() string    { return filepath.Join(Base(), "user") }
func ConfigDir() string  { return filepath.Join(UserDir(), "config") }
func RuntimeDir() string { return filepath.Join(UserDir(), "runtime") }
func LogDir() string     { return filepath.Join(UserDir(), "logs") }
func CacheDir() string   { return filepath.Join(UserDir(), "cache") } // rebuildable; each writer creates its own subdirectory
func UpdateDir() string  { return filepath.Join(RootDir(), "update") }

// InstallFile is root/install.json.
func InstallFile() string { return filepath.Join(RootDir(), "install.json") }

// RecipeBindingFile is root/recipe-binding.json, written only by paperboatd on an administrator's request.
func RecipeBindingFile() string { return filepath.Join(RootDir(), "recipe-binding.json") }

// SystemEnvAppliedFile records the machine-wide ENV paperboatd applied, so it can remove exactly that.
func SystemEnvAppliedFile() string { return filepath.Join(RootDir(), "systemenv-applied.json") }

// RouteFile is the rollout route (pb config set route) that root processes' own requests carry. They never read
// user/ (AMENDMENT 1 B8), so the login user's config cannot be their source: `pb config set route` tells paperboatd
// (OpSetRoute), which writes this file.
func RouteFile() string { return filepath.Join(RootDir(), "route") }

// RootRoute is that route, read per request so a change applies without a restart; unreadable or absent means none.
func RootRoute() string {
	data, err := os.ReadFile(RouteFile())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// OfflineFile present means the login user chose to go offline (pb service stop): paperboatd keeps running but
// does not start the host child.
func OfflineFile() string { return filepath.Join(RootDir(), "offline") }

// InstallPendingFile marks a pb install that has begun replacing files and has neither committed nor undone itself
// (hostinstall.RecoverInterrupted); an update that swaps pb supersedes it.
func InstallPendingFile() string { return filepath.Join(RootDir(), "install.pending") }

// RestartingFile is root/restarting: the installer writes it just before it restarts paperboatd's unit over a running
// install, so the stopping paperboatd leaves its host child to hand over to the next one's.
func RestartingFile() string { return filepath.Join(RootDir(), "restarting") }

// AdminSocket is paperboatd's socket (Unix). Windows uses AdminPipe.
func AdminSocket() string { return filepath.Join(RunDir(), "admin.sock") }

// WorkSocket is the host child's local API socket (Unix). Windows uses WorkPipe.
func WorkSocket() string { return filepath.Join(RunDir(), "user", "pb.sock") }

// AdminPipe is paperboatd's pipe (Windows). A test binary with a test root (localtestroot, as localapi's work pipe)
// gets its own name, so no test dials an installed paperboatd.
func AdminPipe() string {
	if root := localtestroot.Root(); root != "" {
		digest := sha256.Sum256([]byte(root))
		return `\\.\pipe\paperboat-admin-test-` + hex.EncodeToString(digest[:12])
	}
	return `\\.\pipe\paperboat-admin`
}

// WorkPipe is the host child's work pipe for the login user ownerSID (Windows), one name per account like the
// daemon's pipe (daemonrpc), so a pipe another account created first never holds the login user's name.
func WorkPipe(ownerSID string) string { return `\\.\pipe\paperboat-` + ownerSID }

// Install is the root-owned install record: the only source of the login user and control URL for paperboatd.
type Install struct {
	LoginUser  string    `json:"login_user"`
	UID        int       `json:"uid"`           // Unix; -1 on Windows
	GID        int       `json:"gid"`           // Unix; -1 on Windows
	SID        string    `json:"sid,omitempty"` // Windows
	Home       string    `json:"home"`
	ControlURL string    `json:"control_url"`
	Path       string    `json:"path,omitempty"` // Unix: the login user's PATH at pb install; the children's PATH starts with it
	Version    string    `json:"version"`
	Installed  time.Time `json:"installed_at"`
	// NoMenuBar: pb install --no-menu-bar; paperboatd then keeps the menu bar app off this computer (EnsureTray).
	NoMenuBar bool `json:"no_menu_bar,omitempty"`
}

var ErrNotInstalled = errors.New("paperboat is not installed on this computer")

// ReadInstall reads root/install.json. It refuses a record a non-trusted account could have written (checked in
// readTrusted per platform: owner root/SYSTEM, not writable by group/others, no symlink).
func ReadInstall() (Install, error) {
	data, err := readTrusted(InstallFile(), 64<<10)
	if errors.Is(err, os.ErrNotExist) {
		return Install{}, ErrNotInstalled
	}
	if err != nil {
		return Install{}, err
	}
	return DecodeInstall(data)
}

// DecodeInstall parses and checks an install record's bytes (ReadInstall after its trusted read).
func DecodeInstall(data []byte) (Install, error) {
	var record Install
	if err := json.Unmarshal(data, &record); err != nil {
		return Install{}, fmt.Errorf("reading the install record: %w", err)
	}
	if record.LoginUser == "" {
		return Install{}, fmt.Errorf("the install record names no login user")
	}
	if err := checkIdentity(record, runtime.GOOS, usermode.Enabled()); err != nil {
		return Install{}, err
	}
	return record, nil
}

// checkIdentity refuses an install record whose account ids do not fit its login user, so a record never widens a
// named account to root (old service validEnrolledIdentity): on Unix only root has uid 0 and a named account has
// positive ids; on Windows the ids are -1 and the account is its SID. In user mode the record is the process's own
// account, and a --user N container's group is 0.
func checkIdentity(record Install, goos string, userMode bool) error {
	if goos == "windows" {
		if record.UID != -1 || record.GID != -1 || record.SID == "" {
			return fmt.Errorf("the install record has no Windows account (SID) for %s", record.LoginUser)
		}
		return nil
	}
	if record.UID == 0 || record.GID == 0 && !userMode {
		if record.UID != 0 || record.GID != 0 || record.LoginUser != "root" {
			return fmt.Errorf("the install record gives %s the root account id", record.LoginUser)
		}
		return nil
	}
	if record.UID < 0 || record.GID < 0 || record.LoginUser == "root" {
		return fmt.Errorf("the install record has no valid account id for %s", record.LoginUser)
	}
	return nil
}

// Installed reports whether Paperboat is installed. Root (an elevated process on Windows) reads the install
// record; another account cannot read root/ (root only), so it sees whether the installer created root/.
func Installed() (bool, error) {
	var err error
	if Privileged() {
		_, err = ReadInstall()
	} else {
		_, err = os.Lstat(RootDir())
	}
	if errors.Is(err, ErrNotInstalled) || errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// WriteInstall writes root/install.json atomically (root/SYSTEM only).
func WriteInstall(record Install) error {
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	return writeTrusted(InstallFile(), data)
}

// SetBaseForTest points Base() and RunDir() at temporary directories and returns a restore function.
func SetBaseForTest(base, run string) (restore func()) {
	oldBase, oldRun := baseOverride, runOverride
	baseOverride, runOverride = base, run
	return func() { baseOverride, runOverride = oldBase, oldRun }
}
