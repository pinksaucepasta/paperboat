package service

import (
	"strings"
	"testing"
)

// The updater socket must not live under a boot-cleared directory: on macOS it sits under a parent root the
// installer creates once, as root (root:daemon 0775 applies to the socket's parent, not a boot-cleared /var/run).
func TestDarwinUpdaterSocketIsNotUnderVarRun(t *testing.T) {
	layout, err := DefaultLayout("darwin")
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(layout.UpdaterSocket, "/var/run/") || strings.HasPrefix(layout.UpdaterSocket, "/run/") {
		t.Fatalf("darwin updater socket %q is under a boot-cleared directory", layout.UpdaterSocket)
	}
	if !strings.HasPrefix(layout.UpdaterSocket, "/Library/Application Support/Paperboat/run/paperboat-updated/") {
		t.Fatalf("darwin updater socket = %q: boot clears /var/run and nothing recreates the directory", layout.UpdaterSocket)
	}
	linux, err := DefaultLayout("linux")
	if err != nil || linux.UpdaterSocket != "/run/paperboat-updated/control.sock" {
		t.Fatalf("linux updater socket changed: %q, %v", linux.UpdaterSocket, err)
	}
}
