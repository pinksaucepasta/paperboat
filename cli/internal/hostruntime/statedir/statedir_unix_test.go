//go:build linux || darwin

package statedir

import (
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
	for path, want := range map[string]os.FileMode{
		base: 0o755, RootDir(): 0o700, UserDir(): 0o700, ConfigDir(): 0o700, RuntimeDir(): 0o700, LogDir(): 0o700,
		run: 0o755, filepath.Dir(WorkSocket()): 0o755,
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
	for _, path := range []string{UserDir(), ConfigDir(), RuntimeDir(), LogDir(), filepath.Dir(WorkSocket())} {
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
	// ChownToUser re-owns what root created under user/, not beyond.
	if err := os.Chown(RootDir(), 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := WriteInstall(record); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(ConfigDir(), "credentials", "profile.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ChownToUser(file); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Dir(file), file} {
		if uid, _ := owner(path); uid != 4242 {
			t.Errorf("%s owned by %d after ChownToUser", path, uid)
		}
	}
	if err := ChownToUser(InstallFile()); err == nil {
		t.Fatal("ChownToUser accepted a path outside user/")
	}
}

func TestUserRelative(t *testing.T) {
	t.Cleanup(SetBaseForTest("/x/state", "/x/run"))
	for path, ok := range map[string]bool{
		"/x/state/user/config/config.json": true,
		"/x/state/user":                    false,
		"/x/state/root/install.json":       false,
		"/x/state/user/../root/a":          false,
		"relative":                         false,
	} {
		if _, err := userRelative(path); (err == nil) != ok {
			t.Errorf("userRelative(%q) error %v, want ok=%v", path, err, ok)
		}
	}
}

func TestChownToUserNoopWithoutRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("checks the non-root path")
	}
	t.Cleanup(SetBaseForTest("/nonexistent/state", "/nonexistent/run"))
	if err := ChownToUser("/somewhere/else"); err != nil {
		t.Fatalf("ChownToUser without root: %v", err)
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
