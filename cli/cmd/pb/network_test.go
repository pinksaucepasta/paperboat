package main

import (
	"github.com/adrg/xdg"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"

	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// testPrivateRoot is the per-process directory TestMain points every user state path at.
var testPrivateRoot string

func TestMain(m *testing.M) {
	// Keep local test servers independent of the developer's system proxy settings.
	if err := os.Setenv("NO_PROXY", "127.0.0.1,localhost,::1"); err != nil {
		panic(err)
	}
	// tools/cli-root-tests.sh runs this binary through sudo: the tests are a root login, not `sudo pb` for the caller
	// (a token file the test writes as root is then not "the caller's own"). A test about sudo sets these itself.
	for _, name := range []string{"SUDO_UID", "SUDO_GID", "SUDO_USER"} {
		_ = os.Unsetenv(name)
	}
	// A unit test never talks to the host's real pb daemon: on a machine with a live installed daemon, TestENVNotSetUpIsNamedNotAuthentication
	// read its snapshot (control_plane_unavailable) and named the wrong problem. The daemon's state and socket
	// directories are private to the test process; tests that need a daemon say where it is in their own context.
	private, err := os.MkdirTemp("", "pb-test-")
	if err != nil {
		panic(err)
	}
	for name, directory := range map[string]string{"XDG_STATE_HOME": "state", "XDG_RUNTIME_DIR": "runtime"} {
		if err := os.Mkdir(filepath.Join(private, directory), 0o700); err != nil {
			panic(err)
		}
		if err := os.Setenv(name, filepath.Join(private, directory)); err != nil {
			panic(err)
		}
	}
	// adrg/xdg read the environment when the package loaded, before this ran: without a reload macOS kept the real
	// ~/Library/Application Support, and a Mac with Paperboat installed failed sign-in tests on its own identity store.
	xdg.Reload()
	testPrivateRoot = private
	// The test-only local root moves statedir (the work socket and its state, the machine config) and, on Windows,
	// LocalAppData and both per-user pipe names; a test that needs its own sets PAPERBOAT_TEST_LOCAL_ROOT itself.
	// Inline of the deleted localtestroot.Isolate: a private directory, pointed at by EnvName, removed at the end.
	localRoot, err := os.MkdirTemp("", "pb-local-root-")
	if err != nil {
		panic(err)
	}
	localRoot, err = filepath.Abs(localRoot)
	if err != nil {
		panic(err)
	}
	localRoot = filepath.Clean(localRoot)
	if err := os.Setenv(localtestroot.EnvName, localRoot); err != nil {
		panic(err)
	}
	cleanup := func() { _ = os.RemoveAll(localRoot) }
	if runtime.GOOS != "windows" { // Windows uses a pipe: no directories to make
		if _, err := localapi.CurrentPaths(os.Getuid()); err != nil {
			panic(err)
		}
	}
	// The install lock is a file of this test binary's own: no test here needs root for /run or, on Windows, an
	// administrator for the protected pipe (installlock's own tests cover the machine lock).
	restoreInstallLock := installlock.SetForTest(localRoot)
	code := m.Run()
	restoreInstallLock()
	cleanup()
	_ = os.RemoveAll(private)
	os.Exit(code)
}
