package hostruntimecmd

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

func saveForegroundLayout(t *testing.T) {
	t.Helper()
	uid, gid, ruid, rgid := foregroundUID, foregroundGID, foregroundRootUID, foregroundRootGID
	state, workspace, hostd, updatedDir, host, runtimeRoot := foregroundState, foregroundWorkspace, foregroundHostdDir, foregroundUpdatedDir, foregroundHost, foregroundRuntime
	t.Cleanup(func() {
		foregroundUID, foregroundGID, foregroundRootUID, foregroundRootGID = uid, gid, ruid, rgid
		foregroundState, foregroundWorkspace, foregroundHostdDir, foregroundUpdatedDir, foregroundHost, foregroundRuntime = state, workspace, hostd, updatedDir, host, runtimeRoot
	})
	t.Setenv(usermode.Env, "")
}

// Any start (root or --user) uses the invoking user's own directories, owned by it, and turns user mode on.
func TestForegroundUserLayout(t *testing.T) {
	saveForegroundLayout(t)
	home := t.TempDir()
	environment := map[string]string{"HOME": home, "XDG_RUNTIME_DIR": filepath.Join(home, "run")}
	if err := applyUserForegroundLayout(func(key string) string { return environment[key] }); err != nil {
		t.Fatal(err)
	}
	if foregroundUID != os.Geteuid() || foregroundRootUID != os.Geteuid() || foregroundGID != os.Getegid() {
		t.Fatalf("owners = %d/%d/%d; want the invoking user", foregroundUID, foregroundGID, foregroundRootUID)
	}
	if foregroundState != filepath.Join(home, ".local", "state", "paperboat-container") || foregroundWorkspace != home ||
		foregroundHostdDir != filepath.Join(home, "run", "paperboat", "hostd") || foregroundHost != filepath.Join(foregroundState, "host") {
		t.Fatalf("user layout = state %s workspace %s hostd %s host %s", foregroundState, foregroundWorkspace, foregroundHostdDir, foregroundHost)
	}
	if os.Getenv(usermode.Env) != "1" {
		t.Fatal("user mode not turned on for the children")
	}
	// The state tree is created and verified as the invoking user, root included: no runtime account.
	runtimeRoot, tokenFile := filepath.Join(foregroundState, "runtime"), filepath.Join(foregroundState, "hostd", "token")
	if err := prepareForegroundState(runtimeRoot, tokenFile); err != nil {
		t.Fatalf("state tree: %v", err)
	}
	if os.Geteuid() != 0 {
		// a HOME owned by someone else (here root's /) is refused before anything is chowned
		if err := applyUserForegroundLayout(func(key string) string { return map[string]string{"HOME": "/usr"}[key] }); err == nil {
			t.Fatal("another user's HOME accepted")
		}
	}
	for _, bad := range []string{"", "/"} {
		if err := applyUserForegroundLayout(func(string) string { return bad }); err == nil {
			t.Fatalf("HOME %q accepted", bad)
		}
	}
}

// The account's shell keeps its own name: resolving /bin/sh to busybox breaks every command sshd runs with it.
// pb login/pair (non-root, no systemd) start the user-mode supervisor from a unit the detached controller reads:
// the same pb daemon --foreground, on the runtime state root (statedir.RuntimeDir, never a home directory).
func TestUserSupervisorDefinitionRunsForegroundOnTheLoginState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	environment := map[string]string{"HOME": home, "XDG_STATE_HOME": filepath.Join(home, ".local", "state")}
	path, err := userSupervisorDefinition(func(key string) string { return environment[key] }, "/opt/pb/pb", "https://api.example.test/", "")
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "[Service]\nExecStart=\"/opt/pb/pb\" \"daemon\" \"--foreground\"\n" +
		"Environment=\"PAPERBOAT_RUNTIME_STATE_ROOT=" + statedir.RuntimeDir() + "\"\n" +
		"Environment=\"PAPERBOAT_CONTROL_URL=https://api.example.test\"\n"
	if string(body) != want {
		t.Fatalf("unit = %q\nwant %q", body, want)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("unit mode %v", info.Mode().Perm())
	}
}

