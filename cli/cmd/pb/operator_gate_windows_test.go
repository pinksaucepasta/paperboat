package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
)

// fakeInstall: Base() and user\ in a temporary folder, Base() owned by SYSTEM (the owner seam). The login user
// reads user\; another account is refused access to it (statedir.Ensure's DACL), which the stat seam stands in for,
// so no elevation is needed.
func fakeInstall(t *testing.T, self bool) string {
	t.Helper()
	base := filepath.Join(t.TempDir(), "Paperboat")
	for _, dir := range []string{"user", "root"} {
		if err := os.MkdirAll(filepath.Join(base, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	oldPrivileged, oldBase, oldStat, oldOwner, oldLogin, oldShared := privileged, operatorSystemBase, operatorStat, operatorOwner, operatorLoginUser, operatorBaseShared
	t.Cleanup(func() {
		privileged, operatorSystemBase, operatorStat, operatorOwner, operatorLoginUser, operatorBaseShared = oldPrivileged, oldBase, oldStat, oldOwner, oldLogin, oldShared
	})
	operatorBaseShared = func(string) (bool, error) { return false, nil } // statedir.Ensure's protected DACL
	privileged = func() bool { return false }
	operatorSystemBase = func() string { return base }
	operatorOwner = func(string) (*windows.SID, error) { return wellKnownSID(t, windows.WinLocalSystemSid), nil }
	operatorLoginUser = func() string { return "alice" }
	operatorStat = os.Lstat
	if !self {
		operatorStat = deniedFor(filepath.Join(base, "user"))
	}
	return base
}

func wellKnownSID(t *testing.T, kind windows.WELL_KNOWN_SID_TYPE) *windows.SID {
	sid, err := windows.CreateWellKnownSid(kind)
	if err != nil {
		t.Fatal(err)
	}
	return sid
}

func deniedFor(denied string) func(string) (os.FileInfo, error) {
	return func(path string) (os.FileInfo, error) {
		if path == denied {
			return nil, &fs.PathError{Op: "GetFileAttributesEx", Path: path, Err: windows.ERROR_ACCESS_DENIED}
		}
		return os.Lstat(path)
	}
}

// junctionInfo is what os.Lstat reports for a junction or another reparse point.
type junctionInfo struct{}

func (junctionInfo) Name() string       { return "Paperboat" }
func (junctionInfo) Size() int64        { return 0 }
func (junctionInfo) Mode() fs.FileMode  { return fs.ModeDir | fs.ModeIrregular }
func (junctionInfo) ModTime() time.Time { return time.Time{} }
func (junctionInfo) IsDir() bool        { return true }
func (junctionInfo) Sys() any           { return nil }

// Mutations: access denied taken as the login user; Base() type or owner unchecked (a planted folder or junction
// refuses pb install by name instead of failing closed); a replaced user\ passed.
func TestWindowsOperatorGate(t *testing.T) {
	fakeInstall(t, false)
	operatorLoginUser = func() string { return "" } // the service does not answer: the unnamed sentence
	if got := gateRefusal(gate("status")); got != adminclient.OtherAccountMessage("") {
		t.Fatalf("service down: refusal %q", got)
	}
	base := fakeInstall(t, false)
	operatorStat = deniedFor(base) // a real Base() denies another account even its attributes
	if got := gateRefusal(gate("status")); got != adminclient.OtherAccountMessage("alice") {
		t.Fatalf("Base() denied: refusal %q", got)
	}
	fakeInstall(t, false)
	operatorOwner = func(path string) (*windows.SID, error) {
		return nil, &os.PathError{Op: "read owner", Path: path, Err: windows.ERROR_ACCESS_DENIED}
	}
	if got := gateRefusal(gate("status")); got != adminclient.OtherAccountMessage("alice") {
		t.Fatalf("Base() owner unreadable: refusal %q", got)
	}
	for name, corrupt := range map[string]func(t *testing.T, base string){
		"user dir is a file": func(t *testing.T, base string) {
			if err := os.Remove(filepath.Join(base, "user")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "user"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"base owned by an account": func(t *testing.T, base string) {
			planter, err := windows.StringToSid("S-1-5-21-1-2-3-1002")
			if err != nil {
				t.Fatal(err)
			}
			operatorOwner = func(string) (*windows.SID, error) { return planter, nil }
		},
		"base is a junction": func(t *testing.T, base string) {
			operatorStat = func(path string) (os.FileInfo, error) {
				if path == base {
					return junctionInfo{}, nil
				}
				return os.Lstat(path)
			}
		},
		"base is a file": func(t *testing.T, base string) {
			if err := os.RemoveAll(base); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(base, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			corrupt(t, fakeInstall(t, true))
			assertFailsClosed(t, name)
		})
	}
	// A planted Base() also fails closed for another account, whose pb install then runs (and is checked elevated).
	base = fakeInstall(t, false)
	operatorStat = func(path string) (os.FileInfo, error) {
		if path == base {
			return junctionInfo{}, nil
		}
		return deniedFor(filepath.Join(base, "user"))(path)
	}
	if err := gate("install"); err != nil {
		t.Fatalf("install over a planted junction: %v", err)
	}
}

// win-diff-1 W8: the login user whose user\ was lost (a partial reset or uninstall) was refused every gated command
// until a reinstall. Only an account that may list Base() sees user\ missing, so it is the login user and is let in,
// while Base() keeps its protected DACL and root\ is there; otherwise it fails closed. Another account, denied
// Base() itself, is still refused (by name only while the service answers).
func TestWindowsOperatorGateLetsTheLoginUserInWithoutUserDir(t *testing.T) {
	base := fakeInstall(t, true)
	if err := os.Remove(filepath.Join(base, "user")); err != nil {
		t.Fatal(err)
	}
	if err := gate("status"); err != nil {
		t.Fatalf(`login user without user\: %v`, err)
	}
	operatorBaseShared = func(string) (bool, error) { return true, nil } // a pre-created folder Users may read
	assertFailsClosed(t, "Base() open to every user")
	operatorBaseShared = func(string) (bool, error) { return false, nil }
	if err := os.Remove(filepath.Join(base, "root")); err != nil {
		t.Fatal(err)
	}
	assertFailsClosed(t, `neither user\ nor root\`)

	base = fakeInstall(t, false)
	if err := os.Remove(filepath.Join(base, "user")); err != nil {
		t.Fatal(err)
	}
	operatorStat = deniedFor(base)                  // another account is denied Base() itself
	operatorLoginUser = func() string { return "" } // and the stopped service names nobody
	if got := gateRefusal(gate("status")); got != adminclient.OtherAccountMessage("") {
		t.Fatalf("another account with the service down: refusal %q", got)
	}
}
