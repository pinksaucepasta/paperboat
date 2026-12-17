//go:build windows

package main

import (
	"context"
	"fmt"
	"os/exec"

	"github.com/pinksaucepasta/paperboat/cli/internal/processlaunch"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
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
