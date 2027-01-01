//go:build linux || darwin

package hostinstall

// Uninstall for the one service. The root CLI runs Uninstall after paperboatd's OpUninstall stopped
// both children, and also when paperboatd is down. The service never removes its own unit: systemd
// would stop it half way.
//
// Order: first end every process that could hold a socket (the unit, the sessions owners KillMode=process
// leaves running, any process still running the installed binary), then check the sockets by whether
// anything answers, never by whether the file exists.
//
// Removal never follows a link: unit and binary are unlinked, and statedir.Base() and RunDir() are
// removed by directory descriptor (O_NOFOLLOW, unlinkat) without crossing filesystems. Below an
// ancestor another account can change, nothing is removed.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	documentation "github.com/pinksaucepasta/paperboat/cli/internal/manpages"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/ownerpath"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
)

// Uninstall removes paperboatd: unit, binary, statedir.Base() and RunDir(). Root only (in user mode: the account
// that runs the foreground daemon).
func Uninstall(ctx context.Context) error {
	if os.Geteuid() != 0 && !usermode.Enabled() {
		return ErrNotPrivileged
	}
	return newUnixHost().uninstall(ctx)
}

func (h unixHost) uninstall(ctx context.Context) error {
	h = h.binaryOnlyLayout()
	if !usermode.Enabled() { // user mode has no root install or updater to race
		release, err := installlock.Try()
		if err != nil {
			return err
		}
		defer func() { _ = release() }()
	}
	var result error
	record, recordErr := h.readInstall()
	loginUID := -1
	switch {
	case recordErr == nil:
		loginUID = record.UID
	case !errors.Is(recordErr, statedir.ErrNotInstalled):
		// Fail closed: without the record the login user's processes and home are skipped, so remove nothing.
		return unreadableRecord(recordErr)
	}
	unitExisted := exists(h.unitPath)
	keepDisabled := unitExisted && h.unitDisabled(ctx) // stopUnit disables: a refusal puts the owner's choice back

	// 1. Stop everything that could hold a socket.
	if unitExisted {
		_ = h.stopUnit(ctx) // already stopped or failed is fine
	}
	var stopErr error // counts only if the sweep below fails: it ends the same processes
	if recordErr == nil && h.stopSessions != nil {
		stopErr = h.stopSessions(ctx, record)
	}
	if h.platform != "darwin" && h.managedUnit {
		_ = h.run(ctx, "systemctl", "kill", "--kill-whom=all", "--signal=SIGKILL", service.PaperboatdSystemdUnit)
	}
	if err := h.stopProcesses(ctx, loginUID); err != nil {
		result = errors.Join(result, err)
		if stopErr != nil {
			result = errors.Join(result, fmt.Errorf("stopping the terminal owners: %w", stopErr))
		}
	}

	// The login user's home, while the binary is still here to run the cleanup as that user.
	var homeErr error
	if recordErr == nil && h.cleanHome != nil {
		if err := h.cleanHome(ctx, record); err != nil {
			homeErr = &HomeCleanupError{ByHand: managedssh.RemoveByHand(record.Home), Err: err}
		}
	}

	// 2. Only now: does anything still answer?
	if answering := answeringSockets(ctx, []string{statedir.AdminSocket(), statedir.WorkSocket()}); len(answering) > 0 {
		refused := fmt.Errorf("%w: %s; nothing was removed", ErrStillAnswering, strings.Join(answering, ", "))
		if unitExisted {
			// Leave the machine as it was: the service runs again (and starts at boot unless the owner disabled it).
			if err := h.startUnit(ctx, keepDisabled); err != nil {
				refused = fmt.Errorf("%w; the Paperboat service is stopped and could not be started again (%v): start it with `pb daemon start`", refused, err)
			}
		}
		return errors.Join(result, refused, errors.Unwrap(homeErr)) // the record stays: the next uninstall cleans the home again
	}

	// 3. Remove.
	if exists(h.unitPath) {
		if err := os.Remove(h.unitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
		result = errors.Join(result, h.forgetUnit(ctx))
	}
	result = errors.Join(result, removeTray(ctx))
	result = errors.Join(result, removeFixedTree(ctx, statedir.RunDir()))
	result = errors.Join(result, removeFixedTree(ctx, statedir.Base()))
	if info, err := os.Lstat(h.binary); err == nil {
		if info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(h.binary); err != nil && !errors.Is(err, os.ErrNotExist) {
				result = errors.Join(result, err)
			}
		} else {
			result = errors.Join(result, fmt.Errorf("%s is not a file; left in place", h.binary))
		}
	}
	if h.binary != h.link { // a binary-only pb sits in the shared command folder, which stays
		_ = os.Remove(filepath.Dir(h.binary)) // /usr/lib/paperboat, only while empty
	}
	if h.link != "" {
		result = errors.Join(result, removeOurLink(h.link, h.binary))
		// An install killed inside replaceLink leaves its temporary link to the binary beside the command.
		result = errors.Join(result, removeOurLink(linkTemporary(h.link), h.binary))
	}
	if h.manDir != "" {
		// Exactly the pages install wrote (each carries pb's marker); shared directories and other pages stay. The
		// manuals are the user's shared tree, not the installation: a tree pb cannot clean is a warning, never a
		// failed uninstall that every retry repeats.
		if err := documentation.Remove(h.manDir); err != nil {
			pages := filepath.Join(h.manDir, "man1")
			fmt.Fprintf(os.Stderr, "Warning: pb's manual pages in %s were not removed (%v); remove them yourself with: sudo rm -f %s %s\n",
				pages, errors.Unwrap(err), systemenv.ShellQuote(filepath.Join(pages, "pb.1")), systemenv.ShellQuote(pages)+"/pb-*.1")
		}
	}
	finishReplace(h.binary, h.unitPath, h.link)
	if !usermode.Enabled() {
		result = errors.Join(result, installlock.Remove())
	}
	if result == nil {
		return homeErr
	}
	return errors.Join(result, homeErr)
}

