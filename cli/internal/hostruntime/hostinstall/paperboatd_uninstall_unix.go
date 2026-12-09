//go:build linux || darwin

package hostinstall

// Uninstall for the one service (L9 P5, contract amendment 1 item D15). The root CLI runs Uninstall after paperboatd's
// OpUninstall stopped both children, and also when paperboatd is already down. The service never removes its own
// unit: systemd would stop it half way.
//
// Order (L2's P-01 property): end every process that could hold a socket FIRST — the unit, the sessions owners that
// KillMode=process leaves running (`pb daemon __sessions --stop` as the login user, then the unit's cgroup), and any
// other process still running the installed binary — and only then check the sockets. The check is "does anything
// answer", never "does the file exist": a killed process's stale socket is removed with its directory.
//
// Removal never follows a link: the unit file and the binary are unlinked, and statedir.Base() and RunDir() are
// removed with os.RemoveAll, which on Linux and macOS walks the tree relative to directory descriptors (openat with
// O_NOFOLLOW, unlinkat), so a link planted inside user/ or RunDir()/user is removed, never followed. Both tops are
// fixed paths below root-owned directories; below an ancestor another account can change, nothing is removed.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	documentation "github.com/pinksaucepasta/paperboat/cli/docs"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/ownerpath"
)

// ErrStillAnswering means a Paperboat socket still answered after every process was told to stop.
var ErrStillAnswering = errors.New("a Paperboat process still answers on its socket")

// Uninstall removes paperboatd: unit, binary, statedir.Base() and RunDir(). Root only (in user mode: the account
// that runs the foreground daemon).
func Uninstall(ctx context.Context) error {
	if os.Geteuid() != 0 && !usermode.Enabled() {
		return ErrNotPrivileged
	}
	return newUnixHost().uninstall(ctx)
}

func (h unixHost) uninstall(ctx context.Context) error {
	var result error
	record, recordErr := h.readInstall()

	// 1. Stop everything that could hold a socket.
	if exists(h.unitPath) {
		_ = h.stopUnit(ctx) // already stopped or failed is fine
	}
	if recordErr == nil && h.stopSessions != nil {
		if err := h.stopSessions(ctx, record); err != nil {
			result = errors.Join(result, fmt.Errorf("stopping the terminal owners: %w", err))
		}
	}
	if h.platform != "darwin" && h.managedUnit {
		_ = h.run(ctx, "systemctl", "kill", "--kill-whom=all", "--signal=SIGKILL", service.PaperboatdSystemdUnit)
	}
	if err := h.stopProcesses(ctx); err != nil {
		result = errors.Join(result, err)
	}

	// The login user's home, while the binary is still here to run the cleanup as that user.
	if recordErr == nil && h.cleanHome != nil {
		if err := h.cleanHome(ctx, record); err != nil {
			result = errors.Join(result, fmt.Errorf("cleaning the login user's home: %w", err))
		}
	}

	// 2. Only now: does anything still answer?
	if answering := answeringSockets(ctx, []string{statedir.AdminSocket(), statedir.WorkSocket()}); len(answering) > 0 {
		return errors.Join(result, fmt.Errorf("%w: %s; nothing was removed", ErrStillAnswering, strings.Join(answering, ", ")))
	}

	// 3. Remove.
	if exists(h.unitPath) {
		if err := os.Remove(h.unitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
		result = errors.Join(result, h.forgetUnit(ctx))
	}
	result = errors.Join(result, removeFixedTree(statedir.RunDir()))
	result = errors.Join(result, removeFixedTree(statedir.Base()))
	if info, err := os.Lstat(h.binary); err == nil {
		if info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(h.binary); err != nil && !errors.Is(err, os.ErrNotExist) {
				result = errors.Join(result, err)
			}
		} else {
			result = errors.Join(result, fmt.Errorf("%s is not a file; left in place", h.binary))
		}
	}
	if h.manDir != "" {
		// Exactly the pages install wrote (each carries pb's marker); shared directories and other pages stay.
		result = errors.Join(result, documentation.Remove(h.manDir))
	}
	finishReplace(h.binary, h.unitPath)
	return result
}

// removeFixedTree removes a fixed Paperboat path without following links. Below an ancestor another account can
// change it removes nothing (the caller already proved nothing answers).
func removeFixedTree(path string) error {
	path = filepath.Clean(path)
	if err := ownerpath.CheckAncestors(path, trustedUID()); err != nil {
		return nil
	}
	return removeTree(path)
}

// trustedUID is the account besides root whose directories may be ancestors (user mode: the foreground account).
// A variable for tests, which run unprivileged in their own temporary directories.
var trustedUID = func() int {
	if usermode.Enabled() {
		return os.Geteuid()
	}
	return 0
}

