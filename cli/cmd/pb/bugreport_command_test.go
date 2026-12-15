package main

import (
	"bytes"
	"strings"
	"testing"

	bugreportpkg "github.com/pinksaucepasta/paperboat/cli/internal/bugreport"
)

// One way only: plain pb bugreport uploads, --local keeps it here, --upload no longer exists.
func TestBugreportFlags(t *testing.T) {
	command, _, err := newRootCommand().Find([]string{"bugreport"})
	if err != nil || command.Flags().Lookup("local") == nil || command.Flags().Lookup("record") == nil || command.Flags().Lookup("upload") != nil {
		t.Fatalf("flags: local=%v record=%v upload=%v err=%v", command.Flags().Lookup("local"), command.Flags().Lookup("record"), command.Flags().Lookup("upload"), err)
	}
	if lookup := command.Flags().Lookup("local"); lookup.DefValue != "false" {
		t.Fatalf("--local must be off by default, got %q", lookup.DefValue)
	}
}

func TestWriteBugreportResult(t *testing.T) {
	result := bugreportpkg.Result{BundlePath: "/tmp/bundle.zip", Categories: []string{"manifest", "status"}, Bytes: 42, CorrelationID: "support_x", ServerCorrelationID: "support_x"}
	var local bytes.Buffer
	writeBugreportResult(&local, result)
	if !strings.Contains(local.String(), "Bundle: /tmp/bundle.zip") || strings.Contains(local.String(), "Support reference") {
		t.Fatalf("local output %q", local.String())
	}
	result.Uploaded = true
	var uploaded bytes.Buffer
	writeBugreportResult(&uploaded, result)
	if !strings.Contains(uploaded.String(), "Support reference: support_x") || !strings.Contains(uploaded.String(), "manifest, status (42 bytes)") {
		t.Fatalf("uploaded output %q", uploaded.String())
	}
}
