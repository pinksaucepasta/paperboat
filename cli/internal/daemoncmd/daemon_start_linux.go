//go:build linux

package daemoncmd

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/spf13/cobra"
)

func daemonStartCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "start",
		Short: "Start the Paperboat daemon in the background (a container without an init) and return once it has the recipe ENV",
		Long:  "Starts pb daemon --foreground detached and returns once it runs and, on a machine paired from a recipe, has loaded the recipe's ENV. In a container: pb daemon start && pb env run -- npm start. Does nothing when the daemon already runs.",
		Args:  commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			configPath, _ := command.Flags().GetString("config")
			keyPath := configPath
			if keyPath == "" {
				keyPath, _ = config.DefaultPath()
			}
			logPath := filepath.Join(os.TempDir(), "paperboat-daemon.log")
			env := systemenv.Host(runtime.GOOS)
			return daemonStarter{
				running: func() bool { return foregroundDaemonRunning("/proc", os.Getpid()) },
				spawn:   func() error { return spawnForegroundDaemon(configPath, logPath) },
				ready:   func() bool { return recipeEnvReady(keyPath, env) },
				logPath: logPath,
			}.start(command.Context(), command.ErrOrStderr(), daemonStartWait, 500e6)
		},
	}
}

// recipeEnvReady: without a recipe (no key, no PB_RECIPE) there is nothing to wait for; with one, the
// machine record exists (values, or the recipe's recorded opt-out).
func recipeEnvReady(keyPath string, env systemenv.Env) bool {
	_, keyErr := os.Lstat(recipekey.Path(keyPath))
	if keyErr != nil && strings.TrimSpace(os.Getenv("PB_RECIPE")) == "" {
		return true
	}
	_, err := env.ReadRecord()
	return err == nil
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
