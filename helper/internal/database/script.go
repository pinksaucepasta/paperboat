package database

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

//go:embed backup.sh
var backupScript []byte

const scriptPath = "/usr/local/sbin/paperboat-backup"

// errRestartNeeded: setup turned archiving on, which PostgreSQL only takes over at a restart.
var errRestartNeeded = errors.New("PostgreSQL needs a restart")

// scriptError is a failed step of the script: the last line it printed says why, in words.
type scriptError struct {
	step, line string
	output     string // all it printed at the end, to recognise a cause; never shown
}

func (e *scriptError) Error() string { return e.step + ": " + e.line }

// installScript puts the script of this pbh in place, and leaves an equal one alone.
func installScript() error {
	if now, err := os.ReadFile(scriptPath); err == nil && bytes.Equal(now, backupScript) {
		return nil
	}
	if err := containers.WritePrivateFile(scriptPath, backupScript); err != nil {
		return err
	}
	return os.Chmod(scriptPath, 0o755)
}

// tail keeps the end of what a program prints.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if extra := len(t.b) - 16<<10; extra > 0 {
		t.b = t.b[extra:]
	}
	return len(p), nil
}

// runScript runs one step of the script with stdin and copies what it says to out. The result is what it printed on stdout.
// release is noted on a backup it makes.
func runScript(ctx context.Context, out io.Writer, stdin, release string, args ...string) (string, error) {
	if err := installScript(); err != nil {
		return "", fmt.Errorf("install the backup program: %w", err)
	}
	cmd := exec.CommandContext(ctx, scriptPath, args...)
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8", "HOME=/root", "RELEASE=" + release}
	cmd.Stdin = strings.NewReader(stdin)
	// Stopped with everything it started; it then returns to the database that was there before a restore.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Minute
	var stdout bytes.Buffer
	last := &tail{}
	cmd.Stdout, cmd.Stderr = io.MultiWriter(&stdout, last), io.MultiWriter(out, last)
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 3 && args[0] == "setup" {
		return "", errRestartNeeded
	}
	if err != nil {
		text := strings.TrimSpace(string(last.b))
		line := text[strings.LastIndexByte(text, '\n')+1:]
		if _, after, ok := strings.Cut(line, "paperboat-backup: "); ok {
			line = after
		}
		if line == "" {
			line = err.Error()
		}
		return "", &scriptError{step: "paperboat-backup " + args[0], line: line, output: text}
	}
	return stdout.String(), nil
}
