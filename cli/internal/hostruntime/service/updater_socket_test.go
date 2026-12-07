package service

import (
	"path/filepath"
	"testing"
)

// The updater's control socket has one path: the layout clients dial is the one the updater unit gets in its
// environment, and on Linux the directory it sits in is the unit's own RuntimeDirectory, which systemd creates
// before the updater starts.
func TestUpdaterSocketIsTheUpdaterUnitsOwn(t *testing.T) {
	for _, platform := range []string{"linux", "darwin"} {
		layout, err := DefaultLayout(platform)
		if err != nil {
			t.Fatal(err)
		}
		if layout.UpdaterSocket != updaterControlSocket(platform) {
			t.Fatalf("%s: layout updater socket %q, unit environment %q", platform, layout.UpdaterSocket, updaterControlSocket(platform))
		}
	}
	layout, err := DefaultLayout("linux")
	if err != nil {
		t.Fatal(err)
	}
	if directory := filepath.Base(filepath.Dir(layout.UpdaterSocket)); directory != systemDirectoryName(UpdaterKind) {
		t.Fatalf("updater socket directory %q is not the unit's RuntimeDirectory %q", directory, systemDirectoryName(UpdaterKind))
	}
}
