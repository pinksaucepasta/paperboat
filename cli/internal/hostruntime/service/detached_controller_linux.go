package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/coreos/go-systemd/v22/unit"
)

// SystemdAvailable reports whether this Linux host runs systemd. It is a variable so tests choose the answer.
var SystemdAvailable = func() bool {
	_, err := os.Stat("/run/systemd/system")
	return err == nil
}

func (DetachedController) detachedDeclaration() {}

// detachedLogLimit bounds the detached daemon's log: a start that finds it larger begins a new one.
const detachedLogLimit = 4 << 20

// processStopLimit bounds a stop: SIGTERM first, SIGKILL when the child ignores it, then a short wait for the
// kernel to reap it.
const processStopLimit = 30 * time.Second

// DetachedController runs the operator's daemon on a Linux host with no systemd (a container), the way systemd
// would run its unit: the Installer still writes the unit file, and this controller reads
// ExecStart and Environment from it and starts that command in its own session (setsid), so it outlives the pb
// command that started it. A pid file beside the unit names the process; nothing here needs privileges.
type DetachedController struct {
	// Definition is the unit file, for callers that pass no path (Inspect and Stop from update checks).
	Definition string
	// StopGroup also ends the rest of the process group the detached process leads (it starts with Setsid): a
	// supervisor's children (hostd, its worker, the session owner) outlived its stop and kept the user's state.
	StopGroup bool
}

var _ NativeLifecycleController = DetachedController{}

func (c DetachedController) path(definitionPath string) string {
	if definitionPath == "" {
		return c.Definition
	}
	return definitionPath
}

func detachedPIDPath(definitionPath string) string { return definitionPath + ".pid" }
func detachedLogPath(definitionPath string) string { return definitionPath + ".log" }

// detachedCommand reads the command and environment the unit declares. The unit lives in the user's own
// directory, whose permissions are theirs to choose; it must be a regular file of at most 64 KiB.
func detachedCommand(definitionPath string) (string, []string, []string, error) {
	file, err := os.OpenFile(definitionPath, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", nil, nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", nil, nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return "", nil, nil, ErrInvalidDefinition
	}
	body, err := io.ReadAll(io.LimitReader(file, 64<<10))
	if err != nil {
		return "", nil, nil, err
	}
	options, err := unit.DeserializeOptions(bytes.NewReader(body))
	if err != nil {
		return "", nil, nil, err
	}
	var argv, environment []string
	for _, option := range options {
		if option.Section != "Service" {
			continue
		}
		switch option.Name {
		case "ExecStart":
			if argv, err = splitSystemdWords(option.Value); err != nil {
				return "", nil, nil, err
			}
		case "Environment":
			words, err := splitSystemdWords(option.Value)
			if err != nil || len(words) != 1 || !strings.Contains(words[0], "=") {
				return "", nil, nil, ErrInvalidDefinition
			}
			environment = append(environment, words[0])
		}
	}
	if len(argv) == 0 || !filepath.IsAbs(argv[0]) {
		return "", nil, nil, ErrInvalidDefinition
	}
	if err := safeExecutable(argv[0]); err != nil {
		return "", nil, nil, err
	}
	return argv[0], argv[1:], environment, nil
}

// splitSystemdWords reverses systemd unit quoting for a line of space-separated quoted words.
func splitSystemdWords(line string) ([]string, error) {
	var words []string
	for line = strings.TrimSpace(line); line != ""; line = strings.TrimSpace(line) {
		if line[0] != '"' {
			return nil, ErrInvalidDefinition
		}
		end := 1
		for ; end < len(line); end++ {
			if line[end] == '\\' {
				end++
				continue
			}
			if line[end] == '"' {
				break
			}
		}
		if end >= len(line) {
			return nil, ErrInvalidDefinition
		}
		raw := line[1:end]
		var word strings.Builder
		for i := 0; i < len(raw); i++ {
			if raw[i] == '\\' && i+1 < len(raw) && (raw[i+1] == '\\' || raw[i+1] == '"') {
				i++
			}
			word.WriteByte(raw[i])
		}
		words = append(words, strings.ReplaceAll(strings.ReplaceAll(word.String(), "%%", "%"), "$$", "$"))
		line = line[end+1:]
	}
	return words, nil
}

