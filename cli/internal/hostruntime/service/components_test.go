package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func canonicalLayout(t *testing.T, platform string) Layout {
	t.Helper()
	if runtime.GOOS == "windows" && platform != "windows" {
		t.Skip("POSIX split-service filesystem semantics are not applicable on Windows")
	}
	root := filepath.Join(t.TempDir(), "paperboat")
	releases := filepath.Join(root, "releases")
	layout := Layout{
		Platform: platform, InstallRoot: root, ReleasesRoot: releases,
		Binary:          filepath.Join(root, "bin", "pb"),
		BinaryRollback:  filepath.Join(releases, "pb.rollback"),
		BinaryStaged:    filepath.Join(releases, "pb.staged"),
		UpdateStateRoot: filepath.Join(t.TempDir(), "updated"),
		UpdaterSocket:   filepath.Join(t.TempDir(), "updated-runtime", "control.sock"),
	}
	if runtime.GOOS == "windows" {
		layout.Binary += ".exe"
	}
	if err := os.MkdirAll(filepath.Dir(layout.Binary), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.Binary, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := layout.Validate(); err != nil {
		t.Fatal(err)
	}
	return layout
}

func TestDefaultLayoutsAreFixedAndBounded(t *testing.T) {
	for _, platform := range []string{"linux", "darwin", "windows"} {
		t.Run(platform, func(t *testing.T) {
			layout, err := DefaultLayout(platform)
			if err != nil {
				t.Fatal(err)
			}
			if err := layout.Validate(); err != nil || !withinForPlatform(platform, layout.InstallRoot, layout.Binary) || !withinForPlatform(platform, layout.ReleasesRoot, layout.BinaryRollback) {
				t.Fatalf("layout=%+v err=%v", layout, err)
			}
			if layout.Binary == layout.BinaryRollback || layout.Binary == layout.BinaryStaged || layout.BinaryRollback == layout.BinaryStaged {
				t.Fatalf("release retention paths overlap: %+v", layout)
			}
		})
	}
}

func TestDefaultWindowsLayoutUsesCanonicalSeparators(t *testing.T) {
	layout, err := DefaultLayout("windows")
	if err != nil {
		t.Fatal(err)
	}
	if layout.ReleasesRoot != `C:\Program Files\Paperboat\releases` || layout.Binary != `C:\Program Files\Paperboat\bin\pb.exe` || layout.BinaryRollback != `C:\Program Files\Paperboat\releases\pb.rollback.exe` {
		t.Fatalf("non-canonical Windows layout: %+v", layout)
	}
	for _, value := range []string{layout.ReleasesRoot, layout.Binary, layout.BinaryRollback, layout.BinaryStaged} {
		if strings.Contains(value, `\\`) {
			t.Fatalf("layout path contains a duplicate separator: %q", value)
		}
	}
}

func TestLayoutRejectsEscapingBinary(t *testing.T) {
	layout := canonicalLayout(t, "linux")
	layout.Binary = "/tmp/paperboat-updated"
	if err := layout.Validate(); !errors.Is(err, ErrInvalidDefinition) {
		t.Fatalf("escaping component err=%v", err)
	}
}

func TestServiceDefinitionUpgradeDoesNotRestartStableBinary(t *testing.T) {
	layout := canonicalLayout(t, "linux")
	control := &controller{}
	installer, err := New(Config{
		Platform: "linux", Kind: DaemonKind, ConfigRoot: t.TempDir(), Executable: layout.Binary,
		User: "alice", Group: "staff", Arguments: []string{"serve"}, UpgradeMode: UpgradeReload, Controller: control,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := installer.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := installer.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := control.applied; len(got) != 1 || got[0] {
		t.Fatalf("stable hostd restart flags=%v", got)
	}
}

func TestConfigApplyRestartsUnchangedDeclaration(t *testing.T) {
	layout := canonicalLayout(t, "linux")
	control := &controller{}
	installer, err := New(Config{
		Platform: "linux", Kind: ConfigKind, ConfigRoot: t.TempDir(), Executable: layout.Binary,
		User: "alice", Group: "staff", Arguments: []string{"daemon", "__runtime-config"}, Controller: control,
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := installer.Install(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(control.applied) != 2 || control.applied[0] || !control.applied[1] {
		t.Fatalf("config activation flags=%v", control.applied)
	}
}
