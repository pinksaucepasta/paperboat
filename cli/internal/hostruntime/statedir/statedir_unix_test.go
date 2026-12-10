//go:build linux || darwin

package statedir

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// userModeLayout points the state at temporary directories in user mode (the process is its own login user).
func userModeLayout(t *testing.T) (base, run string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("user mode needs a non-root account")
	}
	t.Setenv(usermode.Env, "1")
	dir := t.TempDir()
	base, run = filepath.Join(dir, "state"), filepath.Join(dir, "run")
	t.Cleanup(SetBaseForTest(base, run))
	return base, run
}

func selfRecord() Install {
	return Install{LoginUser: "me", UID: os.Getuid(), GID: os.Getgid(), Installed: time.Now()}
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is not a directory", path)
	}
	return info.Mode().Perm()
}

func TestEnsureCreatesLayout(t *testing.T) {
	base, run := userModeLayout(t)
	if err := Ensure(selfRecord()); err != nil {
		t.Fatal(err)
	}
	// Ensure (root's part) leaves user/ empty; UserDirEnsure (the login user's part) fills it.
	if entries, err := os.ReadDir(UserDir()); err != nil || len(entries) != 0 {
		t.Fatalf("Ensure wrote inside user/: %v %v", entries, err)
	}
	if err := UserDirEnsure(); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{
		base: 0o755, RootDir(): 0o700, UserDir(): 0o700, ConfigDir(): 0o700, RuntimeDir(): 0o700, LogDir(): 0o700,
		run: 0o755, filepath.Dir(WorkSocket()): 0o700,
	} {
		if got := mode(t, path); got != want {
			t.Errorf("%s mode %o, want %o", path, got, want)
		}
	}
	// Idempotent, and it repairs modes.
	if err := os.Chmod(RootDir(), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(selfRecord()); err != nil {
		t.Fatal(err)
	}
	if got := mode(t, RootDir()); got != 0o700 {
		t.Fatalf("root/ mode %o after repair", got)
	}
}

func TestEnsureRefusesLinks(t *testing.T) {
	for _, target := range []string{"user", "root", "user/config"} {
		t.Run(target, func(t *testing.T) {
			base, _ := userModeLayout(t)
			elsewhere := t.TempDir()
			path := filepath.Join(base, target)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, path); err != nil {
				t.Fatal(err)
			}
			err := Ensure(selfRecord())
			if err == nil {
				err = UserDirEnsure()
			}
			if err == nil || !strings.Contains(err.Error(), "not a directory") {
				t.Fatalf("Ensure followed a link at %s: %v", target, err)
			}
			if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
				t.Fatalf("Ensure wrote through the link: %v", entries)
			}
		})
	}
}

func TestEnsureRefusesFileInPlace(t *testing.T) {
	base, _ := userModeLayout(t)
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "user"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(selfRecord()); err == nil {
		t.Fatal("Ensure accepted a file in place of user/")
	}
}

func TestEnsureNeedsLoginUser(t *testing.T) {
	userModeLayout(t)
	if err := Ensure(Install{}); err == nil {
		t.Fatal("Ensure accepted a record without a login user")
	}
}

