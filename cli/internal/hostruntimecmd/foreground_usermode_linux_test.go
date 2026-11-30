package hostruntimecmd

import (
	"os"
	"os/user"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

func saveForegroundLayout(t *testing.T) {
	t.Helper()
	uid, gid, ruid, rgid := foregroundUID, foregroundGID, foregroundRootUID, foregroundRootGID
	state, workspace, hostd, updatedDir, host := foregroundState, foregroundWorkspace, foregroundHostdDir, foregroundUpdatedDir, foregroundHost
	t.Cleanup(func() {
		foregroundUID, foregroundGID, foregroundRootUID, foregroundRootGID = uid, gid, ruid, rgid
		foregroundState, foregroundWorkspace, foregroundHostdDir, foregroundUpdatedDir, foregroundHost = state, workspace, hostd, updatedDir, host
	})
	t.Setenv(usermode.Env, "")
}

// Root keeps the fixed layout and the drop to uid 10001; nothing in it moved.
func TestForegroundRootLayoutUnchanged(t *testing.T) {
	if foregroundUID != 10001 || foregroundGID != 10001 || foregroundRootUID != 0 || foregroundState != "/var/lib/paperboat" ||
		foregroundWorkspace != "/workspace" || foregroundHostdDir != "/run/paperboat-hostd" || foregroundUpdatedDir != "/run/paperboat-updated" ||
		foregroundHost != "/var/lib/paperboat/host" {
		t.Fatalf("root layout changed: uid %d gid %d root %d state %s workspace %s", foregroundUID, foregroundGID, foregroundRootUID, foregroundState, foregroundWorkspace)
	}
}

// A non-root start uses the invoking user's own directories, owned by it, and turns user mode on.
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
	if os.Geteuid() != 0 {
		// The state tree is created and verified as the user, without privileges.
		runtimeRoot, tokenFile := filepath.Join(foregroundState, "runtime"), filepath.Join(foregroundState, "hostd", "token")
		if err := prepareForegroundState(runtimeRoot, tokenFile); err != nil {
			t.Fatalf("user-mode state tree: %v", err)
		}
	}
	if err := applyUserForegroundLayout(func(string) string { return "" }); err == nil {
		t.Fatal("user mode without HOME accepted")
	}
}

// The account's shell keeps its own name: resolving /bin/sh to busybox breaks every command sshd runs with it.
func TestLoginShellPathIsNotResolved(t *testing.T) {
	if shell := loginShellPath(); shell != "/bin/bash" && shell != "/bin/sh" {
		t.Fatalf("loginShellPath() = %q", shell)
	}
}

// pb login/pair (non-root, no systemd) start the user-mode supervisor from a unit the detached controller reads:
// the same pb daemon --foreground, on the state root they enrolled into.
func TestUserSupervisorDefinitionRunsForegroundOnTheLoginState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	environment := map[string]string{"HOME": home, "XDG_STATE_HOME": filepath.Join(home, ".local", "state")}
	path, err := userSupervisorDefinition(func(key string) string { return environment[key] }, "/opt/pb/pb", "https://api.example.test/")
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "[Service]\nExecStart=\"/opt/pb/pb\" \"daemon\" \"--foreground\"\n" +
		"Environment=\"PAPERBOAT_RUNTIME_STATE_ROOT=" + filepath.Join(home, ".local", "state", "paperboat", "runtime") + "\"\n" +
		"Environment=\"PAPERBOAT_CONTROL_URL=https://api.example.test\"\n"
	if string(body) != want {
		t.Fatalf("unit = %q\nwant %q", body, want)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("unit mode %v", info.Mode().Perm())
	}
}

// User mode runs the machine pb login enrolled: the runtime root is the login state root, not a second one.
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
	if foregroundRuntime != filepath.Join(home, ".local", "state", "paperboat", "runtime") {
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
