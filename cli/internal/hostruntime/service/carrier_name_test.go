package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// windowsCarrierExecutable writes the real executable file New validates (NewPending, which allowed a
// not-yet-published binary, is gone: recovery before publication has no live caller).
func windowsCarrierExecutable(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pb.exe")
	if err := os.WriteFile(path, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// Windows carriers run one service per generation, like session owners, so an update's standby candidate runs
// beside the serving one (W21 Part A).
func TestWindowsCarrierGenerationNames(t *testing.T) {
	generation := "0123456789abcdef0123456789abcdef"
	name, err := WindowsCarrierName(generation)
	if err != nil || name != "PaperboatCarrier-"+generation {
		t.Fatalf("name %q err %v", name, err)
	}
	if got, valid := windowsCarrierNameGeneration(name); !valid || got != generation {
		t.Fatalf("generation %q %v", got, valid)
	}
	for _, bad := range []string{"PaperboatCarrier-", "PaperboatCarrier-" + generation + "x", "PaperboatCarrier-bad space-" + generation, "PaperboatSessionOwner-system-" + generation} {
		if _, valid := windowsCarrierNameGeneration(bad); valid {
			t.Fatalf("%q accepted as a carrier generation", bad)
		}
	}
	if _, err := WindowsCarrierName(""); err == nil {
		t.Fatal("a carrier without a generation was named")
	}
}

func TestWindowsCarrierGenerationInstallerPath(t *testing.T) {
	generation := "0123456789abcdef0123456789abcdef"
	installer, err := New(Config{Platform: "windows", Kind: CarrierKind, Generation: generation, ConfigRoot: t.TempDir(), Executable: windowsCarrierExecutable(t), User: "Paperboat", Group: "Paperboat",
		Arguments: []string{"daemon", "__runtime-carrier", "--generation", generation}, Controller: WindowsController{}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "PaperboatCarrier-" + generation + ".json"; !strings.HasSuffix(installer.DefinitionPath(), want) {
		t.Fatalf("definition %q, want one named %q", installer.DefinitionPath(), want)
	}
}

// W21 Part B: hostd runs one service per generation on Windows, so an update's hostd starts beside the serving one.
func TestWindowsHostdGenerationNames(t *testing.T) {
	generation := "0123456789abcdef0123456789abcdef"
	name, err := WindowsHostdName(generation)
	if err != nil || name != "PaperboatHostd-"+generation {
		t.Fatalf("name %q err %v", name, err)
	}
	if got, valid := windowsHostdNameGeneration(name); !valid || got != generation {
		t.Fatalf("generation %q %v", got, valid)
	}
	for _, bad := range []string{"PaperboatHostd-", "PaperboatCarrier-" + generation, "PaperboatHostd-bad space-" + generation} {
		if _, valid := windowsHostdNameGeneration(bad); valid {
			t.Fatalf("%q accepted as a hostd generation", bad)
		}
	}
	installer, err := New(Config{Platform: "windows", Kind: HostdKind, Generation: generation, ConfigRoot: t.TempDir(), Executable: windowsCarrierExecutable(t), User: "Paperboat", Group: "Paperboat",
		Arguments: []string{"daemon", "__runtime-hostd", "--generation", generation}, Controller: WindowsController{}})
	if err != nil || !strings.HasSuffix(installer.DefinitionPath(), name+".json") {
		t.Fatalf("installer %v err %v", installer, err)
	}
	if _, err := New(Config{Platform: "windows", Kind: HostdKind, ConfigRoot: t.TempDir(), Executable: windowsCarrierExecutable(t), User: "Paperboat", Group: "Paperboat",
		Arguments: []string{"daemon", "__runtime-hostd"}, Controller: WindowsController{}}); err == nil {
		t.Fatal("a Windows hostd without a generation was declared")
	}
}

func TestWindowsUpdaterName(t *testing.T) {
	if WindowsUpdaterName != "PaperboatUpdated" {
		t.Fatalf("name %q", WindowsUpdaterName)
	}
}