// pb pair --state-root enrolls into its own root: the supervisor's unit names that root, not the default one.
func TestUserSupervisorDefinitionNamesThePairingStateRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	environment := map[string]string{"HOME": home, "XDG_STATE_HOME": filepath.Join(home, ".local", "state")}
	custom := filepath.Join(home, "data", "state")
	path, err := userSupervisorDefinition(func(key string) string { return environment[key] }, "/opt/pb/pb", "", custom)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "Environment=\"PAPERBOAT_RUNTIME_STATE_ROOT="+custom+"\"\n") {
		t.Fatalf("unit = %q, want state root %s", body, custom)
	}
}

// User mode runs the machine pb login enrolled: the runtime root is statedir.RuntimeDir, not a home directory.
func TestForegroundUserLayoutUsesTheLoginStateRoot(t *testing.T) {
	saveForegroundLayout(t)
	runtime := foregroundRuntime
	t.Cleanup(func() { foregroundRuntime = runtime })
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	environment := map[string]string{"HOME": home, "XDG_STATE_HOME": filepath.Join(home, ".local", "state")}
	if err := applyUserForegroundLayout(func(key string) string { return environment[key] }); err != nil {
		t.Fatal(err)
	}
	if foregroundRuntime != statedir.RuntimeDir() {
		t.Fatalf("user runtime root = %s", foregroundRuntime)
	}
}

// User mode spawns the session owner as itself without a credential (setgroups is refused to non-root); another
// account still gets the switch.
func TestOwnerSpawnAttributesByAccount(t *testing.T) {
	if attributes := ownerSpawnAttributes(os.Geteuid(), os.Getegid()); attributes != nil {
		t.Fatalf("own account got %+v; want no credential", attributes)
	}
	other := ownerSpawnAttributes(os.Geteuid()+1, os.Getegid())
	if other == nil || other.Credential == nil || int(other.Credential.Uid) != os.Geteuid()+1 {
		t.Fatalf("other account got %+v; want a credential switch", other)
	}
}

// The session owner inherits user mode, or it checks system custody against the user's own directories.
func TestOwnerEnvironmentCarriesUserMode(t *testing.T) {
	account := &user.User{Username: "u"}
	has := func(environment []string) bool {
		for _, entry := range environment {
			if entry == usermode.Env+"=1" {
				return true
			}
		}
		return false
	}
	t.Setenv(usermode.Env, "")
	if has(ownerEnvironment(account, nil)) {
		t.Fatal("system mode passed user mode to the owner")
	}
	if os.Geteuid() != 0 {
		t.Setenv(usermode.Env, "1")
		if !has(ownerEnvironment(account, nil)) {
			t.Fatal("user mode not passed to the owner")
		}
	}
}

// An XDG base that is a link (or not the user's own directory) is refused before anything is created through it.
func TestForegroundLayoutRefusesALinkedXDGBase(t *testing.T) {
	saveForegroundLayout(t)
	home, elsewhere := t.TempDir(), t.TempDir()
	link := filepath.Join(home, "state-link")
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		environment := map[string]string{"HOME": home, key: link}
		err := applyUserForegroundLayout(func(k string) string { return environment[k] })
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Fatalf("%s through a link: %v", key, err)
		}
	}
	own := filepath.Join(home, "own")
	if err := os.Mkdir(own, 0o700); err != nil {
		t.Fatal(err)
	}
	environment := map[string]string{"HOME": home, "XDG_STATE_HOME": own, "XDG_RUNTIME_DIR": own}
	if err := applyUserForegroundLayout(func(k string) string { return environment[k] }); err != nil {
		t.Fatalf("the user's own XDG directories refused: %v", err)
	}
}
