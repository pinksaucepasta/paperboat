//go:build linux || darwin

package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostservice"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

func currentAccountName() (string, error) {
	account, err := user.Current()
	if err != nil {
		return "", err
	}
	return account.Username, nil
}

// As root the child gets the account's uid, gid and every supplementary group (setgroups is not skipped), in its
// own session; a non-root paperboatd runs the child as itself with no credential switch.
func TestChildSysProcAttrDropsTheFullIdentity(t *testing.T) {
	account := childAccount{Name: "alice", UID: 1000, GID: 1000, Groups: []uint32{1000, 27, 998}, Home: "/home/alice", Shell: "/bin/bash"}
	attr := childSysProcAttr(account, true)
	if !attr.Setsid || attr.Credential == nil {
		t.Fatalf("attr = %+v", attr)
	}
	credential := attr.Credential
	if credential.Uid != 1000 || credential.Gid != 1000 || credential.NoSetGroups || len(credential.Groups) != 3 || credential.Groups[1] != 27 || credential.Groups[2] != 998 {
		t.Fatalf("credential = %+v; want uid/gid 1000 with groups 1000,27,998 and setgroups", credential)
	}
	account.Groups[1] = 4
	if credential.Groups[1] != 27 {
		t.Fatal("the credential shares the account's group slice")
	}
	if attr := childSysProcAttr(account, false); attr.Credential != nil || !attr.Setsid {
		t.Fatalf("user-mode attr = %+v", attr)
	}
}

// The account's groups come from the account database, the primary group first.
func TestLookupChildAccountReadsGroups(t *testing.T) {
	current, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	account, err := lookupChildAccount(statedir.Install{LoginUser: current.Username, UID: -1})
	if err != nil {
		t.Skip("account database unavailable:", err)
	}
	if len(account.Groups) == 0 || account.Groups[0] != account.GID || account.Shell == "" {
		t.Fatalf("account = %+v", account)
	}
	if _, err := lookupChildAccount(statedir.Install{LoginUser: current.Username, UID: int(account.UID) + 1}); err == nil {
		t.Fatal("a login user whose uid changed was accepted")
	}
}

// The child's environment is built fresh from the account record: none of paperboatd's own variables (sudo, the
// enrollment credential, the unit's) reach it.
func TestChildEnvironmentIsFresh(t *testing.T) {
	t.Setenv("SUDO_USER", "root")
	t.Setenv("PAPERBOAT_ENROLLMENT_CREDENTIAL", "pbe_secret")
	t.Setenv("LD_PRELOAD", "/tmp/evil.so")
	t.Setenv("PAPERBOAT_NO_PROXY", "api.example.test") // proxy policy stays the administrator's (L10: no exemption of ours)
	account := childAccount{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/zsh"}
	record := statedir.Install{LoginUser: "alice", ControlURL: "https://control.example"}
	environment := childEnvironment(account, record, false, "en_US.UTF-8", map[string]string{hostservice.SupervisorFDEnv: "3"})
	joined := strings.Join(environment, "\n")
	for _, forbidden := range []string{"SUDO_USER", "PAPERBOAT_ENROLLMENT_CREDENTIAL", "LD_PRELOAD", "pbe_secret", "PROXY", usermode.Env} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("environment carries %s:\n%s", forbidden, joined)
		}
	}
	for _, want := range []string{"HOME=/home/alice", "USER=alice", "LOGNAME=alice", "SHELL=/bin/zsh", "PATH=" + defaultChildPath(),
		"PAPERBOAT_CONTROL_URL=https://control.example", "PAPERBOAT_LOGIN_USER=alice", "LANG=en_US.UTF-8", "PAPERBOAT_SUPERVISOR_FD=3", SupervisedEnv + "=1"} {
		if !strings.Contains("\n"+joined+"\n", "\n"+want+"\n") {
			t.Fatalf("environment lacks %s:\n%s", want, joined)
		}
	}
	if user := childEnvironment(account, record, true, "", nil); !strings.Contains(strings.Join(user, "\n"), usermode.Env+"=1") {
		t.Fatal("a user-mode child does not resolve user-mode state")
	}
}

