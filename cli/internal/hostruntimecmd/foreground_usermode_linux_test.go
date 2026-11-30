package hostruntimecmd

import (
	"os"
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
