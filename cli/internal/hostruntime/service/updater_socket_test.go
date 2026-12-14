package service

import (
	"path/filepath"
	"strings"
	"testing"
)

// The updater's control socket sits in the updater unit's own runtime directory. (The unit-environment
// comparison is gone with the systemd renderer that carried it.)
func TestUpdaterSocketIsTheUpdaterUnitsOwn(t *testing.T) {
	linux, err := DefaultLayout("linux")
	if err != nil {
		t.Fatal(err)
	}
	if directory := filepath.Base(filepath.Dir(linux.UpdaterSocket)); directory != "paperboat-updated" {
		t.Fatalf("updater socket directory %q is not the unit's RuntimeDirectory %q", directory, "paperboat-updated")
	}
	darwin, err := DefaultLayout("darwin")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(darwin.UpdaterSocket, "/paperboat-updated/control.sock") {
		t.Fatalf("darwin updater socket %q is not in the unit's runtime directory", darwin.UpdaterSocket)
	}
}
