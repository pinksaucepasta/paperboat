//go:build linux || darwin

package hostruntimecmd

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/user"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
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
	account := childAccount{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/zsh"}
	record := statedir.Install{LoginUser: "alice", ControlURL: "https://control.example"}
	environment := childEnvironment(account, record, false, "en_US.UTF-8", map[string]string{hostservice.SupervisorFDEnv: "3"})
	joined := strings.Join(environment, "\n")
	for _, forbidden := range []string{"SUDO_USER", "PAPERBOAT_ENROLLMENT_CREDENTIAL", "LD_PRELOAD", "pbe_secret", usermode.Env} {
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

// The host child's pipe carries "ready" and keep-awake requests handed over as sockets; the request is served with
// the host-service protocol and reaches the applier. No socket on disk is involved.
func TestHostPipeCarriesReadyAndKeepAwake(t *testing.T) {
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
	applier := &recordingApplier{}
	server, err := hostservice.New(hostservice.Config{StatePath: t.TempDir() + "/policy.json", Applier: applier, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	platform := &unixPlatform{keepAwake: server, stderr: io.Discard}
	host := &unixHost{channel: parent, ready: make(chan struct{}), done: make(chan struct{})}
	go platform.readChannel(context.Background(), host)

	if _, err := childConn.Write([]byte("rea")); err != nil {
		t.Fatal(err)
	}
	if _, err := childConn.Write([]byte("dy\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-host.Ready():
	case <-time.After(5 * time.Second):
		t.Fatal("the ready line was not seen")
	}
	request, err := hostservice.HandOver(childConn.(*net.UnixConn))
	if err != nil {
		t.Fatal(err)
	}
	defer request.Close()
	if err := json.NewEncoder(request).Encode(hostservice.Request{Schema: hostservice.ProtocolV1, Operation: "apply_availability", Mode: hostservice.AllowSleep, Version: 3}); err != nil {
		t.Fatal(err)
	}
	_ = request.CloseWrite()
	_ = request.SetDeadline(time.Now().Add(5 * time.Second))
	var response hostservice.Response
	if err := json.NewDecoder(request).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.DesiredMode != hostservice.AllowSleep || response.DesiredVersion != 3 || response.Status != "applied" {
		t.Fatalf("response = %+v", response)
	}
	applier.mu.Lock()
	defer applier.mu.Unlock()
	if len(applier.modes) != 1 || applier.modes[0] != hostservice.AllowSleep {
		t.Fatalf("applier saw %q", applier.modes)
	}
}

// Without an install record a system install refuses; a start without a service manager records the starting
// account and the control URL from its own environment.
func TestReadOrCreateInstall(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("TODO(l9-p1): statedir.writeTrusted chowns to 0:0, so user mode cannot write install.json yet")
	}
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	if os.Geteuid() != 0 {
		t.Setenv(usermode.Env, "1") // the record is then trusted when this account owns it
	}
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
		t.Skip("TODO(l9-p1): statedir.writeTrusted chowns to 0:0, so user mode cannot write install.json yet")
	}
	platform := &fakePlatform{root: true}
	d := testPaperboatd(t, platform)
	if os.Geteuid() != 0 {
		t.Setenv(usermode.Env, "1")
	}
	current, err := currentAccountName()
	if err != nil {
		t.Skip("no account name:", err)
	}
	if err := d.SetUser(context.Background(), adminapi.SetUserArgs{User: current}); err != nil {
		t.Fatal(err)
	}
	calls, _, _ := platform.snapshot()
	want := []string{"stop-sessions", "chown alice->" + current, "prepare", "userdir ensure", "start-sessions"}
	if strings.Join(calls, ",") != strings.Join(want, ",") {
		t.Fatalf("set-user ran %q; want %q", calls, want)
	}
	if d.LoginUser() != current {
		t.Fatalf("login user = %s, want %s", d.LoginUser(), current)
	}
	if read, err := statedir.ReadInstall(); err != nil || read.LoginUser != current {
		t.Fatalf("recorded %+v, %v", read, err)
	}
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
