//go:build !windows

package usermode

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

func TestTrustedOwnerByMode(t *testing.T) {
	old := euid
	t.Cleanup(func() { euid = old })
	for _, tc := range []struct {
		name     string
		euid     int
		env      string
		owner    uint32
		trusted  bool
		ownerUID int
		userMode bool
	}{
		{"root trusts root", 0, "", 0, true, 0, false},
		{"root never trusts a user, even with the flag", 0, "1", 1000, false, 0, false},
		{"non-root without the flag keeps requiring root", 1000, "", 1000, false, 0, false},
		{"user mode trusts root", 1000, "1", 0, true, 1000, true},
		{"user mode trusts itself", 1000, "1", 1000, true, 1000, true},
		{"user mode never trusts another user", 1000, "1", 1001, false, 1000, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			euid = func() int { return tc.euid }
			t.Setenv(Env, tc.env)
			if got := TrustedOwner(tc.owner); got != tc.trusted {
				t.Fatalf("TrustedOwner(%d) = %t; want %t", tc.owner, got, tc.trusted)
			}
			if Enabled() != tc.userMode || OwnerUID() != tc.ownerUID {
				t.Fatalf("Enabled() = %t, OwnerUID() = %d; want %t, %d", Enabled(), OwnerUID(), tc.userMode, tc.ownerUID)
			}
		})
	}
	_ = os.Getenv
}

func TestSSHTargetByMode(t *testing.T) {
	old := euid
	t.Cleanup(func() { euid = old })
	euid = func() int { return 0 }
	t.Setenv(Env, "1")
	// The override must be absolute on the OS running the test: "/home/u/keys" is not absolute on Windows.
	keys := filepath.Join(t.TempDir(), "keys")
	t.Setenv(SSHHostKeyEnv, keys)
	if SSHPort() != 22 || SSHHostKeyDir() != "/etc/ssh" {
		t.Fatalf("root: %d %s", SSHPort(), SSHHostKeyDir())
	}
	euid = func() int { return 1000 }
	if SSHPort() != UserSSHPort || SSHHostKeyDir() != keys {
		t.Fatalf("user mode: %d %s", SSHPort(), SSHHostKeyDir())
	}
}

func TestRuntimeDirByMode(t *testing.T) {
	old := euid
	t.Cleanup(func() { euid = old })
	euid = func() int { return 0 }
	t.Setenv(Env, "1")
	xdg := filepath.Join(t.TempDir(), "xdg")
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	if RuntimeDir() != "/run" {
		t.Fatalf("root: %s", RuntimeDir())
	}
	euid = func() int { return 1000 }
	if RuntimeDir() != xdg {
		t.Fatalf("user mode with XDG_RUNTIME_DIR: %s", RuntimeDir())
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	if dir := RuntimeDir(); dir != filepath.Join(os.TempDir(), "paperboat-1000") {
		t.Fatalf("user mode without XDG_RUNTIME_DIR: %s", dir)
	}
}

// With no declaration, a non-root process on Linux with no systemd and no system install is in user mode (so a plain
// `pb service status` finds the user-mode paperboatd `pb daemon start` started); a declaration, root, systemd, a
// system install and a test binary each keep it off. Decided once per process.
func TestUserModeIsInferredOnlyWithoutSystemdAndWithoutAnInstall(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("inferred on Linux only")
	}
	oldEuid, oldRun, oldBase, oldTest := euid, systemdRunDir, systemBase, inTestBinary
	t.Cleanup(func() {
		euid, systemdRunDir, systemBase, inTestBinary = oldEuid, oldRun, oldBase, oldTest
		inferOnce = sync.Once{}
	})
	missing := func() string { return filepath.Join(t.TempDir(), "missing") }
	present := func() string { return t.TempDir() }
	for _, tc := range []struct {
		name    string
		euid    int
		env     *string
		systemd func() string
		install func() string
		testing bool
		want    bool
	}{
		{"container, no install", 1000, nil, missing, missing, false, true},
		{"systemd present", 1000, nil, present, missing, false, false},
		{"a system install exists", 1000, nil, missing, present, false, false},
		{"root", 0, nil, missing, missing, false, false},
		{"declared off", 1000, ptr(""), missing, missing, false, false},
		{"declared on without the layout", 1000, ptr("1"), present, present, false, true},
		{"a test binary never infers", 1000, nil, missing, missing, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			euid = func() int { return tc.euid }
			systemdRunDir, systemBase = tc.systemd(), tc.install()
			inTestBinary = func() bool { return tc.testing }
			inferOnce, inferredValue = sync.Once{}, false
			if tc.env == nil {
				t.Setenv(Env, "")
				if err := os.Unsetenv(Env); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Setenv(Env, *tc.env)
			}
			if got := Enabled(); got != tc.want {
				t.Fatalf("Enabled() = %t, want %t", got, tc.want)
			}
		})
	}
	// Once decided, a system install made later does not move a running process's state.
	euid = func() int { return 1000 }
	systemdRunDir, systemBase = missing(), missing()
	inTestBinary = func() bool { return false }
	inferOnce, inferredValue = sync.Once{}, false
	t.Setenv(Env, "")
	_ = os.Unsetenv(Env)
	if !Enabled() {
		t.Fatal("not inferred")
	}
	systemBase = present()
	if !Enabled() {
		t.Fatal("the inference changed after a system install appeared")
	}
}

func ptr(s string) *string { return &s }