// As root: user/ goes to the login user, root/ stays root's, and a directory another account owns is refused.
func TestEnsureOwnershipAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(SetBaseForTest(filepath.Join(dir, "state"), filepath.Join(dir, "run")))
	record := Install{LoginUser: "someone", UID: 4242, GID: 4243}
	if err := Ensure(record); err != nil {
		t.Fatal(err)
	}
	owner := func(path string) (uint32, uint32) {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		stat := info.Sys().(*syscall.Stat_t)
		return stat.Uid, stat.Gid
	}
	for _, path := range []string{UserDir(), filepath.Dir(WorkSocket())} {
		if uid, gid := owner(path); uid != 4242 || gid != 4243 {
			t.Errorf("%s owned by %d:%d", path, uid, gid)
		}
	}
	for _, path := range []string{Base(), RootDir(), RunDir()} {
		if uid, _ := owner(path); uid != 0 {
			t.Errorf("%s owned by %d", path, uid)
		}
	}
	// Another account's directory in place of root/ is refused, not taken over.
	if err := os.Remove(RootDir()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(RootDir(), 5555, 5555); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(record); err == nil || !strings.Contains(err.Error(), "another account") {
		t.Fatalf("Ensure took over a foreign root/: %v", err)
	}
	if uid, _ := owner(RootDir()); uid != 5555 {
		t.Fatalf("foreign root/ was re-owned to %d", uid)
	}
	// RemoveTreeOnDevice removes the tree by descriptor and never through a link or a hard link: the files they
	// point at stay.
	outside := filepath.Join(dir, "outside")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(UserDir(), "config", "credentials", "profile.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(UserDir(), "config", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(UserDir(), "config", "hardlink")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTreeOnDevice(context.Background(), UserDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(UserDir()); !os.IsNotExist(err) {
		t.Fatalf("user/ is still there: %v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("the file a link pointed at was removed: %v", err)
	}
}

func TestUserDirWipeKeepsOnlyWhatIsAsked(t *testing.T) {
	userModeLayout(t)
	if err := Ensure(selfRecord()); err != nil {
		t.Fatal(err)
	}
	if err := UserDirEnsure(); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "keep-me")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(rel string) {
		path := filepath.Join(UserDir(), rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("config/config.json")
	write("config/credentials/profile.json")
	write("config/recipe-key.json")
	write("runtime/machine-identity.json")
	write("logs/daemon.log")
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(UserDir(), "runtime", "link")); err != nil {
		t.Fatal(err)
	}
	if err := UserDirWipe(SignInPaths()...); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"config/config.json", "config/credentials/profile.json"} {
		if _, err := os.Stat(filepath.Join(UserDir(), rel)); err != nil {
			t.Errorf("%s was not kept: %v", rel, err)
		}
	}
	for _, rel := range []string{"config/recipe-key.json", "runtime/machine-identity.json", "logs/daemon.log", "runtime/link"} {
		if _, err := os.Lstat(filepath.Join(UserDir(), rel)); !os.IsNotExist(err) {
			t.Errorf("%s survived the wipe: %v", rel, err)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("the wipe followed a link: %v", err)
	}
	for _, dir := range []string{ConfigDir(), RuntimeDir(), LogDir()} {
		if mode(t, dir) != 0o700 {
			t.Errorf("%s not re-created", dir)
		}
	}
	if err := UserDirWipe(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(UserDir(), "config", "config.json")); !os.IsNotExist(err) {
		t.Fatal("a full wipe kept the config")
	}
	if err := UserDirWipe("../root"); err == nil {
		t.Fatal("UserDirWipe accepted a kept path outside user/")
	}
}

// A kept path behind a link is reported, and nothing behind the link is touched.
func TestUserDirWipeRefusesAKeptPathBehindALink(t *testing.T) {
	userModeLayout(t)
	if err := Ensure(selfRecord()); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "config.json"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, ConfigDir()); err != nil {
		t.Fatal(err)
	}
	if err := UserDirWipe(SignInPaths()...); err == nil {
		t.Fatal("UserDirWipe kept a path behind a link without an error")
	}
	if _, err := os.Stat(filepath.Join(outside, "config.json")); err != nil {
		t.Fatalf("the wipe went through the link: %v", err)
	}
}

// A record that gives a named account uid 0 is refused: sudo pb X would otherwise stay root.
func TestReadInstallRefusesRootIDForAnotherUser(t *testing.T) {
	userModeLayout(t)
	if err := Ensure(selfRecord()); err != nil {
		t.Fatal(err)
	}
	writeRecord(t, Install{LoginUser: "alice", UID: 0, GID: 0})
	if _, err := ReadInstall(); err == nil {
		t.Fatal("ReadInstall accepted uid 0 for alice")
	}
}

func TestBecomeLoginUserWithoutRootDoesNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("checks the non-root path")
	}
	t.Cleanup(SetBaseForTest("/nonexistent/state", "/nonexistent/run"))
	if err := BecomeLoginUser(); err != nil {
		t.Fatal(err)
	}
}

func writeRecord(t *testing.T, record Install) {
	t.Helper()
	if err := WriteInstall(record); err != nil {
		t.Fatal(err)
	}
}

