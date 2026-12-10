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
		HostdSocket:     filepath.Join(t.TempDir(), "hostd", "hostd.sock"),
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
		Platform: "linux", Kind: HostdKind, Generation: testGeneration(HostdKind), ConfigRoot: t.TempDir(), Executable: layout.Binary,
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

func TestComponentControllerUsesStableRoleServiceNames(t *testing.T) {
	for _, test := range []struct {
		platform string
		kind     string
		want     string
	}{
		{platform: "linux", kind: HostdKind, want: "paperboat-hostd-" + testGeneration(HostdKind) + ".service"},
		{platform: "linux", kind: UpdaterKind, want: "paperboat-updated.service"},
		{platform: "darwin", kind: HostdKind, want: HostdLabel + "." + testGeneration(HostdKind)},
		{platform: "darwin", kind: UpdaterKind, want: UpdaterLabel},
	} {
		t.Run(test.platform+"_"+test.kind, func(t *testing.T) {
			controller, err := ComponentController(test.platform, test.kind, 0, ExecRunner{})
			if test.kind == HostdKind {
				if _, fixed := ComponentController(test.platform, test.kind, 0, ExecRunner{}); fixed == nil {
					t.Fatal("hostd has a fixed unit beside its generations")
				}
				controller, err = HostdController(test.platform, testGeneration(HostdKind), 0, ExecRunner{})
			}
			if err != nil {
				t.Fatal(err)
			}
			switch value := controller.(type) {
			case SystemdController:
				if value.Unit != test.want {
					t.Fatalf("unit=%q want=%q", value.Unit, test.want)
				}
			case LaunchdController:
				if value.Label != test.want {
					t.Fatalf("label=%q", value.Label)
				}
			default:
				t.Fatalf("controller=%T", controller)
			}
		})
	}
	if controller, err := ComponentController("windows", HostdKind, 501, ExecRunner{}); err != nil {
		t.Fatalf("windows controller err=%v", err)
	} else if _, ok := controller.(WindowsController); !ok {
		t.Fatalf("windows controller=%T", controller)
	}
}

func TestWindowsServiceLabelsNamePaperboat(t *testing.T) {
	for _, kind := range []string{WorkerKind, HostKind, HostdKind, UpdaterKind, ConfigKind, DaemonKind, CarrierKind} {
		display, description := windowsServiceLabels(kind)
		if !strings.HasPrefix(display, "Paperboat (") || !strings.HasSuffix(display, ")") || !strings.HasPrefix(description, "Paperboat ") || strings.Contains(display, "pb") {
			t.Errorf("kind %q: display=%q description=%q", kind, display, description)
		}
	}
}
