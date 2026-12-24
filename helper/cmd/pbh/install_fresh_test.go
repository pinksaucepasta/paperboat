package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// The release installer places the runtime binary before pbh install runs. A
// pbh that runs without it must say which path is missing and write nothing.
func TestServicePackageBinaryNamesMissingPath(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "pbh")
	err := servicePackageBinary(missing)
	var owned commandError
	if !errors.As(err, &owned) || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing runtime binary: %v", err)
	}
	if !strings.Contains(err.Error(), missing) {
		t.Fatalf("missing runtime binary message does not name the path: %v", err)
	}
	if !strings.Contains(err.Error(), "release installer") {
		t.Fatalf("missing runtime binary message omits the remedy: %v", err)
	}
}

func TestDiscardFreshInstallRemovesOnlyInstallationFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "protected")
	if err := discardFreshInstall(dir); err != nil {
		t.Fatalf("absent state directory: %v", err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	installation := []string{"selfhost.json", "images.json", "tls.crt", "tls.key", ".selfhost.lock", "control-ca-0123456789abcdef.pem"}
	for _, name := range append(installation, "operator-notes.txt") {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := discardFreshInstall(dir); err != nil {
		t.Fatalf("discard: %v", err)
	}
	for _, name := range installation {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s survived a failed first install: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "operator-notes.txt")); err != nil {
		t.Fatalf("unrelated file was removed: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "operator-notes.txt")); err != nil {
		t.Fatal(err)
	}
	if err := discardFreshInstall(dir); err != nil {
		t.Fatalf("empty directory: %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("empty state directory was kept: %v", err)
	}
}

// A first install whose trust files are refused must leave no state behind,
// so a rerun with corrected files is a first install again.
func TestFreshInstallRefusedAfterStagingLeavesNoState(t *testing.T) {
	source := t.TempDir()
	notCertificate := filepath.Join(source, "control-ca.pem")
	if err := os.WriteFile(notCertificate, []byte("not a certificate"), 0644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "protected")
	fs := joinFlags(t, newJoinServer(t), "--endpoint-host", "203.0.113.10", "--claim-listen", "[::]:7277")
	config, err := freshInstallConfig(t.Context(), fs, containers.JoinTarget{Region: "europe", Name: "Frankfurt"})
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.Set("control-ca", notCertificate); err != nil {
		t.Fatal(err)
	}
	if _, err := stageInstallFiles(dir, fs, config); err == nil || !strings.Contains(err.Error(), notCertificate) {
		t.Fatalf("install accepted an invalid control CA: %v", err)
	}
	if err := discardFreshInstall(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		entries, _ := os.ReadDir(dir)
		t.Fatalf("refused first install left state behind: %v %v", fmt.Sprint(len(entries)), err)
	}
}
