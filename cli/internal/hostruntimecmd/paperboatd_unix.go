//go:build linux || darwin

package hostruntimecmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostservice"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/supervisor"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// paperboatd on Linux and macOS: `pb daemon` (and `pb daemon --foreground`, the same code) as root, or in user
// mode as the login user itself (a container run with --user: no drop, root features unavailable). This file is
// the Unix supervisor.Platform and the start sequence; the shared logic is paperboatd.go.

const (
	userDirOutputLimit = 64 << 10
	sessionsStopLimit  = 30 * time.Second
	childWaitDelay     = 5 * time.Second
)

// PaperboatdOptions are `pb daemon`'s flags.
type PaperboatdOptions struct {
	// Foreground is `pb daemon --foreground`: a container's main command. Without an install record it records
	// the starting account, as a system install without a record refuses.
	Foreground bool
}

// childAccount is the login user as the account database knows it. The name comes from root/install.json, the
// rest from the account database; nothing comes from a file the login user can write.
type childAccount struct {
	Name   string
	UID    uint32
	GID    uint32
	Groups []uint32
	Home   string
	Shell  string
}

// accountGone: the recorded login user was deleted, or its name now has another uid.
type accountGone struct{ error }

func (e accountGone) Unwrap() error { return e.error }

// lookupChildAccount resolves the recorded login user and checks it still has the recorded uid.
func lookupChildAccount(record statedir.Install) (childAccount, error) {
	account, err := user.Lookup(record.LoginUser)
	if err != nil {
		missing := fmt.Errorf("the login user %s does not exist on this computer: %w", record.LoginUser, err)
		if unknown := user.UnknownUserError(""); errors.As(err, &unknown) {
			return childAccount{}, accountGone{missing}
		}
		return childAccount{}, missing
	}
	uid, uidErr := strconv.ParseUint(account.Uid, 10, 32)
	gid, gidErr := strconv.ParseUint(account.Gid, 10, 32)
	if err := errors.Join(uidErr, gidErr); err != nil {
		return childAccount{}, err
	}
	if record.UID >= 0 && uint64(record.UID) != uid {
		return childAccount{}, accountGone{paperboatdRefusal(fmt.Sprintf("the login user %s now has uid %d, not the recorded %d: an administrator can run pb set --user %s", record.LoginUser, uid, record.UID, record.LoginUser))}
	}
	groups := []uint32{uint32(gid)}
	if ids, err := account.GroupIds(); err == nil {
		for _, id := range ids {
			if value, err := strconv.ParseUint(id, 10, 32); err == nil && uint32(value) != uint32(gid) {
				groups = append(groups, uint32(value))
			}
		}
	}
	home := filepath.Clean(account.HomeDir)
	if !filepath.IsAbs(home) {
		home = "/"
	}
	shell, err := resolveUserShell(account.Username, os.Geteuid() == 0, os.Getenv)
	if err != nil {
		return childAccount{}, err
	}
	return childAccount{Name: account.Username, UID: uint32(uid), GID: uint32(gid), Groups: groups, Home: home, Shell: shell}, nil
}

// Test seams: the account database's shell and the shells tried when neither $SHELL nor it is usable.
var (
	accountShellLookup = accountShell
	fallbackShells     = []string{"/bin/sh", "/bin/bash", "/bin/zsh"}
)

// resolveUserShell is the login user's shell for the host child: $SHELL (not as root, whose environment is not the
// user's), else the account's shell from the account database, else the first usable fallback. A candidate counts
// only when validateUserShell accepts it; the account database is read only when $SHELL is unusable.
func resolveUserShell(name string, root bool, getenv func(string) string) (string, error) {
	sources := []func() string{
		func() string {
			if root {
				return ""
			}
			return strings.TrimSpace(getenv("SHELL"))
		},
		func() string { return strings.TrimSpace(accountShellLookup(name)) },
	}
	for _, fallback := range fallbackShells {
		sources = append(sources, func() string { return fallback })
	}
	for _, source := range sources {
		if candidate := source(); candidate != "" {
			if resolved, err := validateUserShell(candidate); err == nil {
				return resolved, nil
			}
		}
	}
	return "", paperboatdRefusal("no usable login shell for " + name + ": give the account an executable shell (chsh) and start Paperboat again")
}

// validateUserShell accepts an absolute clean path to an executable regular file and returns it with links resolved.
func validateUserShell(path string) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", errors.New("shell must be an absolute canonical path")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(resolved) || filepath.Clean(resolved) != resolved {
		return "", errors.New("shell must be an executable regular file")
	}
	info, err := os.Lstat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", errors.New("shell must be an executable regular file")
	}
	return resolved, nil
}