// binaryOnlyLayout is the installation of a Linux machine without systemd: pb install copied pb itself to the
// command path (hostruntimecmd.installBinaryOnly) and wrote no service binary, so that copy is the binary uninstall
// runs as the login user, stops and removes. Only a root install's copy, and only when it is proven pb's: the install
// record pb daemon --foreground wrote, or the pb running this uninstall. A user mode pb is in ~/.local/bin.
func (h unixHost) binaryOnlyLayout() unixHost {
	if h.platform != "linux" || h.managedUnit || h.link == "" || usermode.Enabled() || exists(h.binary) {
		return h
	}
	if info, err := os.Lstat(h.link); err != nil || !info.Mode().IsRegular() {
		return h
	}
	if _, err := h.readInstall(); err != nil && !runningExecutable(h.link) {
		return h
	}
	h.binary = h.link
	return h.withLoginUserSteps()
}

// runningExecutable reports path is the file this process runs.
func runningExecutable(path string) bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	same, err := sameFile(self, path)
	return err == nil && same
}

// unreadableRecord is uninstall's refusal over an install record it cannot use, with the one command that clears
// the cause: a stray file or link where root/ belongs is removed, a root/ with another owner or open to others is
// fixed in place, a directory where the record belongs is removed with its contents, anything else at the record
// (unparseable, invalid, a link, another owner) is removed.
func unreadableRecord(err error) *InstallRecordUnreadableError {
	path, sudo, owner := statedir.InstallFile(), "sudo ", "root"
	if usermode.Enabled() {
		sudo, owner = "", strconv.Itoa(os.Geteuid())
	}
	refusal := &InstallRecordUnreadableError{Path: path, Err: err, Fix: sudo + "rm -f " + systemenv.ShellQuote(path), sudo: sudo}
	var custody *statedir.CustodyError
	switch {
	case !errors.As(err, &custody):
	case custody.Folder && custody.Type != fs.ModeDir:
		refusal.Fix = sudo + "rm -f " + systemenv.ShellQuote(custody.Path) // rm never follows a link
	case custody.Folder:
		var fixes []string
		if custody.WrongOwner {
			fixes = append(fixes, "sudo chown "+owner+" "+systemenv.ShellQuote(custody.Path)) // taking it back needs root
		}
		if custody.OpenToOthers {
			fixes = append(fixes, sudo+"chmod go-w "+systemenv.ShellQuote(custody.Path))
		}
		refusal.Fix, refusal.KeepsRecord = strings.Join(fixes, " && "), true
	case custody.Type == fs.ModeDir:
		refusal.Fix = sudo + "rm -rf " + systemenv.ShellQuote(path)
	}
	return refusal
}

