//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// trayCommand is a pb child of the menu: no input, its own output.
func trayCommand(ctx context.Context, executable string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, executable, args...)
}

// trayElevated runs executable with args as root through the desktop's own password prompt: macOS's administrator
// dialog (osascript), polkit's on Linux (pkexec). Cancelling the prompt is an error.
func trayElevated(ctx context.Context, executable string, args ...string) error {
	var command *exec.Cmd
	if runtime.GOOS == "darwin" {
		line := shellQuote(executable)
		for _, arg := range args {
			line += " " + shellQuote(arg)
		}
		script := fmt.Sprintf("do shell script %s with prompt %s with administrator privileges",
			appleScriptString(line), appleScriptString("Paperboat needs your password to set up browser HTTPS."))
		command = exec.CommandContext(ctx, "/usr/bin/osascript", "-e", script)
	} else {
		pkexec, err := exec.LookPath("pkexec")
		if err != nil {
			return errors.New("this desktop has no password prompt for administrator tasks (pkexec); run `sudo pb trust` in a terminal")
		}
		command = exec.CommandContext(ctx, pkexec, append([]string{executable}, args...)...)
	}
	output, err := command.CombinedOutput()
	if err != nil {
		if message := strings.TrimSpace(string(output)); message != "" {
			return errors.New(lastLine(message))
		}
		return err
	}
	return nil
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'" }

func appleScriptString(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`
}