// accountRecord is the install record for another login user (set-user), keeping the control URL.
func accountRecord(name string, current statedir.Install) (statedir.Install, error) {
	account, err := user.Lookup(name)
	if err != nil {
		return statedir.Install{}, paperboatdRefusal("there is no account " + name + " on this computer")
	}
	uid, uidErr := strconv.Atoi(account.Uid)
	gid, gidErr := strconv.Atoi(account.Gid)
	if err := errors.Join(uidErr, gidErr); err != nil {
		return statedir.Install{}, err
	}
	if uid == 0 {
		return statedir.Install{}, paperboatdRefusal("the login user cannot be root: name the account that uses this computer")
	}
	home := filepath.Clean(account.HomeDir)
	if !filepath.IsAbs(home) {
		return statedir.Install{}, paperboatdRefusal("the account " + name + " has no usable home folder")
	}
	next := current
	next.LoginUser, next.UID, next.GID, next.Home, next.Path = account.Username, uid, gid, home, "" // the old user's PATH is not theirs
	return next, nil
}

// childSysProcAttr is the full identity drop for a child: uid, gid and the account's supplementary groups (Go calls
// setgroups because NoSetGroups is false; macOS keeps the first 16; statedir.StartAs is for an account with more), in a new session. A paperboatd that is not root runs the
// child as itself: it may not call setgroups, and the child already is its own account.
func childSysProcAttr(account childAccount, root bool) *syscall.SysProcAttr {
	attr := &syscall.SysProcAttr{Setsid: true}
	if root {
		attr.Credential = &syscall.Credential{Uid: account.UID, Gid: account.GID, Groups: statedir.CredentialGroups(account.GID, account.Groups), NoSetGroups: false}
	}
	return attr
}

// unixPlatform is supervisor.Platform on Linux and macOS.
type unixPlatform struct {
	executable string
	root       bool
	stdout     io.Writer
	stderr     io.Writer
	container  bool
	// hostEnv is added to the host child's environment (the container sshd's host key directory).
	hostEnv map[string]string
	// keepAwake is the absorbed host-service applier (systemd-inhibit, the macOS power assertion); nil in user mode.
	keepAwake hostservice.Applier
	// account resolves the login user; user mode uses the running account.
	account func(statedir.Install) (childAccount, error)
}

func (p *unixPlatform) Root() bool { return p.root }

// command is one child as the login user: full identity, fresh environment, cwd = home, no extra descriptors
// unless the caller adds them.
func (p *unixPlatform) command(ctx context.Context, record statedir.Install, extra map[string]string, args ...string) (*exec.Cmd, error) {
	account, err := p.account(record)
	if err != nil {
		return nil, err
	}
	command := exec.CommandContext(ctx, p.executable, args...)
	command.Env = p.childEnvironment(account, record, extra)
	command.Dir = account.Home
	command.Stdout, command.Stderr = p.stdout, p.stderr
	command.SysProcAttr = childSysProcAttr(account, p.root)
	if startAs := statedir.StartAs(account.UID, account.GID, account.Name, account.Groups); p.root && startAs != "" {
		command.SysProcAttr.Credential = nil // the child leaves root itself, first thing in main
		command.Dir = "/"                    // and enters its home after that: root may not enter one on a network drive
		command.Env = append(command.Env, startAs)
	}
	// Cancelling ctx ends the child's whole process group (Setsid makes it the leader), helpers included, and Wait
	// gives up on output pipes a leftover process still holds.
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
	command.WaitDelay = childWaitDelay
	return command, nil
}