// User mode places state and sockets by XDG_STATE_HOME, XDG_RUNTIME_DIR and TMPDIR (statedir.userBase,
// usermode.RuntimeDir): a child without them resolved another Base than its paperboatd. A root paperboatd passes none.
func TestUserModeChildrenKeepTheStateAndRuntimeDirectories(t *testing.T) {
	values := map[string]string{"XDG_STATE_HOME": "/data/state", "XDG_RUNTIME_DIR": "/data/run", "TMPDIR": "/data/tmp"}
	for name, value := range values {
		t.Setenv(name, value)
	}
	account := childAccount{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/sh"}
	record := statedir.Install{LoginUser: "alice", ControlURL: "https://control.example"}
	user := "\n" + strings.Join(childEnvironment(account, record, true, "", nil), "\n") + "\n"
	root := strings.Join(childEnvironment(account, record, false, "", nil), "\n")
	for name, value := range values {
		if !strings.Contains(user, "\n"+name+"="+value+"\n") {
			t.Fatalf("a user-mode child lacks %s=%s:%s", name, value, user)
		}
		if strings.Contains(root, name+"=") {
			t.Fatalf("a root paperboatd's child got %s:\n%s", name, root)
		}
	}
	t.Setenv("XDG_STATE_HOME", "relative")
	if strings.Contains(strings.Join(childEnvironment(account, record, true, "", nil), "\n"), "XDG_STATE_HOME=") {
		t.Fatal("a relative XDG_STATE_HOME was passed on")
	}
}

type recordingApplier struct {
	mu    sync.Mutex
	modes []string
}

func (a *recordingApplier) Apply(_ context.Context, mode string) error {
	a.mu.Lock()
	a.modes = append(a.modes, mode)
	a.mu.Unlock()
	return nil
}
func (a *recordingApplier) Close(context.Context) error { return nil }

// The host child's pipe carries the "ready" line (split across writes too); closing the child's end ends the read.
func TestHostPipeCarriesReady(t *testing.T) {
	parent, child, err := hostservice.NewChannel()
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	childConn, err := net.FileConn(child)
	child.Close()
	if err != nil {
		t.Fatal(err)
	}
	platform := &unixPlatform{stderr: io.Discard}
	host := &unixHost{channel: parent, ready: make(chan struct{}), done: make(chan struct{})}
	finished := make(chan struct{})
	go func() { platform.readChannel(host); close(finished) }()
	for _, part := range []string{"not ready\n", "rea", "dy\n"} {
		if _, err := childConn.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
		if part == "not ready\n" {
			time.Sleep(50 * time.Millisecond)
			select {
			case <-host.Ready():
				t.Fatal("another line counted as ready")
			default:
			}
		}
	}
	select {
	case <-host.Ready():
	case <-time.After(5 * time.Second):
		t.Fatal("the ready line was not seen")
	}
	childConn.Close()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the pipe read did not end at EOF")
	}
}

