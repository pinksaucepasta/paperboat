//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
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

// linuxTerminals is how each terminal program is handed a command; the first one installed is used.
var linuxTerminals = []struct {
	name string
	args []string
}{
	{"xdg-terminal-exec", nil}, {"x-terminal-emulator", []string{"-e"}}, {"gnome-terminal", []string{"--"}},
	{"ptyxis", []string{"--"}}, {"kgx", []string{"--"}}, {"konsole", []string{"-e"}}, {"xfce4-terminal", []string{"-x"}},
	{"mate-terminal", []string{"-x"}}, {"tilix", []string{"-e"}}, {"kitty", nil}, {"alacritty", []string{"-e"}},
	{"wezterm", []string{"start", "--"}}, {"foot", nil}, {"xterm", []string{"-e"}},
}

// holdOnFailure keeps the window open when the command fails, so its message can be read.
const holdOnFailure = `"$0" "$@" || { printf '\nPress Enter to close.'; read -r _; }`

func openTerminal(argv []string) error {
	if runtime.GOOS == "darwin" {
		return openMacTerminal(argv)
	}
	terminals := linuxTerminals
	if own := os.Getenv("TERMINAL"); own != "" { // the person's own choice goes first
		terminals = append(terminals[:0:0], terminals...)
		terminals = append([]struct {
			name string
			args []string
		}{{own, []string{"-e"}}}, terminals...)
	}
	for _, terminal := range terminals {
		path, err := exec.LookPath(terminal.name)
		if err != nil {
			continue
		}
		args := append(append([]string{}, terminal.args...), "/bin/sh", "-c", holdOnFailure)
		command := exec.Command(path, append(args, argv...)...)
		if err := command.Start(); err != nil {
			return fmt.Errorf("open %s: %w", terminal.name, err)
		}
		go func() { _ = command.Wait() }()
		return nil
	}
	return errNoTerminal
}

// openMacTerminal hands a .command file to the terminal that opens those (Terminal unless the person chose another);
// unlike telling Terminal through AppleScript, this needs no permission prompt.
func openMacTerminal(argv []string) error {
	//paperboat:allow-source-policy atomic-replacement owner=menu-bar reason=new-private-script-that-removes-itself
	file, err := os.CreateTemp("", "paperboat-*.command")
	if err != nil {
		return err
	}
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = shellQuote(arg)
	}
	_, err = fmt.Fprintf(file, "#!/bin/sh\nrm -f -- \"$0\"\n/bin/sh -c %s %s\n", shellQuote(holdOnFailure), strings.Join(quoted, " "))
	err = errors.Join(err, file.Chmod(0o700), file.Close())
	if err == nil {
		var output []byte
		if output, err = exec.Command("/usr/bin/open", file.Name()).CombinedOutput(); err != nil {
			err = fmt.Errorf("open a terminal: %s", lastLine(strings.TrimSpace(string(output))))
		}
	}
	if err != nil {
		_ = os.Remove(file.Name())
	}
	return err
}