// detachedPID is the running process the pid file names, or 0. A pid reused by an unrelated process is not ours:
// its executable must be the one the unit declares.
func detachedPID(definitionPath string) int {
	pid := recordedPID(definitionPath)
	if pid == 0 || syscall.Kill(pid, 0) != nil {
		return 0
	}
	executable, _, _, err := detachedCommand(definitionPath)
	if err != nil {
		return 0
	}
	running, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	if err != nil || strings.TrimSuffix(running, " (deleted)") != executable {
		return 0
	}
	if !ownedByMe(pid) {
		return 0
	}
	return pid
}

// recordedPID is the pid the pid file names, unchecked, or 0.
func recordedPID(definitionPath string) int {
	body, err := os.ReadFile(detachedPIDPath(definitionPath))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(body)))
	if err != nil || pid <= 1 {
		return 0
	}
	return pid
}

func ownedByMe(pid int) bool {
	stat, err := os.Stat("/proc/" + strconv.Itoa(pid))
	return err == nil && int(stat.Sys().(*syscall.Stat_t).Uid) == os.Geteuid()
}

// groupOwned reports whether group pgid may still be signalled: not this process's group, and pgid is either its
// leader or gone. A leader that exited and was reaped leaves its group running, and Linux never hands out a pid that
// is still a live group's id, so such a group is still the one we started.
func groupOwned(pgid int) bool {
	if pgid == os.Getpid() || pgid == syscall.Getpgrp() {
		return false
	}
	leader, err := syscall.Getpgid(pgid)
	return errors.Is(err, syscall.ESRCH) || (err == nil && leader == pgid)
}

// leadsOwnGroup reports whether pid leads a process group that is not this process's: only then may its group be
// signalled (a reused pid, or this process's own group, must never be).
func leadsOwnGroup(pid int) bool {
	pgid, err := syscall.Getpgid(pid)
	return err == nil && pgid == pid && pid != os.Getpid() && pid != syscall.Getpgrp()
}

func (c DetachedController) start(ctx context.Context, definitionPath string) error {
	definitionPath = c.path(definitionPath)
	if detachedPID(definitionPath) != 0 {
		return nil
	}
	executable, arguments, environment, err := detachedCommand(definitionPath)
	if err != nil {
		return err
	}
	logPath := detachedLogPath(definitionPath)
	flags := os.O_WRONLY | os.O_CREATE | os.O_APPEND | syscall.O_NOFOLLOW
	if info, err := os.Lstat(logPath); err == nil && info.Size() > detachedLogLimit {
		flags |= os.O_TRUNC
	}
	logFile, err := os.OpenFile(logPath, flags, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	command := exec.Command(executable, arguments...)
	command.Env = append(withoutServiceManagerProtocol(os.Environ()), environment...)
	command.Stdout, command.Stderr = logFile, logFile
	command.Dir = "/"
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return err
	}
	pid := command.Process.Pid
	_ = command.Process.Release() // it belongs to its own session now; init reaps it
	if err := writeServiceDefinition(detachedPIDPath(definitionPath), []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		_ = syscall.Kill(pid, syscall.SIGTERM)
		return err
	}
	// A daemon that cannot start exits at once (bad config, a second instance): report it instead of a start that
	// looked fine.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(500 * time.Millisecond):
	}
	if detachedPID(definitionPath) == 0 {
		return fmt.Errorf("the Paperboat daemon exited right after it started; see %s", logPath)
	}
	return nil
}

// procState returns a process's state and process group from /proc/<pid>/stat ("" when it is gone).
func procState(pid string) (state string, pgrp int) {
	stat, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return "", 0
	}
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) < 3 {
		return "", 0
	}
	pgrp, _ = strconv.Atoi(fields[2])
	return fields[0], pgrp
}

// processLive reports whether pid exists and has not exited: a zombie (exited, its parent, e.g. the pb that started it,
// has not reaped it yet) is stopped, or stop would wait out its whole limit on it.
func processLive(pid int) bool {
	state, _ := procState(strconv.Itoa(pid))
	return state != "" && state != "Z"
}