// PrepareDirs creates Base, root/ and RunDir() (root's: an existing one owned by another account or a link is
// refused, never adopted) and creates or fchowns user/ and RunDir()/user to the login user through an fd opened
// without following links. Nothing inside user/ is touched. A user/ or RunDir()/user owned by
// another account (a set-user cut short before the record changed) is parked, never adopted.
func (p *unixPlatform) PrepareDirs(record statedir.Install) error {
	if err := p.prepareRootSide(); err != nil {
		return err
	}
	userUID, userGID := record.UID, record.GID
	if !p.root {
		userUID, userGID = os.Geteuid(), os.Getegid()
	}
	for _, dir := range userDirs() {
		err := ensureDirByFD(dir.path, 0o700, userUID, userGID, true)
		if errors.Is(err, errForeignOwner) {
			if err = p.park(dir); err == nil {
				err = ensureDirByFD(dir.path, 0o700, userUID, userGID, true)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// userDir is one of the login user's two trees and the root-only 0700 directory it is parked in, on its own
// filesystem: root/parked for user/, RunDir()/parked for RunDir()/user (a rename between them fails with EXDEV).
type userDir struct{ path, parking string }

// userDirs lists RunDir()/user first: if user/ cannot move (a mount point), the old account keeps its state.
func userDirs() []userDir {
	return []userDir{
		{filepath.Dir(statedir.WorkSocket()), filepath.Join(statedir.RunDir(), "parked")},
		{statedir.UserDir(), filepath.Join(statedir.RootDir(), "parked")},
	}
}

// errForeignOwner: an existing login-user tree belongs to neither root nor the recorded login user.
var errForeignOwner = errors.New("it belongs to another account")

// prepareRootSide is PrepareDirs for the directories only paperboatd owns. It runs before anything is read from
// root/ (the pending update, the install record): a state directory another account created is refused, so it
// can never plant pending.json or pb.previous for root to restore.
func (p *unixPlatform) prepareRootSide() error {
	ownerUID, ownerGID := 0, 0
	if !p.root {
		ownerUID, ownerGID = os.Geteuid(), os.Getegid()
	}
	for _, dir := range []struct {
		path string
		mode os.FileMode
	}{{statedir.Base(), 0o755}, {statedir.RootDir(), 0o700}, {statedir.RunDir(), 0o755}} {
		if err := ensureDirByFD(dir.path, dir.mode, ownerUID, ownerGID, false); err != nil {
			return err
		}
	}
	return nil
}

// ensureDirByFD makes path a plain directory (creating the last element; its parent is root's) and sets its mode,
// and with adopt its owner, through an fd opened O_DIRECTORY|O_NOFOLLOW, so a link planted there is refused, never
// followed. Without adopt an existing directory owned by another uid is refused.
func ensureDirByFD(path string, mode os.FileMode, uid, gid int, adopt bool) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating %s failed: %w", filepath.Dir(path), err)
	}
	if err := unix.Mkdir(path, uint32(mode.Perm())); err != nil && !errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("creating %s failed: %w", path, err)
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return paperboatdRefusal(fmt.Sprintf("unsafe path %s: it must be a plain directory (%v)", path, err))
	}
	defer unix.Close(fd)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return err
	}
	if !adopt && int(stat.Uid) != uid {
		return paperboatdRefusal(fmt.Sprintf("unsafe path %s: it belongs to uid %d, not %d; remove it and start again", path, stat.Uid, uid))
	}
	if adopt && stat.Uid != 0 && int(stat.Uid) != uid {
		return fmt.Errorf("%s: %w (uid %d)", path, errForeignOwner, stat.Uid)
	}
	if err := errors.Join(unix.Fchown(fd, uid, gid), unix.Fchmod(fd, uint32(mode.Perm()))); err != nil {
		return fmt.Errorf("securing %s failed: %w", path, err)
	}
	return nil
}

// unixHost is a running host child and paperboatd's end of its pipe (fd 3 in the child). The
// child writes "ready\n" once it serves (daemoncmd hostChildReady); closing the pipe tells it to exit.
type unixHost struct {
	command  *exec.Cmd
	channel  *net.UnixConn
	ready    chan struct{}
	sessions chan struct{} // the child's "sessions" requests (buffered 1: repeats while one waits are dropped)
	done     chan struct{}
	exitCode int
	stopOnce sync.Once
}

func (h *unixHost) Ready() <-chan struct{}    { return h.ready }
func (h *unixHost) Sessions() <-chan struct{} { return h.sessions }
func (h *unixHost) Done() <-chan struct{}     { return h.done }

// Leads reports whether pid is in the host child's process group.
func (h *unixHost) Leads(pid int) bool {
	group, err := unix.Getpgid(pid)
	return err == nil && group == h.command.Process.Pid
}

// AnswerSessions writes paperboatd's answer to a sessions request; a host child that does not read within
// sessionsAnswerLimit does not hold paperboatd. The deadline is cleared after the write: left set, it failed the
// "retire" line of the next install, and the new host child's handover failed.
func (h *unixHost) AnswerSessions(err error) error {
	if deadlineErr := h.channel.SetWriteDeadline(time.Now().Add(sessionsAnswerLimit)); deadlineErr != nil {
		return deadlineErr
	}
	_, writeErr := h.channel.Write([]byte(supervisor.SessionsAnswerLine(err)))
	return errors.Join(writeErr, h.channel.SetWriteDeadline(time.Time{}))
}

// sessionsAnswerLimit bounds one sessions answer (a variable for tests).
var sessionsAnswerLimit = time.Second

func (h *unixHost) ExitCode() int {
	select {
	case <-h.done:
		return h.exitCode
	default:
		return -1
	}
}

// Retire writes "retire" on the pipe; the child hands over once the pipe closes, when this paperboatd exits or execs.
func (h *unixHost) Retire() error {
	_, err := h.channel.Write([]byte("retire\n"))
	return err
}

