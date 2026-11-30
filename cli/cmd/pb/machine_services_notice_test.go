package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
)

func TestMachineServicesNoticeWarningLine(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", root)
	var out bytes.Buffer
	writeMachineServicesNotice(&out)
	if out.Len() != 0 {
		t.Fatalf("no notice file must print nothing: %q", out.String())
	}
	path := filepath.Join(root, "runtime", runtime.MachineServicesNoticeFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	line := "Services from this machine aren't shared: you can share services from up to 128 machines."
	if err := os.WriteFile(path, []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeMachineServicesNotice(&out)
	if out.String() != "Warning: "+line+"\n" {
		t.Fatalf("warning = %q", out.String())
	}
	if err := os.WriteFile(path, []byte("bad\x1b[2Jline"), 0o644); err != nil {
		t.Fatal(err)
	}
	if machineServicesNotice(root) != "" {
		t.Fatal("a notice with control characters must not be printed")
	}
}