// removeTree removes path without following links: a link at path itself is removed, not its target; a directory
// is removed by os.RemoveAll, which walks by directory descriptor and never follows a link inside.
func removeTree(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return os.Remove(path)
	}
	return os.RemoveAll(path)
}

// answeringSockets returns the sockets something still accepts a connection on. A refused or missing socket is
// silent: a killed process leaves its socket file behind, and that is not a live process.
func answeringSockets(ctx context.Context, sockets []string) []string {
	var answering []string
	for _, socket := range sockets {
		info, err := os.Lstat(socket)
		if err != nil || info.Mode()&os.ModeSocket == 0 {
			continue
		}
		dialer := net.Dialer{Timeout: 500 * time.Millisecond}
		conn, err := dialer.DialContext(ctx, "unix", socket)
		if err == nil {
			_ = conn.Close()
			answering = append(answering, socket)
		}
	}
	return answering
}

// stopSessionsAsLoginUser runs `pb daemon __sessions --stop` as the recorded login user (contract amendment item
// 10/14). Without a binary or a login account the process sweep ends what remains.
func stopSessionsAsLoginUser(binary string) func(context.Context, statedir.Install) error {
	return func(ctx context.Context, record statedir.Install) error {
		err := runAsLoginUser(ctx, binary, record, 20*time.Second, "daemon", "__sessions", "--stop")
		if errors.Is(err, ErrLoginUserGone) || !exists(binary) {
			return nil
		}
		return err
	}
}

// cleanHomeAsLoginUser runs `pb daemon __userdir home-cleanup` (CleanUserHome) as the recorded login user. A login
// user that no longer exists has no home to clean: skipped with a note.
func cleanHomeAsLoginUser(binary string, note func(string)) func(context.Context, statedir.Install) error {
	return func(ctx context.Context, record statedir.Install) error {
		err := runAsLoginUser(ctx, binary, record, 30*time.Second, "daemon", "__userdir", "home-cleanup")
		if errors.Is(err, ErrLoginUserGone) {
			note("Skipped cleaning the login user's home: " + err.Error())
			return nil
		}
		return err
	}
}

// stopProcesses stops every process running the installed binary except this process and its ancestors (the CLI
// that ran sudo is one): TERM, then KILL after 5 s.
func (h unixHost) stopProcesses(ctx context.Context) error {
	targets, err := h.processes(ctx, h.binary)
	if err != nil {
		return err
	}
	for _, pid := range targets {
		_ = h.signal(pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(h.stopWait)
	for len(targets) > 0 && time.Now().Before(deadline) {
		alive := targets[:0]
		for _, pid := range targets {
			if h.signal(pid, 0) == nil {
				alive = append(alive, pid)
			}
		}
		targets = alive
		if len(targets) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	for _, pid := range targets {
		_ = h.signal(pid, syscall.SIGKILL)
	}
	return nil
}

// installedProcesses lists the pids whose executable is binary, without this process and its ancestors.
func installedProcesses(ctx context.Context, binary string) ([]int, error) {
	excluded := map[int]bool{}
	for pid := os.Getpid(); pid > 1 && !excluded[pid]; pid = parentPID(ctx, pid) {
		excluded[pid] = true
	}
	all, err := processExecutables(ctx)
	if err != nil {
		return nil, err
	}
	var pids []int
	for pid, exe := range all {
		if strings.TrimSuffix(exe, " (deleted)") == binary && !excluded[pid] && pid > 1 {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

func processExecutables(ctx context.Context) (map[int]string, error) {
	result := map[int]string{}
	if runtime.GOOS == "linux" {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			pid, err := strconv.Atoi(entry.Name())
			if err != nil {
				continue
			}
			if exe, err := os.Readlink(filepath.Join("/proc", entry.Name(), "exe")); err == nil {
				result[pid] = exe
			}
		}
		return result, nil
	}
	output, err := exec.CommandContext(ctx, "/bin/ps", "-axo", "pid=,comm=").Output()
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		result[pid] = strings.Join(fields[1:], " ")
	}
	return result, nil
}

func parentPID(ctx context.Context, pid int) int {
	if runtime.GOOS == "linux" {
		data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
		if err != nil {
			return 0
		}
		// pid (comm) state ppid ...: comm may hold spaces and parentheses; the last ')' ends it.
		text := string(data)
		end := strings.LastIndexByte(text, ')')
		if end < 0 {
			return 0
		}
		fields := strings.Fields(text[end+1:])
		if len(fields) < 2 {
			return 0
		}
		ppid, _ := strconv.Atoi(fields[1])
		return ppid
	}
	output, err := exec.CommandContext(ctx, "/bin/ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0
	}
	ppid, _ := strconv.Atoi(strings.TrimSpace(string(output)))
	return ppid
}