// Stop closes the pipe (the child exits on EOF) and sends it SIGTERM; the child's group is killed after hostStopLimit or
// when ctx ends.
func (h *unixHost) Stop(ctx context.Context) error {
	// The child leads its own session and process group (Setsid). SIGTERM goes to the child alone: it stops its worker
	// itself, after the goodbye marker the worker's last observation reads (`pb daemon stop`); a group SIGTERM
	// ended the worker before that. The kill below takes the whole group, so no sub-process (worker, carrier)
	// keeps open files into user/ past a set-user, reset or uninstall.
	group := -h.command.Process.Pid
	h.stopOnce.Do(func() {
		_ = h.channel.Close()
		_ = syscall.Kill(h.command.Process.Pid, syscall.SIGTERM)
	})
	limit := time.NewTimer(hostStopLimit)
	defer limit.Stop()
	select {
	case <-h.done:
	case <-limit.C:
	case <-ctx.Done():
	}
	_ = syscall.Kill(group, syscall.SIGKILL) // the leader if it is still draining, and anything left in its group
	<-h.done
	return waitGroupGone(group, 5*time.Second)
}

// waitGroupGone waits until no process is left in the group (kill 0 answers ESRCH). Members orphaned to a PID-1
// paperboatd (a container) are its children then: Wait4 on the group reaps them so a zombie never counts as alive.
func waitGroupGone(group int, limit time.Duration) error {
	for deadline := time.Now().Add(limit); ; {
		for {
			var status syscall.WaitStatus
			if pid, _ := syscall.Wait4(group, &status, syscall.WNOHANG, nil); pid <= 0 {
				break
			}
		}
		if err := syscall.Kill(group, 0); errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("processes of the host child's group %d did not end", -group)
		}
		_ = syscall.Kill(group, syscall.SIGKILL)
		<-time.After(20 * time.Millisecond)
	}
}

// StartHost starts `pb daemon __host` as the login user with the pipe as fd 3 and, on a first container start,
// the enrollment credential on stdin.
func (p *unixPlatform) StartHost(ctx context.Context, record statedir.Install, enrollment []byte) (supervisor.HostChild, error) {
	parent, child, err := hostservice.NewChannel()
	if err != nil {
		return nil, err
	}
	command, err := p.command(context.Background(), record, p.hostEnv, "daemon", "__host")
	if err != nil {
		parent.Close()
		child.Close()
		return nil, err
	}
	command.ExtraFiles = []*os.File{child}
	if enrollment != nil {
		command.Stdin = bytes.NewReader(enrollment)
	}
	err = command.Start()
	child.Close()
	if err != nil {
		parent.Close()
		return nil, err
	}
	host := &unixHost{command: command, channel: parent, ready: make(chan struct{}), sessions: make(chan struct{}, 1), done: make(chan struct{})}
	go func() {
		defer safego.Report()
		p.readChannel(host)
	}()
	go func() {
		err := command.Wait()
		host.exitCode = exitStatus(err)
		close(host.done)
		_ = parent.Close()
	}()
	return host, nil
}

func exitStatus(err error) int {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		return exit.ExitCode()
	default:
		return 1
	}
}

// readChannel reads the host child's pipe until it closes: the line "ready" closes host.ready, "sessions" asks
// for the sessions process.
func (p *unixPlatform) readChannel(host *unixHost) {
	buffer := make([]byte, 64)
	var line []byte
	for {
		n, err := host.channel.Read(buffer)
		for _, b := range buffer[:n] {
			switch {
			case b == '\n':
				switch string(line) {
				case "ready":
					select {
					case <-host.ready:
					default:
						close(host.ready)
					}
				case "sessions":
					select {
					case host.sessions <- struct{}{}:
					default:
					}
				}
				line = line[:0]
			case len(line) < 32:
				line = append(line, b)
			}
		}
		if err != nil {
			return
		}
	}
}

// StartSessions runs `pb daemon __sessions` as the login user in its own session and does not wait: the unit stops
// only paperboatd (KillMode=process, AbandonProcessGroup), so terminals survive a restart or update. A second copy
// exits 3 on its own lock; paperboatd never probes the sessions child itself.
func (p *unixPlatform) StartSessions(ctx context.Context, record statedir.Install) error {
	command, err := p.command(context.Background(), record, nil, "daemon", "__sessions")
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return err
	}
	go func() {
		if err := command.Wait(); err != nil && exitStatus(err) != 3 {
			fmt.Fprintln(p.stderr, "paperboatd: the sessions child ended:", err)
		}
	}()
	return nil
}

// RepairManagedSSH: Linux and macOS serve managed SSH from the system sshd; there is no Paperboat sshd to repair.
func (p *unixPlatform) RepairManagedSSH(context.Context, statedir.Install) error { return nil }

