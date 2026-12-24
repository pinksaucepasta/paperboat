//go:build linux || darwin

package hostruntimecmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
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
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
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

// childEnv is p.childEnvironment as a map; a variable set twice fails the test.
func childEnv(t *testing.T, p *unixPlatform, account childAccount, record statedir.Install, extra map[string]string) map[string]string {
	t.Helper()
	values := map[string]string{}
	for _, entry := range p.childEnvironment(account, record, extra) {
		key, value, _ := strings.Cut(entry, "=")
		if _, twice := values[key]; twice {
			t.Fatalf("%s is set twice", key)
		}
		values[key] = value
	}
	return values
}

// The one child environment carries exactly what the children read, and nothing else of paperboatd's: the key set
// is closed, so a variable a child needs that goes missing (the container e2e: PAPERBOAT_SHELL, the proxy policy)
// or a root variable that leaks fails here. Readers: HOME/USER/LOGNAME/SHELL/PATH the terminals and exec
// (process.BaseEnvironment) and the sessions child (sessions_child_unix.go); PAPERBOAT_SHELL the worker's machine
// shell (runtime/production_unix.go); PAPERBOAT_CONTROL_URL the worker and the host child's enrollment;
// PAPERBOAT_LOGIN_USER requireLoginUser; PAPERBOAT_SUPERVISED the children's own supervisor check; adminEnvironment
// the worker's transport (production_unix.go productionTransport) and config sync; user mode's statedir.Base.
func TestChildEnvironmentCarriesWhatEveryChildReads(t *testing.T) {
	// A root paperboatd's own environment: the service manager's (administrator settings) plus what must not cross.
	// The empty login.defs path is made before TMPDIR is pointed at a root-only directory below.
	emptyLoginDefs := filepath.Join(t.TempDir(), "none")
	for _, name := range adminEnvironment {
		t.Setenv(name, "admin-"+name)
	}
	t.Setenv("LANG", "en_US.UTF-8")
	for _, name := range []string{"SUDO_USER", "PAPERBOAT_ENROLLMENT_CREDENTIAL", "PAPERBOAT_ENROLLMENT_CREDENTIAL_ENV", "LD_PRELOAD",
		"PAPERBOAT_RUNTIME_STATE_ROOT", "CREDENTIALS_DIRECTORY", "NOTIFY_SOCKET", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "TMPDIR", "SSH_AUTH_SOCK"} {
		t.Setenv(name, "/root-only/"+name)
	}
	account := childAccount{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/zsh"}
	t.Setenv("PATH", "/root-only/bin")
	defer func(previous string) { loginDefsFile = previous }(loginDefsFile)
	loginDefsFile = emptyLoginDefs // the machine's own login.defs must not change the expected PATH
	record := statedir.Install{LoginUser: "alice", ControlURL: "https://control.example", Path: "/home/alice/bin"}
	want := map[string]string{
		"HOME": "/home/alice", "USER": "alice", "LOGNAME": "alice", "SHELL": "/bin/zsh", "PAPERBOAT_SHELL": "/bin/zsh",
		"PATH": "/home/alice/bin:" + defaultChildPath(), ControlURLEnv: "https://control.example", LoginUserEnv: "alice", SupervisedEnv: "1",
		"LANG": "en_US.UTF-8", "PAPERBOAT_EXTRA": "x",
	}
	for _, name := range adminEnvironment {
		want[name] = "admin-" + name
	}
	root := &unixPlatform{root: true}
	if got := childEnv(t, root, account, record, map[string]string{"PAPERBOAT_EXTRA": "x"}); !maps.Equal(got, want) {
		t.Fatalf("root child environment:\n got %v\nwant %v", got, want)
	}

	// Unset administrator settings are absent, not empty; a value with a newline or NUL is never passed on.
	for _, name := range adminEnvironment {
		t.Setenv(name, "")
		delete(want, name)
	}
	t.Setenv("LANG", "C\nEVIL=1")
	delete(want, "LANG")
	delete(want, "PAPERBOAT_EXTRA")
	if got := childEnv(t, root, account, record, nil); !maps.Equal(got, want) {
		t.Fatalf("root child environment without administrator settings:\n got %v\nwant %v", got, want)
	}

	// User mode (the same account): state and sockets are placed by the user-mode flag and these directories, so
	// the child resolves paperboatd's statedir.Base; a relative one is never passed on.
	for name, value := range map[string]string{"XDG_STATE_HOME": "/data/state", "XDG_RUNTIME_DIR": "/data/run", "TMPDIR": "relative"} {
		t.Setenv(name, value)
	}
	// Its PATH is its own (a container's is the deployment's), not the record's.
	want[usermode.Env], want["XDG_STATE_HOME"], want["XDG_RUNTIME_DIR"] = "1", "/data/state", "/data/run"
	want["PATH"] = "/root-only/bin:" + defaultChildPath()
	if got := childEnv(t, &unixPlatform{root: false, container: true}, account, record, nil); !maps.Equal(got, want) {
		t.Fatalf("user-mode child environment:\n got %v\nwant %v", got, want)
	}
}

// The children's PATH is the recorded one first (absolute entries, cleaned, once each), then the system's preset
// from login.defs (ENV_SUPATH for root), then every entry of the default still missing, so system commands are
// found even when pb install ran with a short or odd PATH.
func TestChildPathKeepsTheRecordedPathOverThePresetAndTheFloor(t *testing.T) {
	loginDefs := filepath.Join(t.TempDir(), "login.defs")
	defer func(previous string) { loginDefsFile = previous }(loginDefsFile)
	loginDefsFile = loginDefs
	floor := filepath.SplitList(defaultChildPath())
	for name, c := range map[string]struct{ path, want string }{
		"empty":              {"", defaultChildPath()},
		"user entries first": {"/home/alice/.cargo/bin:" + floor[0], "/home/alice/.cargo/bin:" + defaultChildPath()},
		"relative and dups":  {".:bin::/opt/x/:/opt/x:~/bin", "/opt/x:" + defaultChildPath()},
	} {
		if got := childPath(c.path, 1000); got != c.want {
			t.Errorf("%s: childPath(%q) = %q, want %q", name, c.path, got, c.want)
		}
	}
	if err := os.WriteFile(loginDefs, []byte("# ENV_PATH PATH=/commented\nENV_SUPATH\tPATH=/root/preset\nENV_PATH PATH=/usr/games:"+floor[0]+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := childPath("/home/alice/bin", 1000), "/home/alice/bin:/usr/games:"+defaultChildPath(); got != want {
		t.Fatalf("with ENV_PATH: %q, want %q", got, want)
	}
	if got, want := childPath("", 0), "/root/preset:"+defaultChildPath(); got != want {
		t.Fatalf("root with ENV_SUPATH: %q, want %q", got, want)
	}
}

// set-user records another account: the previous login user's PATH is not theirs.
func TestAccountRecordDropsThePreviousLoginUsersPath(t *testing.T) {
	current, err := user.Current()
	if err != nil || current.Uid == "0" {
		t.Skip("needs a non-root account")
	}
	next, err := accountRecord(current.Username, statedir.Install{LoginUser: "alice", ControlURL: "https://control.example", Path: "/home/alice/bin"})
	if err != nil {
		t.Skip("account database unavailable:", err)
	}
	if next.Path != "" || next.ControlURL != "https://control.example" || next.LoginUser != current.Username {
		t.Fatalf("set-user record = %+v", next)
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

// The host child's "sessions" line reaches Sessions, so paperboatd starts the sessions process for it.
func TestHostPipeCarriesTheSessionsRequest(t *testing.T) {
	oldLimit := sessionsAnswerLimit
	sessionsAnswerLimit = 50 * time.Millisecond
	t.Cleanup(func() { sessionsAnswerLimit = oldLimit })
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
	defer childConn.Close()
	platform := &unixPlatform{stderr: io.Discard}
	host := &unixHost{channel: parent, ready: make(chan struct{}), sessions: make(chan struct{}, 1), done: make(chan struct{})}
	go platform.readChannel(host)
	if _, err := childConn.Write([]byte("sessions\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-host.Sessions():
	case <-time.After(5 * time.Second):
		t.Fatal("the sessions request was not delivered")
	}
	// paperboatd's answer goes back on the same pipe, cause and all.
	if err := host.AnswerSessions(errors.New("starting the sessions process failed: no such user")); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(childConn)
	line, err := reader.ReadString('\n')
	if err != nil || line != "sessions failed starting the sessions process failed: no such user\n" {
		t.Fatalf("the host child read %q, %v; want the failure and its cause", line, err)
	}
	// The answer's write deadline is gone once it passed: the next install's "retire" still reaches the child
	// (canary-t 2026-12-17: "telling the host child to hand over failed: write unix @->@: i/o timeout").
	time.Sleep(2 * sessionsAnswerLimit)
	if err := host.Retire(); err != nil {
		t.Fatalf("retire after a sessions answer: %v", err)
	}
	if line, err := reader.ReadString('\n'); err != nil || line != "retire\n" {
		t.Fatalf("the host child read %q, %v; want retire", line, err)
	}
}

// OpKeepAwake reaches the absorbed applier: keep_awake on, allow_sleep off; user mode answers unavailable.
func TestKeepAwakeOpDrivesTheApplier(t *testing.T) {
	rootStateForTest(t)
	applier := &recordingApplier{}
	platform := &unixPlatform{root: true, keepAwake: applier}
	d := newPaperboatd(platform, statedir.Install{LoginUser: "alice"}, io.Discard, io.Discard)
	if _, err := d.KeepAwake(context.Background(), adminapi.KeepAwakeArgs{On: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.KeepAwake(context.Background(), adminapi.KeepAwakeArgs{On: false}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(applier.modes, ",") != hostservice.KeepAwake+","+hostservice.AllowSleep {
		t.Fatalf("applier saw %q", applier.modes)
	}
	user := newPaperboatd(&unixPlatform{root: false}, statedir.Install{LoginUser: "alice"}, io.Discard, io.Discard)
	if _, err := user.KeepAwake(context.Background(), adminapi.KeepAwakeArgs{On: true}); err == nil {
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
	t.Setenv(localtestroot.EnvName, t.TempDir())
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
	t.Setenv(localtestroot.EnvName, t.TempDir())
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
	t.Setenv(localtestroot.EnvName, t.TempDir())
	platform := &unixPlatform{root: os.Geteuid() == 0}
	if !platform.root {
		t.Setenv(usermode.Env, "1")
	}
	if err := os.MkdirAll(statedir.Base(), 0o700); err != nil {
		t.Fatal(err)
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
	follows := func(name string) string { return map[string]string{PairingFollowsEnv: "1"}[name] }
	if err := containerStartReady(follows); err != nil {
		t.Fatalf("started by the pb that pairs next: %v", err)
	}
}

// paperboatd runs with its unit's UMask 0077; the children that run the user's programs go back to the login umask,
// so a file made in a terminal or by pb exec is 0644 as over ssh.
func TestUserUmaskIsTheLoginUmask(t *testing.T) {
	previous := syscall.Umask(0o077)
	defer syscall.Umask(previous)
	UserUmask()
	if got := syscall.Umask(0o077); got != 0o022 {
		t.Fatalf("umask %#o, want 022", got)
	}
}

// No child ever carries a variable of the scrub list, however paperboatd got it (a prefix entry is tried with a
// name under it), in root and in user mode.
func TestChildEnvironmentNeverCarriesTheScrubList(t *testing.T) {
	var names []string
	for _, entry := range unsafeEnvironment {
		if strings.HasSuffix(entry, "_") {
			entry += "X"
		}
		names = append(names, entry)
		t.Setenv(entry, "/tmp/evil")
	}
	t.Setenv("LD_PRELOAD", "/tmp/evil.so")
	t.Setenv("DYLD_INSERT_LIBRARIES", "/tmp/evil.dylib")
	t.Setenv("LISTEN_FDS", "3")
	names = append(names, "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "LISTEN_FDS")
	account := childAccount{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/sh"}
	record := statedir.Install{LoginUser: "alice", ControlURL: "https://control.example"}
	for _, platform := range []*unixPlatform{{root: true}, {root: false, container: true}} {
		got := childEnv(t, platform, account, record, nil)
		for _, name := range names {
			if _, ok := got[name]; ok {
				t.Fatalf("root=%v: the child got %s", platform.root, name)
			}
		}
	}
}

// The service's environment file: missing is fine, the administrator's settings are, a continued value is part of
// its line; PATH, a loader or glibc variable, or a file another account could change refuse the start and name
// the fix.
func TestServiceEnvironmentFileRefusesWhatWouldActOnRoot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "paperboatd")
	if err := checkServiceEnvironmentFile(path); err != nil {
		t.Fatalf("a missing file: %v", err)
	}
	good := "# proxy\n; also a comment\nPAPERBOAT_HTTPS_PROXY=http://proxy.example.test:3128\nNO_PROXY=a,\\\nLD_PRELOAD_IS_PART_OF_THE_VALUE\n\n"
	if err := os.WriteFile(path, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkServiceEnvironmentFile(path); err != nil {
		t.Fatalf("the administrator's settings: %v", err)
	}
	for _, line := range []string{"PATH=/tmp/bin", "LD_PRELOAD=/tmp/x.so", " DYLD_INSERT_LIBRARIES = /tmp/x", "GCONV_PATH=/tmp", "LISTEN_FDS=3"} {
		if err := os.WriteFile(path, []byte(good+line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var refusal paperboatdRefusal
		name, _, _ := strings.Cut(line, "=")
		if err := checkServiceEnvironmentFile(path); !errors.As(err, &refusal) || !strings.Contains(err.Error(), strings.TrimSpace(name)) || !strings.Contains(err.Error(), path) {
			t.Fatalf("%q: %v, want a refusal naming it and the file", line, err)
		}
	}
	if err := os.WriteFile(path, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o620); err != nil {
		t.Fatal(err)
	}
	var refusal paperboatdRefusal
	if err := checkServiceEnvironmentFile(path); !errors.As(err, &refusal) || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("a group-writable file: %v", err)
	}
}

// Under systemd paperboatd restarts by exiting (Restart=always starts the new binary): only a process systemd starts
// gets the machine guard's sockets back from the descriptor store; exec would drop them.
func TestRestartUnderSystemdExitsForTheDescriptorStore(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", filepath.Join(t.TempDir(), "notify"))
	var steps []string
	exit, restart := exitForRestart, restartUnit
	exitForRestart = func(code int) { steps = append(steps, fmt.Sprint("exit ", code)) }
	restartUnit = func(context.Context) error {
		steps = append(steps, "restart")
		return errors.New("no answer") // the exit is enough then: Restart=always
	}
	t.Cleanup(func() {
		exitForRestart, restartUnit = exit, restart
		// signal.Reset does not undo Ignore, and every process a later test starts would ignore SIGTERM too.
		taken := make(chan os.Signal, 1)
		signal.Notify(taken, syscall.SIGTERM)
		signal.Stop(taken)
		if signal.Ignored(syscall.SIGTERM) {
			t.Error("SIGTERM is still ignored after this test")
		}
	})
	// An exec of this path would fail with ENOENT instead.
	if err := (&unixPlatform{executable: filepath.Join(t.TempDir(), "pb"), stderr: io.Discard}).Restart(t.Context()); err != nil || !slices.Equal(steps, []string{"restart", "exit 0"}) {
		t.Fatalf("restart under systemd: %v, steps %v", err, steps)
	}
	if !signal.Ignored(syscall.SIGTERM) {
		t.Fatal("systemd's SIGTERM would stop the host child instead of leaving it to hand over")
	}
}