func TestReadInstallRoundTrip(t *testing.T) {
	userModeLayout(t)
	if err := Ensure(selfRecord()); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadInstall(); err != ErrNotInstalled {
		t.Fatalf("missing record: %v", err)
	}
	writeRecord(t, selfRecord())
	got, err := ReadInstall()
	if err != nil || got.LoginUser != "me" || got.UID != os.Getuid() {
		t.Fatalf("ReadInstall = %+v, %v", got, err)
	}
}

func TestReadTrustedRefusesUntrustedFiles(t *testing.T) {
	cases := map[string]func(t *testing.T){
		"symlink": func(t *testing.T) {
			real := filepath.Join(t.TempDir(), "real.json")
			data, _ := json.Marshal(selfRecord())
			if err := os.WriteFile(real, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, InstallFile()); err != nil {
				t.Fatal(err)
			}
		},
		"group writable": func(t *testing.T) {
			writeRecord(t, selfRecord())
			if err := os.Chmod(InstallFile(), 0o620); err != nil {
				t.Fatal(err)
			}
		},
		"directory writable by others": func(t *testing.T) {
			writeRecord(t, selfRecord())
			if err := os.Chmod(RootDir(), 0o777); err != nil {
				t.Fatal(err)
			}
		},
		"fifo": func(t *testing.T) {
			if err := syscall.Mkfifo(InstallFile(), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"directory": func(t *testing.T) {
			if err := os.Mkdir(InstallFile(), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"too large": func(t *testing.T) {
			if err := os.WriteFile(InstallFile(), make([]byte, 65<<10), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			userModeLayout(t)
			if err := Ensure(selfRecord()); err != nil {
				t.Fatal(err)
			}
			setup(t)
			done := make(chan error, 1)
			go func() { _, err := ReadInstall(); done <- err }()
			select {
			case err := <-done:
				if err == nil || err == ErrNotInstalled {
					t.Fatalf("ReadInstall accepted it: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("ReadInstall blocked")
			}
		})
	}
}

// Root files: only under root/, written as the process's own account in user mode (a container with --user N),
// read back through the trusted checks.
func TestRootFilesInUserMode(t *testing.T) {
	userModeLayout(t)
	if err := Ensure(selfRecord()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(UpdateDir(), "pending.json")
	if err := WriteRootFile(path, []byte(`{"v":1}`)); err != nil {
		t.Fatalf("WriteRootFile in user mode: %v", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if stat := info.Sys().(*syscall.Stat_t); int(stat.Uid) != os.Geteuid() || info.Mode().Perm() != 0o600 {
		t.Fatalf("root file owner %d mode %o", stat.Uid, info.Mode().Perm())
	}
	data, err := ReadRootFile(path, 1<<10)
	if err != nil || string(data) != `{"v":1}` {
		t.Fatalf("ReadRootFile = %q, %v", data, err)
	}
	for _, outside := range []string{filepath.Join(UserDir(), "x.json"), RootDir(), filepath.Join(RootDir(), "..", "user", "x"), "relative.json"} {
		if err := WriteRootFile(outside, nil); err == nil {
			t.Errorf("WriteRootFile accepted %q", outside)
		}
		if _, err := ReadRootFile(outside, 1); err == nil {
			t.Errorf("ReadRootFile accepted %q", outside)
		}
	}
}

// A non-root CLI cannot read root/install.json; it sees Paperboat installed once the installer made root/.
func TestInstalledAsNonRootChecksRootDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads the install record")
	}
	t.Cleanup(SetBaseForTest(t.TempDir(), t.TempDir()))
	if installed, err := Installed(); err != nil || installed {
		t.Fatalf("fresh: installed=%t err=%v", installed, err)
	}
	if err := os.Mkdir(RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if installed, err := Installed(); err != nil || !installed {
		t.Fatalf("after install: installed=%t err=%v", installed, err)
	}
}

// Mutation: SystemBase following user mode lets PAPERBOAT_USER_MODE=1 hide a system install from the operator gate.
func TestSystemBaseIgnoresUserMode(t *testing.T) {
	t.Setenv("PAPERBOAT_TEST_LOCAL_ROOT", "")
	t.Setenv(usermode.Env, "1")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if got := SystemBase(); got != platformBase() {
		t.Fatalf("SystemBase() = %q in user mode, want %q", got, platformBase())
	}
	if os.Geteuid() != 0 && Base() == platformBase() {
		t.Fatal("Base() ignored user mode") // root never runs in user mode
	}
}
