//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/processlaunch"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"golang.org/x/sys/windows"
)

// trayCommand is a pb child of the menu: no console window (the menu has none to share).
func trayCommand(ctx context.Context, executable string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, executable, args...)
	processlaunch.ConfigureBackground(command)
	return command
}

// trayElevated runs executable with args through the UAC prompt, as pb's own escalation does.
func trayElevated(ctx context.Context, executable string, args ...string) error {
	code, err := elevation.RerunElevated(ctx, executable, args)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("pb %v ended with exit code %d", args, code)
	}
	return nil
}

// openTerminal opens a console window (Windows Terminal where that is the default) that runs argv, and keeps it open
// when the command fails. ShellExecute gives the window its own input and output, which a child of the menu has not.
func openTerminal(argv []string) error {
	line, err := terminalCommandLine(argv)
	if err != nil {
		return err
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	var words [4]*uint16
	for i, word := range []string{"open", filepath.Join(system, "cmd.exe"), line, home} {
		if words[i], err = windows.UTF16PtrFromString(word); err != nil {
			return err
		}
	}
	if err := windows.ShellExecute(0, words[0], words[1], words[2], words[3], windows.SW_SHOWNORMAL); err != nil {
		return fmt.Errorf("open a terminal: %w", err)
	}
	return nil
}

// terminalCommandLine is cmd.exe's arguments for argv: the program quoted, then arguments that carry no character cmd
// reads as its own (a machine name never does).
func terminalCommandLine(argv []string) (string, error) {
	line := `"` + argv[0] + `"`
	for _, arg := range argv[1:] {
		if strings.ContainsAny(arg, " \t\r\n\"&|<>^()%!") {
			return "", fmt.Errorf("%q cannot be passed to a terminal; run pb connect yourself", arg)
		}
		line += " " + arg
	}
	return `/d /s /c "` + line + ` || pause"`, nil
}