// removeFixedTree removes a fixed Paperboat path without following links. Below an ancestor another account can
// change it removes nothing (the caller already proved nothing answers).
func removeFixedTree(ctx context.Context, path string) error {
	path = filepath.Clean(path)
	if err := ownerpath.CheckAncestors(path, trustedUID()); err != nil {
		// Nothing is removed through a path another account controls; say what stays.
		fmt.Fprintf(os.Stderr, "Left %s in place: %v. Remove it yourself once you have checked its parent directories.\n", path, err)
		return nil
	}
	return removeTree(ctx, path)
}

// trustedUID is the account besides root whose directories may be ancestors (user mode: the foreground account).
// A variable for tests, which run unprivileged in their own temporary directories.
var trustedUID = func() int {
	if usermode.Enabled() {
		return os.Geteuid()
	}
	return 0
}

// removeTreeLimit caps one tree's removal; Paperboat's state is small, so only a runaway tree reaches it.
const removeTreeLimit = 2 * time.Minute

// removeTree removes path without following links and without entering another filesystem: a mount below path
// (such as one parked under root/parked) stays and is named in the error. path itself may be a mount point (a
// container's state volume at /var/lib/paperboat): it is emptied entry by entry, and its busy rmdir is success once
// it is empty.
func removeTree(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, removeTreeLimit)
	defer cancel()
	err := removeTreeAt(ctx, path)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("removing %s took too long; run the command again: %w", path, err)
	}
	return err
}

func removeTreeAt(ctx context.Context, path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return statedir.RemoveTreeOnDevice(ctx, path) // a link or file: unlinked, never followed
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("list %s: %w", path, err)
	}
	// Each entry is checked against path's own device, so a mount below path is refused, never entered.
	var result error
	for _, entry := range entries {
		result = errors.Join(result, statedir.RemoveTreeOnDevice(ctx, filepath.Join(path, entry.Name())))
	}
	if result != nil {
		return result
	}
	err = rmdir(path)
	if errors.Is(err, syscall.EBUSY) {
		if left, readErr := os.ReadDir(path); readErr == nil && len(left) == 0 {
			return nil // path is a mount point: emptied, the mount itself stays
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return &os.PathError{Op: "remove", Path: path, Err: err}
	}
	return nil
}

// rmdir is syscall.Rmdir; tests replace it to act as a mount point.
var rmdir = syscall.Rmdir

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

// stopSessionsAsLoginUser runs `pb daemon __sessions --stop` as the recorded login user. Without a binary or a login account the process sweep ends what remains.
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

// stopProcesses stops every process running the installed binary as root or the login user, except this process
// and its ancestors (the CLI that ran sudo is one): TERM, then KILL after stopWait. Each wait and the KILL go only to
// pids a fresh scan still finds running the binary, so a pid reused by another program is never signalled.
func (h unixHost) stopProcesses(ctx context.Context, loginUID int) error {
	targets, err := h.processes(ctx, h.binary, loginUID)
	if err != nil {
		return err
	}
	for _, pid := range targets {
		_ = h.signal(pid, syscall.SIGTERM)
	}
	still := func() ([]int, error) {
		current, err := h.processes(ctx, h.binary, loginUID)
		if err != nil {
			return nil, err
		}
		running := map[int]bool{}
		for _, pid := range current {
			running[pid] = true
		}
		alive := targets[:0]
		for _, pid := range targets {
			if running[pid] {
				alive = append(alive, pid)
			}
		}
		return alive, nil
	}
	deadline := time.Now().Add(h.stopWait)
	for len(targets) > 0 && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		if targets, err = still(); err != nil {
			return err
		}
	}
	var failed []error
	for _, pid := range targets {
		if err := h.signal(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			failed = append(failed, fmt.Errorf("ending the Paperboat process %d failed; restart this computer to end it: %w", pid, err))
		}
	}
	return errors.Join(failed...)
}

