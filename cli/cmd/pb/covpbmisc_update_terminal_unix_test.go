//go:build !windows

package main

import (
	"testing"

	"github.com/creack/pty"
	"github.com/spf13/cobra"
)

func TestCovPbMiscUpdateInputIsTerminalPTY(t *testing.T) {
	master, terminal, err := pty.Open()
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer master.Close()
	defer terminal.Close()

	command := &cobra.Command{Use: "uninstall"}
	command.SetIn(terminal)
	if !updateInputIsTerminal(command) {
		t.Fatal("pty slave input not counted as a terminal; interactive uninstall would refuse to prompt")
	}
}