// OpKeepAwake reaches the absorbed applier: keep_awake on, allow_sleep off; user mode answers unavailable.
func TestKeepAwakeOpDrivesTheApplier(t *testing.T) {
	applier := &recordingApplier{}
	platform := &unixPlatform{root: true, keepAwake: applier}
	d := newPaperboatd(platform, statedir.Install{LoginUser: "alice"}, io.Discard, io.Discard)
	if err := d.KeepAwake(context.Background(), adminapi.KeepAwakeArgs{On: true}); err != nil {
		t.Fatal(err)
	}
	if err := d.KeepAwake(context.Background(), adminapi.KeepAwakeArgs{On: false}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(applier.modes, ",") != hostservice.KeepAwake+","+hostservice.AllowSleep {
		t.Fatalf("applier saw %q", applier.modes)
	}
	user := newPaperboatd(&unixPlatform{root: false}, statedir.Install{LoginUser: "alice"}, io.Discard, io.Discard)
	if err := user.KeepAwake(context.Background(), adminapi.KeepAwakeArgs{On: true}); err == nil {
		t.Fatal("keep-awake in user mode was accepted")
	}
	if err := d.SSHAuthorizedKeys(context.Background(), adminapi.SSHAuthorizedKeysArgs{Signed: "header.claims.signature"}); err != errNoSSHKeys {
		t.Fatalf("authorized keys on Unix: %v", err)
	}
}

// Without an install record a system install refuses; a start without a service manager records the starting
// account and the control URL from its own environment.
func TestReadOrCreateInstall(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Setenv(usermode.Env, "1") // declared first: statedir resolves user mode only once it is set (P1)
	}
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	environ := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}
	home := t.TempDir()
	if _, err := readOrCreateInstall(false, environ(nil)); err == nil || !strings.Contains(err.Error(), "run the installer") {
		t.Fatalf("system install without a record: %v", err)
	}
	if _, err := readOrCreateInstall(true, environ(map[string]string{"HOME": home, ControlURLEnv: "http://plain.example"})); err == nil {
		t.Fatal("an http control URL was recorded")
	}
	record, err := readOrCreateInstall(true, environ(map[string]string{"HOME": home, "USER": "someone", ControlURLEnv: "https://control.example/"}))
	if err != nil {
		t.Fatal(err)
	}
	if record.UID != os.Geteuid() || record.GID != os.Getegid() || record.ControlURL != "https://control.example" || record.LoginUser == "" {
		t.Fatalf("record = %+v", record)
	}
	read, err := statedir.ReadInstall()
	if err != nil || read.LoginUser != record.LoginUser || read.ControlURL != record.ControlURL {
		t.Fatalf("read back %+v, %v", read, err)
	}
	again, err := readOrCreateInstall(true, environ(map[string]string{"HOME": home, ControlURLEnv: "https://other.example"}))
	if err != nil || again.ControlURL != "https://control.example" {
		t.Fatalf("an existing record was replaced from the environment: %+v, %v", again, err)
	}
}

// The enrollment credential becomes the host child's stdin JSON, never part of its environment.
func TestEnrollmentFromEnvironment(t *testing.T) {
	if data := enrollmentFromEnvironment(func(string) string { return "" }); data != nil {
		t.Fatalf("enrollment without a credential: %q", data)
	}
	data := enrollmentFromEnvironment(func(key string) string {
		return map[string]string{"PAPERBOAT_ENROLLMENT_CREDENTIAL": " pbe_x ", "PAPERBOAT_MACHINE_ID": "m_1"}[key]
	})
	var got HostEnrollment
	if err := json.Unmarshal(data, &got); err != nil || got.Credential != "pbe_x" || got.MachineID != "m_1" {
		t.Fatalf("enrollment = %s (%+v, %v)", data, got, err)
	}
}

// PrepareDirs makes the root side and the user side as plain directories and refuses a link planted in place of
// user/ instead of following it.
func TestPrepareDirsRefusesALinkedUserDir(t *testing.T) {
	base, run := t.TempDir(), t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(base, run))
	platform := &unixPlatform{root: false}
	record := statedir.Install{LoginUser: "me", UID: os.Geteuid(), GID: os.Getegid()}
	if err := platform.PrepareDirs(record); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{statedir.RootDir(), statedir.UserDir(), statedir.RunDir() + "/user"} {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			t.Fatalf("%s: %v", dir, err)
		}
	}
	if info, _ := os.Lstat(statedir.UserDir()); info.Mode().Perm() != 0o700 {
		t.Fatalf("user/ mode %v", info.Mode().Perm())
	}
	target := t.TempDir()
	if err := os.Remove(statedir.UserDir()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, statedir.UserDir()); err != nil {
		t.Fatal(err)
	}
	if err := platform.PrepareDirs(record); err == nil {
		t.Fatal("a link in place of user/ was accepted")
	}
}