// installedProcesses lists the pids whose executable is binary and whose owner is root or loginUID, without this
// process and its ancestors. Another account's own pb (a shell, a copy) is not ours to stop.
func installedProcesses(ctx context.Context, binary string, loginUID int) ([]int, error) {
	excluded := map[int]bool{}
	for pid := os.Getpid(); pid > 1 && !excluded[pid]; pid = parentPID(ctx, pid) {
		excluded[pid] = true
	}
	all, err := processExecutables(ctx)
	if err != nil {
		return nil, err
	}
	var pids []int
	for pid, process := range all {
		if strings.TrimSuffix(process.exe, " (deleted)") == binary && (process.uid == 0 || process.uid == loginUID) && !excluded[pid] && pid > 1 {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

// SessionsProcesses lists uid's `daemon __sessions` processes of the pb at binary, also one whose binary an update or
// install has replaced since.
func SessionsProcesses(ctx context.Context, binary string, uid int) ([]int, error) {
	all, err := processExecutables(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing processes to end the terminals: %w", err)
	}
	var pids []int
	for pid, process := range all {
		if pid != os.Getpid() && pid > 1 && process.uid == uid && strings.TrimSuffix(process.exe, " (deleted)") == binary && runsSessions(ctx, pid, binary) {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

// runsSessions: pid's arguments are exactly `daemon __sessions`. A process that ended meanwhile is not one.
func runsSessions(ctx context.Context, pid int, binary string) bool {
	if runtime.GOOS == "linux" {
		data, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline"))
		arguments := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
		return err == nil && len(arguments) == 3 && arguments[1] == "daemon" && arguments[2] == "__sessions"
	}
	output, err := exec.CommandContext(ctx, "/bin/ps", "-wwo", "args=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && strings.TrimSpace(string(output)) == binary+" daemon __sessions"
}

// procRoot is /proc; tests replace it.
var procRoot = "/proc"

// namespaces identifies the pid and mount namespace of a procRoot entry. Where this process cannot read its own link
// of a kind, what the kernel shows without it tells them apart: the depth of the NSpid line, and the mount table.
func namespaces(entry string) string {
	kind := func(link, file string, read func([]byte) string) string {
		if _, err := os.Readlink(filepath.Join(procRoot, "self", "ns", link)); err == nil {
			target, _ := os.Readlink(filepath.Join(procRoot, entry, "ns", link))
			return target
		}
		data, err := os.ReadFile(filepath.Join(procRoot, entry, file))
		if err != nil {
			return "unreadable " + entry
		}
		return read(data)
	}
	return kind("pid", "status", pidDepth) + "\n" + kind("mnt", "mountinfo", func(data []byte) string { return string(data) })
}

// pidDepth counts the pid namespaces a process is in, from its status file.
func pidDepth(status []byte) string {
	for _, line := range strings.Split(string(status), "\n") {
		if ids, found := strings.CutPrefix(line, "NSpid:"); found {
			return strconv.Itoa(len(strings.Fields(ids)))
		}
	}
	return ""
}

type runningProcess struct {
	exe string
	uid int
}

func processExecutables(ctx context.Context) (map[int]runningProcess, error) {
	result := map[int]runningProcess{}
	if runtime.GOOS == "linux" {
		entries, err := os.ReadDir(procRoot)
		if err != nil {
			return nil, err
		}
		// A container's processes show here with the same uid and path; only this process's namespaces are ours.
		own := namespaces("self")
		for _, entry := range entries {
			pid, err := strconv.Atoi(entry.Name())
			if err != nil {
				continue
			}
			exe, err := os.Readlink(filepath.Join(procRoot, entry.Name(), "exe"))
			info, statErr := os.Stat(filepath.Join(procRoot, entry.Name()))
			if err != nil || statErr != nil || namespaces(entry.Name()) != own {
				continue
			}
			if stat, ok := info.Sys().(*syscall.Stat_t); ok {
				result[pid] = runningProcess{exe: exe, uid: int(stat.Uid)}
			}
		}
		return result, nil
	}
	// -ww: never cut the path; comm is the executable's full path on macOS.
	output, err := exec.CommandContext(ctx, "/bin/ps", "-axwwo", "pid=,uid=,comm=").Output()
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(output), "\n") {
		pidText, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		uidText, exe, _ := strings.Cut(strings.TrimLeft(rest, " "), " ")
		pid, pidErr := strconv.Atoi(pidText)
		uid, uidErr := strconv.Atoi(uidText)
		if pidErr != nil || uidErr != nil {
			continue
		}
		result[pid] = runningProcess{exe: strings.TrimLeft(exe, " "), uid: uid}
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