// StopSessions runs `pb daemon __sessions --stop` as the login user and waits for it.
func (p *unixPlatform) StopSessions(ctx context.Context, record statedir.Install) error {
	ctx, cancel := context.WithTimeout(ctx, sessionsStopLimit)
	defer cancel()
	command, err := p.command(ctx, record, nil, "daemon", "__sessions", "--stop")
	if gone := (accountGone{}); errors.As(err, &gone) {
		// No account to run --stop as, but its processes may still run under the recorded uid.
		return stopSessionsOf(ctx, p.executable, record.UID)
	}
	if err != nil {
		return err
	}
	said := &limitedBuffer{limit: 4 << 10}
	command.Stderr = io.MultiWriter(p.stderr, said)
	if err := command.Run(); err != nil {
		return fmt.Errorf("pb daemon __sessions --stop: %w: %s", err, bytes.TrimSpace(said.Bytes()))
	}
	return nil
}

// RunUserDir runs `pb daemon __userdir <op>` as the login user and returns its stdout (bounded). paperboatd never
// works inside user/ itself.
func (p *unixPlatform) RunUserDir(ctx context.Context, record statedir.Install, op string, stdin []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, userDirLimit)
	defer cancel()
	args := append([]string{"daemon", "__userdir"}, strings.Fields(op)...)
	command, err := p.command(ctx, record, nil, args...)
	if err != nil {
		return nil, err
	}
	if stdin != nil {
		command.Stdin = bytes.NewReader(stdin)
	}
	output := &limitedBuffer{limit: userDirOutputLimit}
	command.Stdout = output
	if err := command.Run(); err != nil {
		return nil, fmt.Errorf("pb daemon __userdir %s failed: %w", op, err)
	}
	if output.over {
		return nil, fmt.Errorf("pb daemon __userdir %s printed more than %d bytes", op, userDirOutputLimit)
	}
	return output.Bytes(), nil
}

type limitedBuffer struct {
	buf   bytes.Buffer // not embedded: its ReadFrom (io.Copy, os/exec) would bypass Write's bound
	limit int
	over  bool
}

func (b *limitedBuffer) Write(data []byte) (int, error) {
	if b.buf.Len()+len(data) > b.limit {
		b.over = true
		return len(data), nil
	}
	return b.buf.Write(data)
}

func (b *limitedBuffer) Bytes() []byte { return b.buf.Bytes() }

// ParkUserDir moves RunDir()/user and user/ out of every login user's reach (set-user): the old account's files,
// and any socket it still listens on, end up in a root-only directory, and nothing inside them is opened.
func (p *unixPlatform) ParkUserDir() error {
	if !p.root {
		return errUnavailableUserMode
	}
	for _, dir := range userDirs() {
		if err := p.park(dir); err != nil {
			return err
		}
	}
	return nil
}

// RestoreUserDir undoes ParkUserDir when the new record could not be written (set-user): user/ first, then
// RunDir()/user, each renamed back from where ParkUserDir put it.
func (p *unixPlatform) RestoreUserDir() error {
	dirs := userDirs()
	var result error
	for i := len(dirs) - 1; i >= 0; i-- {
		//paperboat:allow-source-policy atomic-replacement owner=paperboatd reason=set-user-puts-the-old-user-tree-back
		if err := os.Rename(filepath.Join(dirs[i].parking, "user"), dirs[i].path); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, fmt.Errorf("putting %s back failed: %w", dirs[i].path, err))
		}
	}
	return result
}

// parkedRemovalLimit bounds the time set-user spends removing earlier parked trees (it holds the admin lock).
const parkedRemovalLimit = 10 * time.Second

// park moves dir.path to dir.parking/user with one rename(2). A tree parked there before is first renamed to
// old-<time> and then removed best effort within parkedRemovalLimit, never crossing into a mount: a tree the old
// account keeps growing (a process with its cwd inside) is left for the next park and never blocks set-user.
func (p *unixPlatform) park(dir userDir) error {
	owner, group := 0, 0
	if !p.root {
		owner, group = os.Geteuid(), os.Getegid()
	}
	if err := ensureDirByFD(dir.parking, 0o700, owner, group, false); err != nil {
		return err
	}
	target := filepath.Join(dir.parking, "user")
	//paperboat:allow-source-policy atomic-replacement owner=paperboatd reason=set-user-retires-the-previous-parked-tree
	if err := os.Rename(target, filepath.Join(dir.parking, fmt.Sprintf("old-%d", time.Now().UnixNano()))); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("moving the previously parked %s aside failed: %w", target, err)
	}
	p.removeOldParked(dir.parking)
	//paperboat:allow-source-policy atomic-replacement owner=paperboatd reason=set-user-moves-the-old-user-tree-aside
	err := os.Rename(dir.path, target)
	switch {
	case err == nil, errors.Is(err, os.ErrNotExist):
		return nil
	case errors.Is(err, unix.EBUSY):
		return paperboatdRefusal(fmt.Sprintf("%s is a mount point: unmount %s first", dir.path, dir.path))
	case errors.Is(err, unix.EXDEV):
		return paperboatdRefusal(fmt.Sprintf("%s and %s are on different filesystems: keep Paperboat's state directory on one filesystem", dir.path, dir.parking))
	}
	return fmt.Errorf("moving %s aside failed: %w", dir.path, err)
}

