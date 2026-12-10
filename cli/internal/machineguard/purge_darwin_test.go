//go:build darwin

package machineguard

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// darwinPurgeFixture records the pfctl/security commands purge makes against temporary paths.
type darwinPurgeFixture struct {
	paths darwinPurgePaths
	calls []string
}

func newDarwinPurgeFixture(t *testing.T) *darwinPurgeFixture {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("protected guard lifecycle fixture requires root")
	}
	root, err := os.MkdirTemp("/tmp", "paperboat-purge-fixture-")
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	fixture := &darwinPurgeFixture{paths: darwinPurgePaths{
		StateDir:  filepath.Join(root, "Application Support", "Paperboat", "machineguard"),
		SocketDir: filepath.Join(root, "Application Support", "Paperboat", "machineguard-control"),
		Anchor:    "com.apple/000.paperboat-machineguard",
	}}
	if err := os.MkdirAll(fixture.paths.SocketDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func (f *darwinPurgeFixture) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, strings.Join(append([]string{name}, args...), " "))
	return nil, nil
}

func (f *darwinPurgeFixture) restoreProxy(context.Context) error {
	f.calls = append(f.calls, "restore-proxy")
	return os.RemoveAll(filepath.Join(f.paths.StateDir, previewProxyJournal)) // as the real restore does
}

func (f *darwinPurgeFixture) purge(ctx context.Context) error {
	return purgeDarwin(ctx, darwinPurge{Paths: f.paths, Run: f.run, RestoreProxy: f.restoreProxy})
}

func (f *darwinPurgeFixture) called(command string) bool {
	for _, call := range f.calls {
		if call == command {
			return true
		}
	}
	return false
}

// Purge without launchd or an account: the anchor is flushed and state and socket directories go.
func TestPurgeDarwinRemovesRuntimeState(t *testing.T) {
	f := newDarwinPurgeFixture(t)
	if err := os.MkdirAll(f.paths.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.purge(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !f.called("/sbin/pfctl -a " + f.paths.Anchor + " -F all") {
		t.Fatalf("anchor not flushed: %v", f.calls)
	}
	for _, path := range []string{f.paths.StateDir, f.paths.SocketDir} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s left: %v", path, err)
		}
	}
	for _, call := range f.calls {
		if strings.Contains(call, "launchctl") || strings.Contains(call, "dscl") {
			t.Fatalf("purge touched launchd or accounts: %s", call)
		}
	}
	// pb uninstall run again finds everything gone and succeeds.
	if err := f.purge(context.Background()); err != nil {
		t.Fatalf("second purge: %v", err)
	}
	for _, path := range []string{f.paths.StateDir, f.paths.SocketDir} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s left after the second purge: %v", path, err)
		}
	}
}
