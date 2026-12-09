package main

import (
	"github.com/adrg/xdg"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"

	"os"
	"path/filepath"
	"testing"
)

// testPrivateRoot is the per-process directory TestMain points every user state path at.
var testPrivateRoot string

func TestMain(m *testing.M) {
	startStagedCleanup = func(string) {} // the real one runs os.Executable(): the test binary itself
	// Keep local test servers independent of the developer's system proxy settings.
	if err := os.Setenv("NO_PROXY", "127.0.0.1,localhost,::1"); err != nil {
		panic(err)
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
	// The work socket and its state come from statedir (localapi.WorkPaths): keep both inside the private root.
	restoreStatedir := statedir.SetBaseForTest(filepath.Join(private, "base"), filepath.Join(private, "run"))
	for _, directory := range []string{localapi.WorkPaths().StateRoot, localapi.WorkPaths().RuntimeRoot} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			panic(err)
		}
	}
	// Windows has no XDG seam: the test-only local root replaces LocalAppData and salts both per-user pipe names.
	cleanup, err := localtestroot.Isolate()
	if err != nil {
		panic(err)
	}
	code := m.Run()
	restoreStatedir()
	cleanup()
	_ = os.RemoveAll(private)
	os.Exit(code)
}
