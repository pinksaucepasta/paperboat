//go:build linux

package daemoncmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/spf13/cobra"
)

func hasServiceManager() bool { return systemenv.Host(runtime.GOOS).Systemd() }

// runDetachedDaemonStart: a Linux container without an init.
func runDetachedDaemonStart(command *cobra.Command, progress io.Writer) error {
	configPath, _ := command.Flags().GetString("config")
	keyPath := configPath
	if keyPath == "" {
		keyPath, _ = config.DefaultPath()
	}
	logPath := daemonStartLogPath(os.TempDir(), os.Geteuid())
	env := systemenv.Host(runtime.GOOS)
	if err := (daemonStarter{
		running: func() bool { return foregroundDaemonRunning("/proc", os.Getpid(), os.Geteuid()) },
		spawn:   func() error { return spawnDetached(command, configPath, logPath) },
		ready:   func() bool { return recipeEnvReady(keyPath, env) },
		logPath: logPath,
	}).start(command.Context(), progress, daemonStartWait, 500e6); err != nil {
		return err
	}
	return StartContainerSupervisor(command.Context(), configPath) // its admin socket answers
}

// StartContainerSupervisor starts `pb daemon --foreground` (paperboatd, the container's one service) detached when
// none runs for this account, and returns once its admin socket answers: what a command that needs the service
// (pb pair from a recipe) does in a container without an init.
func StartContainerSupervisor(ctx context.Context, configPath string) error {
	logPath := daemonStartLogPath(os.TempDir(), os.Geteuid())
	return startContainerSupervisor(ctx, func() bool { return foregroundDaemonRunning("/proc", os.Getpid(), os.Geteuid()) },
		func() error { return spawnForegroundDaemon(configPath, logPath, hostruntimecmd.PairingFollowsEnv+"=1") }, logPath)
}

// containerSupervisorWait bounds the wait for the admin socket; the poll interval is a variable for tests.
var (
	containerSupervisorWait = 30 * time.Second
	containerSupervisorPoll = 250 * time.Millisecond
)

func startContainerSupervisor(ctx context.Context, running func() bool, spawn func() error, logPath string) error {
	if !running() {
		if err := spawn(); err != nil {
			return fmt.Errorf("start the Paperboat service: %w", err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, containerSupervisorWait)
	defer cancel()
	ticker := time.NewTicker(containerSupervisorPoll)
	defer ticker.Stop()
	for {
		if _, err := adminCall(ctx, adminapi.Request{Op: adminapi.OpStatus}); !errors.Is(err, adminapi.ErrUnavailable) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the Paperboat service did not answer within %s; its output is in %s", containerSupervisorWait, logPath)
		case <-ticker.C:
		}
	}
}

// spawnDetached pairs from PB_RECIPE first (a no-op on a paired machine): the pairing enrolls this machine as the
// invoking user and starts its daemon and supervisor detached. Only when none runs after it is one started here.
func spawnDetached(command *cobra.Command, configPath, logPath string) error {
	if strings.TrimSpace(os.Getenv("PB_RECIPE")) != "" {
		if err := pairFromRecipe(command, configPath); err != nil {
			return fmt.Errorf("pairing from PB_RECIPE failed: %w", err)
		}
		if foregroundDaemonRunning("/proc", os.Getpid(), os.Geteuid()) {
			return nil
		}
	}
	return spawnForegroundDaemon(configPath, logPath)
}

// pairFromRecipe runs `pb pair` (which reads PB_RECIPE) in this process's terminal; a variable for tests.
var pairFromRecipe = func(command *cobra.Command, configPath string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{"pair"}
	if configPath != "" {
		args = append([]string{"--config", configPath}, args...)
	}
	pair := exec.CommandContext(command.Context(), self, args...)
	pair.Stdout, pair.Stderr = command.ErrOrStderr(), command.ErrOrStderr()
	return pair.Run()
}

// foregroundDaemonRunning finds a `pb daemon --foreground` process of uid other than self.
func foregroundDaemonRunning(proc string, self, uid int) bool {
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
		// only this user's own supervisor: another uid's (or a process named like it) is not ours
		info, err := os.Stat(filepath.Join(proc, entry.Name()))
		if err == nil && isForegroundDaemonCmdline(data) && info.Sys().(*syscall.Stat_t).Uid == uint32(uid) {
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

func spawnForegroundDaemon(configPath, logPath string, environment ...string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{"daemon", "--foreground"}
	if configPath != "" {
		args = append([]string{"--config", configPath}, args...)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	command := exec.Command(self, args...)
	command.Args[0] = "pb" // the name `pb daemon start` and `pb uninstall` look for
	command.Env = append(os.Environ(), environment...)
	command.Stdout, command.Stderr = logFile, logFile
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return err
	}
	return command.Process.Release()
}

// daemonStartLogPath is per account: the log is owner-only, so one shared name made every other user's
// `pb daemon start` fail to open it once the first had created it.
func daemonStartLogPath(tmp string, uid int) string {
	return filepath.Join(tmp, "paperboat-daemon-"+strconv.Itoa(uid)+".log")
}

// RemoveStartLog removes what this account's detached daemon wrote, once it is stopped.
func RemoveStartLog() error {
	if err := os.Remove(daemonStartLogPath(os.TempDir(), os.Geteuid())); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
