//go:build linux

package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// A root machine without systemd (a container) runs Paperboat as pb daemon --foreground. When the one-liner or
// pb login enrolls such a machine, StartForegroundDaemon starts that supervisor itself, so pasting the console's
// command is the only step: detached in a new session, running until the container stops. pb daemon --foreground
// stays the entrypoint form for a container that should start Paperboat itself.
var (
	foregroundLockPath   = "/run/paperboat-foreground.lock"
	foregroundLogDir     = "/var/log/paperboat"
	foregroundStartLimit = foregroundPairLimit + time.Minute
)

// NoInitNote is printed when Paperboat runs detached because the container has no process supervisor.
const NoInitNote = "This container has no service manager: Paperboat runs until the container stops.\n" +
	"To start it with the container, add `pb daemon --foreground` to the Dockerfile CMD/ENTRYPOINT (or the docker run / compose command).\n" +
	"The machine's sign-in is kept across docker restart; to keep the same machine when the container is re-created, mount a volume at " + foregroundStateDir + "."

// foregroundStateDir is pb daemon --foreground's state root (foregroundState), named in the note.
const foregroundStateDir = "/var/lib/paperboat"

// lockForeground takes the one-supervisor lock that pb daemon --foreground holds for its lifetime. held is false
// when another supervisor has it. A /run that cannot hold the file (a read-only root) skips the lock: the
// supplied image runs one supervisor as its entrypoint and needs none.
func lockForeground() (lock *os.File, held bool, err error) {
	file, err := os.OpenFile(foregroundLockPath, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, true, nil
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, true, nil
	}
	return file, true, nil
}

// ForegroundRunning reports a pb daemon --foreground already running on this machine.
func ForegroundRunning() bool {
	lock, held, _ := lockForeground()
	if lock != nil {
		lock.Close()
	}
	return !held
}

// StartForegroundDaemon starts pb daemon --foreground on a root machine without systemd, enrolling it with token
// on its first start, and waits until the machine is enrolled and its supervisor runs. A supervisor that already
// runs is left alone (no second daemon). controlURL is optional (the build's server otherwise).
func StartForegroundDaemon(ctx context.Context, token, controlURL string, stderr io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("starting Paperboat without systemd needs root")
	}
	if ForegroundRunning() {
		_, err := fmt.Fprintln(stderr, "Paperboat is already running on this machine (pb daemon --foreground); no second daemon was started.")
		return err
	}
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.EvalSymlinks(executable)
	}
	if err != nil {
		return fmt.Errorf("resolving the pb executable failed: %w", err)
	}
	if err := os.MkdirAll(foregroundLogDir, 0o700); err != nil {
		return fmt.Errorf("creating %s failed: %w", foregroundLogDir, err)
	}
	logPath := filepath.Join(foregroundLogDir, "daemon.log")
	exited, err := startDetachedForeground(executable, controlURL, token, logPath)
	if err != nil {
		return err
	}
	waitCtx, cancel := context.WithTimeout(ctx, foregroundStartLimit)
	defer cancel()
	done := StartWaitStep(stderr, "Starting Paperboat and adding this machine...")
	err = awaitForegroundEnrolled(waitCtx, exited)
	done(err == nil)
	if err != nil {
		return fmt.Errorf("%w; its log is %s:\n%s", err, logPath, logTail(logPath, 2048))
	}
	_, err = fmt.Fprintln(stderr, NoInitNote)
	return err
}

// startDetachedForeground starts pb daemon --foreground in its own session (no controlling terminal, so the
// installer's shell exiting does not stop it), with its output in Paperboat's log file. The returned channel
// reports its exit.
func startDetachedForeground(executable, controlURL, token, logPath string) (<-chan error, error) {
	logFile, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening %s failed: %w", logPath, err)
	}
	defer logFile.Close()
	set := map[string]string{"PAPERBOAT_ENROLLMENT_CREDENTIAL": token}
	if controlURL != "" {
		set["PAPERBOAT_CONTROL_URL"] = controlURL
	}
	command := exec.Command(executable, "daemon", "--foreground")
	command.Env = foregroundEnvironment(os.Environ(), set, "PAPERBOAT_ENROLLMENT_CREDENTIAL_ENV", "NOTIFY_SOCKET")
	command.Dir = "/"
	command.Stdout, command.Stderr = logFile, logFile
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// The supervisor creates directories its runtime user must read: a restrictive umask from the caller's shell
	// (umask 077) left them root-only and the machine never came online. Start it with the usual 022.
	previous := syscall.Umask(0o022)
	err = command.Start()
	syscall.Umask(previous)
	if err != nil {
		return nil, fmt.Errorf("starting pb daemon --foreground failed: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	return exited, nil
}

// awaitForegroundEnrolled waits until the supervisor holds its lock and the machine identity is enrolled.
func awaitForegroundEnrolled(ctx context.Context, exited <-chan error) error {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		if ForegroundRunning() {
			if _, err := enrollment.LoadRuntimeIdentityForRenewal(foregroundRuntime, serverclock.Now().UTC()); err == nil {
				return nil
			}
		}
		select {
		case err := <-exited:
			if err == nil {
				err = errors.New("exit 0")
			}
			return fmt.Errorf("pb daemon --foreground stopped before the machine was added (%v)", err)
		case <-ctx.Done():
			return errors.New("the machine was not added in time")
		case <-ticker.C:
		}
	}
}

// logTail is the last limit bytes of path, for a failure report.
func logTail(path string, limit int64) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	if info, err := file.Stat(); err == nil && info.Size() > limit {
		_, _ = file.Seek(-limit, io.SeekEnd)
	}
	body, _ := io.ReadAll(io.LimitReader(file, limit))
	return string(body)
}