// removeOldParked removes the old-* trees in parking within parkedRemovalLimit; what is left is logged and tried
// again at the next park.
func (p *unixPlatform) removeOldParked(parking string) {
	ctx, cancel := context.WithTimeout(context.Background(), parkedRemovalLimit)
	defer cancel()
	old, _ := filepath.Glob(filepath.Join(parking, "old-*"))
	for _, path := range old {
		if err := statedir.RemoveTreeOnDevice(ctx, path); err != nil {
			fmt.Fprintln(p.stderr, "paperboatd: an earlier login user's parked state stays for now:", err)
		}
	}
}

// KeepAwake keeps the computer awake (on) or lets it sleep with the absorbed host-service applier.
func (p *unixPlatform) KeepAwake(ctx context.Context, on bool) error {
	if p.keepAwake == nil {
		return errUnavailableUserMode
	}
	mode := hostservice.AllowSleep
	if on {
		mode = hostservice.KeepAwake
	}
	return p.keepAwake.Apply(ctx, mode)
}

// Restart replaces this paperboatd in place (same PID: a container's PID 1 survives). The host
// child's pipe and the lock are close-on-exec: the child sees EOF and exits; the sessions child stays. Under systemd
// (paperboatd.service is Type=notify) it exits instead and Restart=always starts the new binary: only a process
// systemd starts gets the machine guard's sockets back from the descriptor store, an exec'd one would drop them.
func (p *unixPlatform) Restart(ctx context.Context) error {
	if os.Getenv("NOTIFY_SOCKET") != "" {
		// Asked to restart the unit, systemd starts it as soon as this process is gone; an exit alone waits RestartSec,
		// which stays for a crash loop. Its SIGTERM must not stop the host child, which hands over.
		signal.Ignore(syscall.SIGTERM)
		restartCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := restartUnit(restartCtx); err != nil {
			fmt.Fprintln(p.stderr, "paperboatd: systemd was not asked for the restart, it follows in 2 s:", err)
		}
		exitForRestart(0)
		return nil // only a test's exitForRestart returns
	}
	return syscall.Exec(p.executable, os.Args, os.Environ())
}

// exitForRestart is os.Exit and restartUnit asks systemd; tests replace them.
var (
	exitForRestart = os.Exit
	restartUnit    = func(ctx context.Context) error {
		return service.ExecRunner{}.Run(ctx, "systemctl", "--no-block", "restart", service.PaperboatdSystemdUnit)
	}
)

var _ supervisor.Platform = (*unixPlatform)(nil)

// --- start ---

// containerControlURL is the control server a container names (PAPERBOAT_CONTROL_URL), else the build's.
func containerControlURL(environ func(string) string) (string, error) {
	controlURL := strings.TrimSpace(environ(ControlURLEnv))
	if controlURL == "" {
		controlURL = strings.TrimSpace(buildinfo.DefaultServerURL)
	}
	parsed, err := url.Parse(controlURL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", paperboatdRefusal("PAPERBOAT_CONTROL_URL must be an https URL (this build has no usable default)")
	}
	return strings.TrimRight(controlURL, "/"), nil
}

// readOrCreateInstall reads root/install.json. Without one, a start with no service manager (a container,
// --foreground, or user mode) records the starting account from its own environment; a system
// install without a record refuses: only the installer writes it.
func readOrCreateInstall(createAllowed bool, environ func(string) string) (statedir.Install, error) {
	record, err := statedir.ReadInstall()
	if err == nil || !errors.Is(err, statedir.ErrNotInstalled) {
		return record, err
	}
	if !createAllowed {
		return statedir.Install{}, paperboatdRefusal("Paperboat is not installed on this computer: run the installer")
	}
	controlURL, err := containerControlURL(environ)
	if err != nil {
		return statedir.Install{}, err
	}
	uid, gid := os.Geteuid(), os.Getegid()
	name, home := environ("USER"), filepath.Clean(environ("HOME"))
	if account, err := user.LookupId(strconv.Itoa(uid)); err == nil {
		name = account.Username
		if uid == 0 || !homeUsable(home) {
			home = filepath.Clean(account.HomeDir) // a --user container's HOME is its volume; root keeps its own
		}
	}
	if name == "" {
		name = strconv.Itoa(uid)
	}
	if !homeUsable(home) {
		return statedir.Install{}, paperboatdRefusal("pb daemon needs HOME set to an absolute directory other than /")
	}
	record = statedir.Install{LoginUser: name, UID: uid, GID: gid, Home: home, ControlURL: controlURL, Version: buildinfo.Version, Installed: serverclock.Now().UTC()}
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		return statedir.Install{}, err
	}
	if err := statedir.WriteInstall(record); err != nil {
		return statedir.Install{}, fmt.Errorf("recording the install failed: %w", err)
	}
	return record, nil
}

