package windowsopenssh

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pb uninstall says it kept OpenSSH only from a valid record that pairing wrote; anything else reads as no record.
func TestReadInstallRecordAcceptsOnlyAValidRecord(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "OpenSSH")
	body, err := encodeInstallRecord(InstallRecord{Schema: 1, Version: ApprovedVersion, InstallRoot: root, InstalledAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if record, ok := ReadInstallRecord(write("good.json", body)); !ok || record.InstallRoot != root || record.Version != ApprovedVersion {
		t.Fatalf("valid record = %+v, %v", record, ok)
	}
	for name, data := range map[string][]byte{
		"schema.json":   []byte(`{"schema":2,"install_root":"` + filepath.ToSlash(root) + `"}`),
		"relative.json": []byte(`{"schema":1,"install_root":"OpenSSH"}`),
		"broken.json":   []byte(`{`),
		"large.json":    []byte(`{"schema":1,"pad":"` + strings.Repeat("x", installRecordMaxBytes) + `"}`),
	} {
		if _, ok := ReadInstallRecord(write(name, data)); ok {
			t.Errorf("%s read as a record", name)
		}
	}
	if _, ok := ReadInstallRecord(filepath.Join(dir, "missing.json")); ok {
		t.Error("a missing record read as present")
	}
	if _, ok := ReadInstallRecord("relative.json"); ok {
		t.Error("a relative path read as a record")
	}
	if config := DefaultConfig(nil); filepath.Base(config.InstallRecordPath) != InstallRecordName || filepath.Base(filepath.Dir(config.InstallRecordPath)) != "Paperboat" {
		t.Fatalf("record path %q", config.InstallRecordPath)
	}
}

// G-33: a Windows runner has the System32 OpenSSH capability; the package pairing installs is still Paperboat's.
func TestPaperboatInstallsFromMissingOrCapabilityOnly(t *testing.T) {
	for class, want := range map[InstallationClass]bool{
		InstallationMissing: true, InstallationWindowsCapability: true,
		InstallationPaperboatApproved: false, InstallationDifferentWinget: false, InstallationThirdParty: false,
		InstallationUntrusted: false, InstallationConflicting: false,
	} {
		if got := paperboatInstalls(class); got != want {
			t.Errorf("%s: %v, want %v", class, got, want)
		}
	}
}