// groupLive reports whether any process of group pgid has not exited. kill(-pgid, 0) answers "gone" cheaply but also
// counts zombies, so only a group it calls alive is scanned in /proc.
func groupLive(pgid int) (bool, error) {
	if errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
		return false, nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, fmt.Errorf("list processes to check the stopped process group: %w", err)
	}
	for _, entry := range entries {
		if state, pgrp := procState(entry.Name()); pgrp == pgid && state != "Z" {
			return true, nil
		}
	}
	return false, nil
}

func (c DetachedController) stop(ctx context.Context, definitionPath string) error {
	definitionPath = c.path(definitionPath)
	pid := detachedPID(definitionPath)
	if pid == 0 {
		// An exited leader its parent has not reaped hides its executable, but its group may still run; a zombie's
		// pid cannot be reused, so it is still ours. Its exe cannot be verified, so ownership rests on the pid file,
		// ownedByMe and leadsOwnGroup, deliberately.
		if zombie := recordedPID(definitionPath); c.StopGroup && zombie != 0 && !processLive(zombie) &&
			ownedByMe(zombie) && leadsOwnGroup(zombie) {
			if err := stopProcessGroup(ctx, zombie); err != nil {
				return err
			}
		}
		_ = os.Remove(detachedPIDPath(definitionPath))
		return nil
	}
	// StopGroup: SIGTERM the whole group at once, like systemd KillMode=control-group (src/core/unit.c
	// unit_kill_context): a leader that defers SIGTERM while it waits on its children would otherwise burn the limit.
	group := c.StopGroup && leadsOwnGroup(pid)
	target := pid
	if group {
		target = -pid
	}
	_ = syscall.Kill(target, syscall.SIGTERM)
	deadline := time.Now().Add(processStopLimit)
	for time.Now().Before(deadline) && processLive(pid) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	if processLive(pid) {
		if group && !leadsOwnGroup(pid) { // re-checked: up to processStopLimit has passed since the first check
			group, target = false, pid
		}
		_ = syscall.Kill(target, syscall.SIGKILL)
	}
	if group {
		if err := stopProcessGroup(ctx, pid); err != nil {
			return err
		}
	}
	if err := os.Remove(detachedPIDPath(definitionPath)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (c DetachedController) Apply(ctx context.Context, definitionPath string, upgrading bool) error {
	if upgrading {
		if err := c.stop(ctx, definitionPath); err != nil {
			return err
		}
	}
	return c.start(ctx, definitionPath)
}

func (c DetachedController) Remove(ctx context.Context, definitionPath string) error {
	definitionPath = c.path(definitionPath)
	if err := c.stop(ctx, definitionPath); err != nil {
		return err
	}
	if err := os.Remove(definitionPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (c DetachedController) Inspect(_ context.Context, definitionPath string) (NativeControllerStatus, error) {
	definitionPath = c.path(definitionPath)
	_, err := os.Lstat(definitionPath)
	running := detachedPID(definitionPath) != 0
	return NativeControllerStatus{Registered: err == nil, Enabled: err == nil, Running: running, Ready: running}, nil
}

func (DetachedController) Enable(context.Context, string) error  { return nil }
func (DetachedController) Disable(context.Context, string) error { return nil }
func (c DetachedController) Start(ctx context.Context, definitionPath string) error {
	return c.start(ctx, definitionPath)
}
func (c DetachedController) Stop(ctx context.Context, definitionPath string) error {
	return c.stop(ctx, definitionPath)
}

// detachedGroupStopLimit bounds waiting for the rest of a stopped supervisor's process group.
var detachedGroupStopLimit = 10 * time.Second

// stopProcessGroup ends what is left of the process group pgid led (SIGTERM, then SIGKILL after the bound). A group
// with no members left is done.
func stopProcessGroup(ctx context.Context, pgid int) error {
	if pgid <= 1 || !groupOwned(pgid) {
		return nil
	}
	if err := syscall.Kill(-pgid, syscall.SIGTERM); errors.Is(err, syscall.ESRCH) {
		return nil
	}
	deadline := time.Now().Add(detachedGroupStopLimit)
	for time.Now().Before(deadline) {
		if live, err := groupLive(pgid); err != nil || !live {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	if groupOwned(pgid) {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
	return nil
}
