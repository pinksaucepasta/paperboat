//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/adrg/xdg"
	documentation "github.com/pinksaucepasta/paperboat/cli/internal/manpages"

	"github.com/pinksaucepasta/paperboat/cli/internal/agentskill"
	"github.com/pinksaucepasta/paperboat/cli/internal/envhook"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"github.com/pinksaucepasta/paperboat/cli/internal/userpaths"
)

// useUserHome makes home the account's own, its Downloads included.
func useUserHome(t *testing.T, home string) {
	t.Cleanup(xdg.Reload) // first, so it runs last: after t.Setenv put the process's own HOME back
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	xdg.Reload()
}

func TestCleanUserHomeRemovesTheHookAndAnEmptyInbox(t *testing.T) {
	home := shorttemp.Dir(t) // managedssh refuses a home below a group-writable folder (umask 0002 on CI)
	useUserHome(t, home)
	rc := filepath.Join(home, ".bashrc")
	if err := os.WriteFile(rc, []byte("export KEEP=1\neval \"$(pb env hook bash)\" "+envhook.Marker+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(inbox.DefaultBelow(home), "from-laptop"), 0o700); err != nil {
		t.Fatal(err)
	}
	if folders, _, err := agentskill.Sync(home, nil, true); err != nil || len(folders) != 1 {
		t.Fatalf("skill: %v, %v", folders, err)
	}
	if err := CleanUserHome(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".agents")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the skill for AI agents stayed: %v", err)
	}
	if data, _ := os.ReadFile(rc); string(data) != "export KEEP=1\n" {
		t.Fatalf("hook line not removed or other lines touched: %q", data)
	}
	if _, err := os.Lstat(inbox.DefaultBelow(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty Inbox kept: %v", err)
	}
}

// A root `pb uninstall` never opens a home, so the login user's own cleanup takes pb's files out of the account's
// configuration and cache folders and keeps the person's beside them.
func TestCleanUserHomeRemovesPaperboatsFilesFromTheAccountsFolders(t *testing.T) {
	home := shorttemp.Dir(t)
	useUserHome(t, home)
	t.Setenv("XDG_CACHE_HOME", "")
	previous := cleanupBrowserTrust
	t.Cleanup(func() { cleanupBrowserTrust = previous })
	cleanupBrowserTrust = func(context.Context) error { return nil }
	folders := userpaths.Folders()
	if len(folders) != 2 {
		t.Fatalf("folders = %v", folders)
	}
	for _, name := range []string{"menu.json", "replaces-machine.json", "console.password"} {
		for _, folder := range folders {
			if err := os.MkdirAll(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(folder, name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := CleanUserHome(); err != nil {
		t.Fatal(err)
	}
	for _, folder := range folders {
		entries, err := os.ReadDir(folder)
		if err != nil || len(entries) != 1 || entries[0].Name() != "console.password" {
			t.Errorf("%s holds %v (%v), want only the person's file", folder, entries, err)
		}
	}
}

// The ~/.ssh locks go with the login user's cleanup: a root `pb uninstall` never opens a home, so nothing else
// removes them (root on macOS, whose sudo keeps HOME, would fail on the owner check).
func TestCleanUserHomeRemovesTheSSHLocksAndOurAuthorizedKeysLine(t *testing.T) {
	home := shorttemp.Dir(t) // managedssh refuses a home below a group-writable folder (umask 0002 on CI)
	t.Setenv("HOME", home)
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	ca := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI" + strings.Repeat("A", 42) + "E"
	if _, err := managedssh.ReconcileAuthorizedKeys(home, uint32(os.Getuid()), []string{ca}, "pb:machine_1", true); err != nil {
		t.Fatal(err)
	}
	if err := CleanUserHome(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(home, ".ssh", "authorized_keys")); err != nil || len(data) != 0 {
		t.Fatalf("authorized_keys=%q error=%v, want Paperboat's line gone", data, err)
	}
	entries, err := os.ReadDir(filepath.Join(home, ".ssh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".lock") {
			t.Fatalf("%s left in ~/.ssh", entry.Name())
		}
	}
}

// A ~/.ssh others may list or write to, with a config others may read, never got anything from Paperboat and must not
// fail the uninstall (GitHub's macOS runner has it 0777); nor may one its owner cannot write to. One others may write to,
// or its owner cannot, that holds our lock is refused.
func TestCleanUserHomeWithAnOpenSSHDirectory(t *testing.T) {
	for _, test := range []struct {
		mode          os.FileMode
		lock, refused bool
	}{{mode: 0o755}, {mode: 0o755, lock: true}, {mode: 0o777}, {mode: 0o777, lock: true, refused: true},
		{mode: 0o500}, {mode: 0o500, lock: true, refused: true}} {
		if test.mode == 0o500 && os.Geteuid() == 0 {
			continue // root writes there
		}
		home := shorttemp.Dir(t)
		t.Setenv("HOME", home)
		directory := filepath.Join(home, ".ssh")
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "config"), []byte("Host example\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		want := 1 // the user's config
		if test.lock {
			if err := os.WriteFile(filepath.Join(directory, ".paperboat-config.lock"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if test.refused {
				want++
			}
		}
		if err := os.Chmod(directory, test.mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(directory, 0o700) })
		if err := CleanUserHome(); (err != nil) != test.refused {
			t.Fatalf("%+v: %v", test, err)
		}
		if entries, err := os.ReadDir(directory); err != nil || len(entries) != want {
			t.Fatalf("%+v: ~/.ssh holds %v after the cleanup, want %d (%v)", test, entries, want, err)
		}
	}
}

func TestCleanUserHomeKeepsAnInboxWithFiles(t *testing.T) {
	home := shorttemp.Dir(t) // managedssh refuses a home below a group-writable folder (umask 0002 on CI)
	useUserHome(t, home)
	file := filepath.Join(inbox.DefaultBelow(home), "report.pdf")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CleanUserHome(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("a received file was removed: %v", err)
	}
}

func TestCleanUserHomeRefusesALinkedHome(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", link)
	if err := CleanUserHome(); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("a linked home was cleaned: %v", err)
	}
}

func TestHomeCleanupSkipsAGoneLoginUser(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var notes []string
	clean := cleanHomeAsLoginUser(binary, func(note string) { notes = append(notes, note) })
	if err := clean(context.Background(), statedir.Install{LoginUser: "gone-user", UID: 424242, GID: 424242}); err != nil {
		t.Fatalf("a gone login user failed the uninstall: %v", err)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "no longer exists") {
		t.Fatalf("notes %q", notes)
	}
}

func TestRunAsLoginUserRunsTheHelperInTheHomeWithAFreshEnvironment(t *testing.T) {
	account, err := lookupLoginAccount(statedir.Install{LoginUser: mustCurrentUser(t), UID: os.Getuid(), GID: os.Getgid()})
	if err != nil {
		t.Skip("the test account is not in the account database:", err)
	}
	if info, err := os.Stat(account.home); err != nil || !info.IsDir() {
		t.Skip("the test account has no home directory")
	}
	out := filepath.Join(t.TempDir(), "seen")
	binary := filepath.Join(t.TempDir(), "pb")
	script := "#!/bin/sh\n{ pwd; echo \"HOME=$HOME\"; echo \"SECRET=$P5_TEST_SECRET\"; echo \"ARGS=$*\"; } > " + out + "\n"
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("P5_TEST_SECRET", "leaked")
	if err := runAsLoginUser(context.Background(), binary, statedir.Install{LoginUser: account.name, UID: int(account.uid), GID: int(account.gid)}, 10*time.Second, "daemon", "__userdir", "home-cleanup"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	home, _ := filepath.EvalSymlinks(account.home)
	if !strings.Contains(got, "HOME="+account.home+"\n") || !strings.Contains(got, "SECRET=\n") || !strings.Contains(got, "ARGS=daemon __userdir home-cleanup\n") || !(strings.HasPrefix(got, account.home+"\n") || strings.HasPrefix(got, home+"\n")) {
		t.Fatalf("helper ran with:\n%s", got)
	}
}

func mustCurrentUser(t *testing.T) string {
	t.Helper()
	account, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	return account.Username
}

func TestUninstallCleansTheHomeBeforeRemovingTheBinaryAndRemovesOnlyOurManuals(t *testing.T) {
	h, _ := testHost(t, "linux")
	installed(t, h)
	h.manDir = t.TempDir()
	if err := documentation.Install(h.manDir); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(h.manDir, "man1", "git.1")
	if err := os.WriteFile(other, []byte(".TH GIT 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var cleaned bool
	h.cleanHome = func(_ context.Context, record statedir.Install) error {
		if _, err := os.Stat(h.binary); err != nil {
			t.Error("home cleanup ran after the binary was removed")
		}
		cleaned = record.LoginUser == "alice"
		return nil
	}
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !cleaned {
		t.Fatal("the login user's home was not cleaned")
	}
	if _, err := os.Stat(filepath.Join(h.manDir, "man1", "pb.1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pb.1 left: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("another program's manual was removed: %v", err)
	}
}

// A refused home cleanup stops nothing else, and the error carries what the user deletes by hand.
func TestUninstallReportsARefusedHomeCleanupByHand(t *testing.T) {
	h, _ := testHost(t, "linux")
	installed(t, h)
	refused := errors.New("exit status 1")
	h.cleanHome = func(context.Context, statedir.Install) error { return refused }
	failure, ok := h.uninstall(t.Context()).(*HomeCleanupError)
	if !ok || !errors.Is(failure, refused) {
		t.Fatalf("uninstall = %#v, want only the home cleanup's failure", failure)
	}
	for _, want := range []string{"`paperboat-managed-ssh-v1:` from /home/alice/.ssh/authorized_keys", "from /home/alice/.ssh/config"} {
		if !strings.Contains(failure.ByHand, want) {
			t.Errorf("by hand: %q lacks %q", failure.ByHand, want)
		}
	}
	if _, err := os.Lstat(h.binary); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the binary stayed: %v", err)
	}
}

// The machine guard's local root in the account's browser stores (Linux NSS) goes with the home's other pb files; a
// failure is reported, never hidden.
func TestCleanUserHomeRemovesTheBrowserTrust(t *testing.T) {
	home := shorttemp.Dir(t)
	t.Setenv("HOME", home)
	previous := cleanupBrowserTrust
	t.Cleanup(func() { cleanupBrowserTrust = previous })
	calls := 0
	failure := errors.New("certutil: database locked")
	cleanupBrowserTrust = func(ctx context.Context) error {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Error("browser trust cleanup has no deadline")
		}
		return failure
	}
	if err := CleanUserHome(); !errors.Is(err, failure) || calls != 1 {
		t.Fatalf("CleanUserHome = %v after %d trust cleanups", err, calls)
	}
}

// The login user's own cleanup removes pb's unused managed SSH lock files (root's uninstall leaves the home alone).
func TestCleanUserHomeRemovesTheManagedSSHLocks(t *testing.T) {
	home := shorttemp.Dir(t)
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(home, ".ssh", ".paperboat-config.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CleanUserHome(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the managed SSH lock is still there: %v", err)
	}
}

// A container without root has no service binary and may have no account for its user id: the login user's uninstall
// steps run with the pb that uninstalls, in the recorded home. "missing" and "gone" failed the whole uninstall.
func TestLoginUserStepsWithoutRootUseThisPb(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("user mode is for a caller without root")
	}
	t.Setenv(usermode.Env, "1")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var ran []string
	old := execCommand
	t.Cleanup(func() { execCommand = old })
	execCommand = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		ran = append(ran, name+" "+strings.Join(args, " "))
		return exec.CommandContext(ctx, "true")
	}
	record := statedir.Install{LoginUser: "4711", UID: os.Geteuid(), GID: os.Getegid(), Home: t.TempDir()}
	host := unixHost{binary: filepath.Join(t.TempDir(), "paperboatd")}.withLoginUserSteps()
	if err := errors.Join(host.stopSessions(t.Context(), record), host.cleanHome(t.Context(), record)); err != nil {
		t.Fatal(err)
	}
	if want := []string{self + " daemon __sessions --stop", self + " daemon __userdir home-cleanup"}; !slices.Equal(ran, want) {
		t.Fatalf("ran %q, want %q", ran, want)
	}
}