// Set-user stops both children, hands user/ over, records the account, prepares its directories and starts again.
func TestPaperboatdSetUserOrder(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Setenv(usermode.Env, "1")
	}
	platform := &fakePlatform{root: true}
	d := testPaperboatd(t, platform)
	current, err := currentAccountName()
	if err != nil {
		t.Skip("no account name:", err)
	}
	if os.Geteuid() == 0 {
		current = "nobody" // root is never the login user
	}
	d.record.UID = 4242 // never the test's own account, so set-user to it is a change
	previous := d.LoginUser()
	want := []string{"stop-sessions", "park", "prepare", "userdir ensure", "start-sessions"}
	run := func(name string, wantCalls []string, wantErr bool) {
		t.Helper()
		platform.clearCalls()
		if err := d.SetUser(context.Background(), adminapi.SetUserArgs{User: current}); (err != nil) != wantErr {
			t.Fatalf("%s: set-user error = %v", name, err)
		}
		if calls, _, _ := platform.snapshot(); strings.Join(calls, ",") != strings.Join(wantCalls, ",") {
			t.Fatalf("%s: set-user ran %q; want %q", name, calls, wantCalls)
		}
	}
	// Parking fails: the record still names the previous account, which gets its directories and sessions back.
	platform.parkErr = errors.New("rename failed")
	run("park fails", want, true)
	platform.parkErr = nil
	// The new record cannot be written (a full disk): the parked trees go back before the old account restarts,
	// so a retry never parks over them.
	d.writeInstall = func(statedir.Install) error { return errors.New("no space left on device") }
	run("record fails", []string{"stop-sessions", "park", "restore", "prepare", "userdir ensure", "start-sessions"}, true)
	if d.LoginUser() != previous {
		t.Fatalf("after failures the login user is %s, want %s", d.LoginUser(), previous)
	}
	d.writeInstall = statedir.WriteInstall
	run("success", want, false)
	if d.LoginUser() != current {
		t.Fatalf("login user = %s, want %s", d.LoginUser(), current)
	}
	if read, err := statedir.ReadInstall(); err != nil || read.LoginUser != current {
		t.Fatalf("recorded %+v, %v", read, err)
	}
	// The recorded account again: refused before anything stops (it would park its own state).
	run("same account", nil, true)
	if err := d.SetUser(context.Background(), adminapi.SetUserArgs{User: "../etc"}); err == nil {
		t.Fatal("set-user accepted a path")
	}
}

// root/ is never adopted: a link in its place, or (as root) a directory another account created, is refused before
// anything in it (a pending update, pb.previous, the install record) is read.
func TestPrepareRootSideRefusesAForeignStateDir(t *testing.T) {
	base, run := t.TempDir(), t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(base, run))
	platform := &unixPlatform{root: os.Geteuid() == 0}
	if !platform.root {
		t.Setenv(usermode.Env, "1")
	}
	if err := os.Symlink(t.TempDir(), statedir.RootDir()); err != nil {
		t.Fatal(err)
	}
	if err := platform.prepareRootSide(); err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Fatalf("a link in place of root/: %v", err)
	}
	if err := os.Remove(statedir.RootDir()); err != nil {
		t.Fatal(err)
	}
	if err := platform.prepareRootSide(); err != nil {
		t.Fatal(err)
	}
	if !platform.root {
		t.Skip("a directory of another uid needs root to create")
	}
	if err := os.Chown(statedir.RootDir(), 4242, 4242); err != nil {
		t.Fatal(err)
	}
	if err := platform.prepareRootSide(); err == nil || !strings.Contains(err.Error(), "belongs to uid 4242") {
		t.Fatalf("a root/ owned by uid 4242: %v", err)
	}
}

// A container start that cannot work is refused before any child (exit 78 from RunPaperboatd), not retried forever:
// a runtime state root that cannot be created, or no enrolled machine and no enrollment token.
func TestContainerStartReadyRefusesAStartThatCannotWork(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root takes no state location from the environment")
	}
	home := t.TempDir()
	t.Setenv(helperconfig.RuntimeRootEnv, filepath.Join(home, strings.Repeat("x", 300)))
	if err := containerStartReady(func(string) string { return "pbe_token" }); !errors.Is(err, syscall.ENAMETOOLONG) {
		t.Fatalf("unpreparable state root: %v", err)
	}
	t.Setenv(helperconfig.RuntimeRootEnv, filepath.Join(home, "runtime"))
	var refusal paperboatdRefusal
	if err := containerStartReady(func(string) string { return "" }); !errors.As(err, &refusal) || !strings.Contains(err.Error(), "PAPERBOAT_ENROLLMENT_CREDENTIAL") {
		t.Fatalf("not enrolled, no token: %v", err)
	}
	if err := containerStartReady(func(string) string { return "pbe_token" }); err != nil {
		t.Fatalf("not enrolled, with a token: %v", err)
	}
}