func homeUsable(value string) bool { return filepath.IsAbs(value) && filepath.Clean(value) != "/" }

// paperboatdLockPath is the one-per-machine lock; a variable for tests.
var paperboatdLockPath = func() string { return filepath.Join(statedir.Base(), "paperboatd.lock") }

// lockPaperboatd takes the lock. held is false when another paperboatd has it. The descriptor is close-on-exec,
// so Restart's exec releases it for the new image.
func lockPaperboatd() (lock *os.File, held bool, err error) {
	path := paperboatdLockPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, false, err
	}
	// 0600: flock ignores the access mode, so a file other accounts can open lets any of them hold it shared and
	// keep paperboatd from ever starting. Fchmod fixes a file left with a wider mode.
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err = file.Chmod(0o600); err == nil {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return file, true, nil
}

// paperboatdSeen reports a running paperboatd without creating anything: its admin socket accepts (the lock file
// is root's 0600, so other accounts cannot probe it).
func paperboatdSeen() bool {
	connection, err := net.DialTimeout("unix", statedir.AdminSocket(), 2*time.Second)
	if err != nil {
		return false
	}
	_ = connection.Close()
	return true
}

// foregroundRunning reports a running paperboatd (a pairing then starts no second supervisor).
var foregroundRunning = paperboatdSeen // replaced in tests

// foregroundSupervisorSeen is a paperboatd running as a container's main command (no service manager), seen
// without creating anything: `docker exec pb login` has no supervisor environment of its own.
func foregroundSupervisorSeen() bool { return noServiceManager() && paperboatdSeen() }

// enrollmentFromEnvironment is the host child's stdin on a first container start: the one-shot credential the
// deployment set, never placed in the child's environment or a file.
func enrollmentFromEnvironment(environ func(string) string) []byte {
	credential := strings.TrimSpace(environ("PAPERBOAT_ENROLLMENT_CREDENTIAL"))
	if credential == "" {
		return nil
	}
	data, _ := json.Marshal(HostEnrollment{Credential: credential, MachineID: strings.TrimSpace(environ("PAPERBOAT_MACHINE_ID"))})
	return data
}

// RunDaemon is `pb daemon` and `pb daemon --foreground` on Linux and macOS: the one-per-machine lock, then the
// shared RunPaperboatd with the Unix platform.
func RunDaemon(ctx context.Context, options PaperboatdOptions, stdout, stderr io.Writer) int {
	ctx, stopSignals := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stopSignals()
	fail := func(err error) int {
		reportPaperboatdFailure(ctx, stderr, err)
		if ctx.Err() != nil {
			return 0
		}
		return paperboatdExitConfig
	}
	root := os.Geteuid() == 0
	if !root {
		// User mode: this process is the login user; statedir resolves under its own state home.
		if err := checkUserStateBases(os.Getenv); err != nil {
			return fail(err)
		}
		if err := os.Setenv(usermode.Env, "1"); err != nil {
			return fail(err)
		}
	}
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.EvalSymlinks(executable)
	}
	if err != nil {
		return fail(fmt.Errorf("resolving the pb executable failed: %w", err))
	}
	lock, held, err := lockPaperboatd()
	if err != nil {
		return fail(fmt.Errorf("taking the service lock failed: %w", err))
	}
	if !held {
		return fail(paperboatdRefusal("the Paperboat service is already running on this computer"))
	}
	defer lock.Close()
	return RunPaperboatd(ctx, newUnixPlatform(executable, root, options.Foreground || noServiceManager() || !root, stdout, stderr))
}

func newUnixPlatform(executable string, root, container bool, stdout, stderr io.Writer) *unixPlatform {
	var sinks sync.Mutex // every child copies its output into these from its own goroutine (unless they are files)
	stdout, stderr = lockedOutput(&sinks, stdout), lockedOutput(&sinks, stderr)
	platform := &unixPlatform{executable: executable, root: root, container: container, stdout: stdout, stderr: stderr, account: lookupChildAccount}
	if root {
		platform.keepAwake = hostservice.NewPlatformApplier(filepath.Join(statedir.RootDir(), "power-baseline.json"))
	} else {
		platform.account = func(record statedir.Install) (childAccount, error) {
			// User mode: the children are this account; a --user container may have no passwd entry for it.
			shell, err := resolveUserShell(record.LoginUser, false, os.Getenv)
			if err != nil {
				return childAccount{}, err
			}
			return childAccount{Name: record.LoginUser, UID: uint32(os.Geteuid()), GID: uint32(os.Getegid()), Home: record.Home, Shell: shell}, nil
		}
	}
	return platform
}

// --- platformHooks: lock, root dirs, install record, user dirs, then the pending update ---

