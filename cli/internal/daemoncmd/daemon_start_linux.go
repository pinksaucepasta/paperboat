//go:build linux

package daemoncmd

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/spf13/cobra"
)

// foregroundCannotEnroll is a variable so tests choose the answer.
var foregroundCannotEnroll = hostruntimecmd.ForegroundCannotEnroll

func hasServiceManager() bool { return systemenv.Host(runtime.GOOS).Systemd() }

// runDetachedDaemonStart: a Linux container without an init.
func runDetachedDaemonStart(command *cobra.Command) error {
	configPath, _ := command.Flags().GetString("config")
	keyPath := configPath
	if keyPath == "" {
		keyPath, _ = config.DefaultPath()
	}
	// An unenrolled daemon with no token only exits; never report it as running (G-35).
	if !foregroundDaemonRunning("/proc", os.Getpid()) && foregroundCannotEnroll(os.Getenv) {
		return errors.New("this machine is not paired and no enrollment token was given, so Paperboat was not started. Run: PAPERBOAT_ENROLLMENT_CREDENTIAL=<token from pb machine add> pb daemon start")
	}
	logPath := filepath.Join(os.TempDir(), "paperboat-daemon.log")
	env := systemenv.Host(runtime.GOOS)
	return daemonStarter{
		running: func() bool { return foregroundDaemonRunning("/proc", os.Getpid()) },
		spawn:   func() error { return spawnForegroundDaemon(configPath, logPath) },
		ready:   func() bool { return recipeEnvReady(keyPath, env) },
		logPath: logPath,
	}.start(command.Context(), command.ErrOrStderr(), daemonStartWait, 500e6)
}

// foregroundDaemonRunning finds a `pb daemon --foreground` process other than self.
func foregroundDaemonRunning(proc string, self int) bool {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == self {
			continue
		}
		data, err := os.ReadFile(filepath.Join(proc, entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		if isForegroundDaemonCmdline(data) {
			return true
		}
	}
	return false
}

func isForegroundDaemonCmdline(data []byte) bool {
	argv := strings.Split(string(bytes.TrimRight(data, "\x00")), "\x00")
	if len(argv) < 3 || filepath.Base(argv[0]) != "pb" {
		return false
	}
	daemon, foreground := false, false
	for _, arg := range argv[1:] {
		if arg == "--" {
			break
		}
		daemon = daemon || arg == "daemon"
		foreground = foreground || arg == "--foreground"
	}
	return daemon && foreground
}

func spawnForegroundDaemon(configPath, logPath string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{"daemon", "--foreground"}
	if configPath != "" {
		args = append([]string{"--config", configPath}, args...)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	command := exec.Command(self, args...)
	command.Args[0] = "pb" // the name `pb daemon start` and `pb uninstall` look for
	command.Stdout, command.Stderr = logFile, logFile
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return err
	}
	return command.Process.Release()
}
