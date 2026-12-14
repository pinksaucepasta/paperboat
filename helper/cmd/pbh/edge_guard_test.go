package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pbh doctor fails an edge node without nftables, so install must refuse it before it installs anything.
func TestInstallRefusesAnEdgeHostWithoutNftables(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := requireNft(); err == nil || !strings.Contains(err.Error(), "install nftables") {
		t.Fatalf("a host without nft was accepted: %v", err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "nft"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if err := requireNft(); err != nil {
		t.Fatal(err)
	}
}