func (p *unixPlatform) output() (io.Writer, io.Writer) { return p.stdout, p.stderr }

// readInstall reads the record, or creates it without a service manager, and checks the login user resolves.
func (p *unixPlatform) readInstall() (statedir.Install, error) {
	record, err := readOrCreateInstall(p.container, os.Getenv)
	if err != nil {
		return statedir.Install{}, err
	}
	if !p.root && record.UID != os.Geteuid() {
		return statedir.Install{}, paperboatdRefusal(fmt.Sprintf("Paperboat on this computer is used by %s; start the service as that account or as root", record.LoginUser))
	}
	if _, err := p.account(record); err != nil {
		return statedir.Install{}, err
	}
	return record, nil
}

// checkStart refuses, once, before any child runs: a service whose environment file is unsafe, a container start
// that cannot work (containerStartReady).
func (p *unixPlatform) checkStart(record statedir.Install) error {
	if p.root && !p.container {
		if err := checkServiceEnvironmentFile(serviceEnvironmentFile); err != nil {
			return err
		}
	}
	if !p.container || record.UID != os.Geteuid() {
		return nil
	}
	return containerStartReady(os.Getenv)
}

func (p *unixPlatform) containerMode() bool { return p.container }

// discardFirstStart undoes a container's refused first start (RunPaperboatd): the install record, the login user's
// trees and the lock it made, then the directories above them while they are empty. A leftover record names this
// account as the computer's login user, and the operator gate then refuses every other account.
func (p *unixPlatform) discardFirstStart() {
	for _, path := range []string{statedir.InstallFile(), paperboatdLockPath()} {
		_ = os.Remove(path)
	}
	for _, path := range []string{statedir.UserDir(), filepath.Join(statedir.RunDir(), "user")} {
		_ = os.RemoveAll(path)
	}
	for _, path := range []string{statedir.RootDir(), statedir.RunDir(), statedir.Base()} {
		_ = os.Remove(path) // fails, and keeps it, when anything else is in it
	}
}

// enrollmentConfirmed has nothing to remove: a container's credential is in its environment.
func (p *unixPlatform) enrollmentConfirmed() {}

// started runs the container's sshd and hands over the container's enrollment credential.
func (p *unixPlatform) started(ctx context.Context, record statedir.Install) []byte {
	if isDarwin {
		go keepDaemonLogBounded(ctx, filepath.Join(statedir.RootDir(), "paperboatd.log")) // the plist's StandardOutPath
	}
	p.hostEnv = startContainerSSHD(ctx, p.container, p.stderr)
	if !p.container {
		return nil
	}
	return enrollmentFromEnvironment(os.Getenv)
}

// PairingFollowsEnv set to 1 tells `pb daemon --foreground` that the pb which started it is about to pair or reset this machine
// (daemoncmd.StartContainerSupervisor), so not being enrolled yet is no reason to refuse.
const PairingFollowsEnv = "PAPERBOAT_PAIRING_FOLLOWS"

// containerStartReady is a container's start check (the foreground supervisor's before paperboatd): the runtime
// state root can be created, and a machine that is not enrolled yet has a token to enroll with. Without it a host
// child that cannot start is restarted forever. A command that started the service to pair or reset through it says so
// (PairingFollowsEnv). Same account only: paperboatd never opens another user's state.
func containerStartReady(environ func(string) string) error {
	root := helperconfig.RuntimeRoot()
	if err := os.MkdirAll(root, 0o700); err != nil {
		return fmt.Errorf("preparing the runtime state %s failed: %w", root, err)
	}
	if _, err := enrollment.LoadRuntimeIdentityForRenewal(root, serverclock.Now().UTC()); err == nil {
		return nil
	}
	if strings.TrimSpace(environ("PAPERBOAT_ENROLLMENT_CREDENTIAL")) == "" && environ(PairingFollowsEnv) != "1" {
		return paperboatdRefusal("this machine is not enrolled: set PAPERBOAT_ENROLLMENT_CREDENTIAL to a token from pb machine add for the first start")
	}
	return nil
}

// listenAdmin opens the admin socket; a variable for tests.
var listenAdmin = adminapi.ListenUnix

// workClient talks to the host child's work socket, refusing a listener that is not the login user's process.
func workClient(record statedir.Install) (*localapi.Client, error) {
	uid := record.UID
	if os.Geteuid() != 0 {
		uid = os.Geteuid()
	}
	return localapi.NewOwnerClient(statedir.WorkSocket(), 5*time.Second, uid)
}

var _ platformHooks = (*unixPlatform)(nil)

// lockedOutput serializes writes to w with mu; an *os.File is passed through (each child gets the descriptor).
func lockedOutput(mu *sync.Mutex, w io.Writer) io.Writer {
	if _, file := w.(*os.File); file || w == nil {
		return w
	}
	return &lockedWriter{mu: mu, w: w}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
