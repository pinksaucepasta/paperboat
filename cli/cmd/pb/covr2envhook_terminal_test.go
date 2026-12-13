package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// writeEnvHookNotice writes the exact message to the terminal when one can
// be opened, and stays silent (creating nothing) when it cannot: the hook
// runs at every shell start, so a missing terminal must never fail or
// litter the filesystem.
func TestCovR2EnvHookWriteEnvHookNoticeWritesToTerminalAndStaysSilentWithoutOne(t *testing.T) {
	const msg = "Paperboat ENV not loaded: boom. Run `pb env hook --status`.\n"

	terminal := filepath.Join(t.TempDir(), "tty")
	if err := os.WriteFile(terminal, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writeEnvHookNotice(terminal, msg)
	data, err := os.ReadFile(terminal)
	if err != nil || string(data) != msg {
		t.Fatalf("terminal contents = %q, err %v; want exactly %q", data, err, msg)
	}

	missingDir := filepath.Join(t.TempDir(), "no-such-dir")
	writeEnvHookNotice(filepath.Join(missingDir, "tty"), msg)
	if _, err := os.Stat(missingDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing-terminal path created its directory: stat err %v", err)
	}

	dir := t.TempDir()
	writeEnvHookNotice(dir, msg)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("directory-as-terminal: entries %v err %v, want an untouched empty directory", entries, err)
	}
}
