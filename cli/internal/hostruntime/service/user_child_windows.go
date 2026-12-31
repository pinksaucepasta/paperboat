//go:build windows

package service

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/supervisor"
	"golang.org/x/sys/windows"
)

// SupervisorHandleEnv names the inherited handle of the supervisor pipe in the host child (CONTRACT amendment A1):
// the child writes "ready\n" once its work pipe listens and exits when it reads EOF (paperboatd went away).
const SupervisorHandleEnv = "PAPERBOAT_SUPERVISOR_HANDLE"

// UserChildSpec is one process paperboatd (the Paperboat service, LocalSystem) starts as the login user. The command
// line is fixed by paperboatd; nothing here comes from a file the login user can write.
type UserChildSpec struct {
	Executable string
	Arguments  []string
	// UserSID is the login user's SID from root\install.json.
	UserSID string
	// Environment is added to the user's own profile environment (CreateEnvironmentBlock with the user token and
	// bInherit false, so nothing from LocalSystem's environment reaches the child).
	Environment map[string]string
	// LogPath receives stderr (and stdout unless CaptureStdout); empty discards them. Must be a SYSTEM-only path.
	LogPath string
	// Stdin is written to the child's stdin, which is then closed; nil gives it NUL.
	Stdin []byte
	// CaptureStdout > 0 makes stdout a pipe; Output returns up to that many bytes after the child exited.
	CaptureStdout int
	// SupervisorPipe gives the child a duplex pipe handle (SupervisorHandleEnv). Ready is closed on its "ready" line.
	SupervisorPipe bool
	// Breakaway starts the child outside every job (CREATE_BREAKAWAY_FROM_JOB, no kill-on-close job of its own), so it
	// survives a restart of the service: the sessions child. Without it the child is in a kill-on-close job that dies
	// with paperboatd.
	Breakaway bool
	// OwnJob starts the child outside paperboatd's job in a kill-on-close job of its own that the child holds too (a
	// handle duplicated into it): its children (the runtime worker) still end with it, and it outlives paperboatd, so
	// after "retire" it hands over to the next host child (L15). paperboatd keeps its handle to end the job on Stop.
	OwnJob bool
}

// UserChild is a running child process.
type UserChild struct {
	mu        sync.Mutex
	process   windows.Handle
	job       windows.Handle
	profile   *loadedOwnerProfile
	pid       uint32
	done      chan struct{}
	ready     chan struct{}
	sessions  chan struct{} // the child's "sessions" requests (buffered 1: repeats while one waits are dropped)
	readyOnce sync.Once
	code      uint32
	waitErr   error
	pipe      io.ReadWriteCloser // paperboatd's end of the supervisor pipe (overlapped: Close cancels a pending read)
	ownJob    bool               // the child holds its job too (OwnJob): Release leaves it running
	output    []byte
	outputErr error
	outputEnd chan struct{}
}

// ErrUserChildEnvironment means the profile environment is not the login user's (for example LocalSystem's profile).
var ErrUserChildEnvironment = errors.New("the login user's environment could not be built")

// userChildCreationFlags: suspended until it is in its job, no window, its own process group.
func userChildCreationFlags(breakaway bool) uint32 {
	flags := uint32(windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED | windows.EXTENDED_STARTUPINFO_PRESENT)
	if breakaway {
		flags |= windows.CREATE_BREAKAWAY_FROM_JOB
	}
	return flags
}

func validUserChildSpec(spec UserChildSpec) error {
	if !filepath.IsAbs(spec.Executable) || !strings.EqualFold(filepath.Ext(spec.Executable), ".exe") || !validServiceSID(spec.UserSID) || len(spec.Arguments) > 32 || spec.CaptureStdout < 0 || spec.CaptureStdout > 4<<20 || len(spec.Stdin) > 1<<20 {
		return ErrWindowsServiceEntry
	}
	if spec.Breakaway && (spec.SupervisorPipe || spec.CaptureStdout > 0 || spec.OwnJob) {
		return ErrWindowsServiceEntry
	}
	for _, argument := range spec.Arguments {
		if argument == "" || len(argument) > 4096 || strings.ContainsAny(argument, "\x00\r\n") {
			return ErrWindowsServiceEntry
		}
	}
	return nil
}

// childIO holds the handles a child inherits (exactly these: PROC_THREAD_ATTRIBUTE_HANDLE_LIST) and paperboatd's
// ends of its pipes.
type childIO struct {
	inherit    []windows.Handle // child ends; closed in paperboatd after CreateProcess
	stdin      windows.Handle
	stdout     windows.Handle
	stderr     windows.Handle
	stdinWrite windows.Handle // paperboatd's end
	stdoutRead windows.Handle
	pipeServer windows.Handle
	pipeChild  windows.Handle
	attributes *windows.ProcThreadAttributeListContainer
}

func (c *childIO) closeChildEnds() {
	if c.attributes != nil {
		c.attributes.Delete()
		c.attributes = nil
	}
	for _, handle := range c.inherit {
		_ = windows.CloseHandle(handle)
	}
	c.inherit = nil
}

func (c *childIO) closeAll() {
	c.closeChildEnds()
	for _, handle := range []*windows.Handle{&c.stdinWrite, &c.stdoutRead, &c.pipeServer} {
		if *handle != 0 {
			_ = windows.CloseHandle(*handle)
			*handle = 0
		}
	}
}

func inheritableAttributes() *windows.SecurityAttributes {
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), InheritHandle: 1}
}

func openNul(access uint32) (windows.Handle, error) {
	return windows.CreateFile(windows.StringToUTF16Ptr("NUL"), access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, inheritableAttributes(), windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
}

// supervisorPipeName is a fresh, unguessable name; the server is created first with FILE_FLAG_FIRST_PIPE_INSTANCE, so
// no other account can have squatted it.
func supervisorPipeName() (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return `\\.\pipe\paperboat-supervisor-` + hex.EncodeToString(random[:]), nil
}

// supervisorPipeSDDL: only SYSTEM may open the pipe by name. The child uses the handle it inherited, never the name.
const supervisorPipeSDDL = "D:P(A;;GA;;;SY)"

// sddl is supervisorPipeSDDL; a test that does not run as SYSTEM adds its own account.
func newSupervisorPipe(sddl string) (server, child windows.Handle, err error) {
	name, err := supervisorPipeName()
	if err != nil {
		return 0, 0, err
	}
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return 0, 0, err
	}
	serverAttributes := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}
	name16 := windows.StringToUTF16Ptr(name)
	// Overlapped, so closing it cancels readSupervisor's pending read: a synchronous handle serializes the close behind
	// that read, which never ends while the child idles.
	server, err = windows.CreateNamedPipe(name16, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_FIRST_PIPE_INSTANCE|windows.FILE_FLAG_OVERLAPPED, windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 4096, 4096, 0, serverAttributes)
	if err != nil {
		return 0, 0, err
	}
	// Overlapped: the host child reads this end for EOF while it writes "ready". On a synchronous handle Windows
	// serializes the two, so the write waited forever behind the read (fresh installs 2026-12-14: never ready).
	child, err = windows.CreateFile(name16, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, inheritableAttributes(), windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
	if err != nil {
		return 0, 0, errors.Join(err, windows.CloseHandle(server))
	}
	// The client end is open, so this completes at once (ERROR_PIPE_CONNECTED) and needs no OVERLAPPED.
	if err := windows.ConnectNamedPipe(server, nil); err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
		return 0, 0, errors.Join(err, windows.CloseHandle(server), windows.CloseHandle(child))
	}
	return server, child, nil
}

// pipeSDDL is supervisorPipeSDDL; see newSupervisorPipe.
func prepareChildIO(spec UserChildSpec, pipeSDDL string) (_ *childIO, resultErr error) {
	c := &childIO{}
	defer func() {
		if resultErr != nil {
			c.closeAll()
		}
	}()
	var err error
	if spec.Stdin != nil {
		if err = windows.CreatePipe(&c.stdin, &c.stdinWrite, inheritableAttributes(), uint32(len(spec.Stdin))+1); err != nil {
			return nil, err
		}
		if err = windows.SetHandleInformation(c.stdinWrite, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
			c.inherit = append(c.inherit, c.stdin)
			return nil, err
		}
	} else if c.stdin, err = openNul(windows.GENERIC_READ); err != nil {
		return nil, err
	}
	c.inherit = append(c.inherit, c.stdin)
	openLog := func() (windows.Handle, error) {
		if spec.LogPath == "" {
			return openNul(windows.GENERIC_WRITE)
		}
		return openServiceLog(spec.LogPath)
	}
	if spec.CaptureStdout > 0 {
		if err = windows.CreatePipe(&c.stdoutRead, &c.stdout, inheritableAttributes(), 0); err != nil {
			return nil, err
		}
		c.inherit = append(c.inherit, c.stdout)
		if err = windows.SetHandleInformation(c.stdoutRead, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
			return nil, err
		}
	} else {
		if c.stdout, err = openLog(); err != nil {
			return nil, err
		}
		c.inherit = append(c.inherit, c.stdout)
	}
	if c.stderr, err = openLog(); err != nil {
		return nil, err
	}
	c.inherit = append(c.inherit, c.stderr)
	if spec.SupervisorPipe {
		if c.pipeServer, c.pipeChild, err = newSupervisorPipe(pipeSDDL); err != nil {
			return nil, err
		}
		c.inherit = append(c.inherit, c.pipeChild)
	}
	if c.attributes, err = windows.NewProcThreadAttributeList(1); err != nil {
		return nil, err
	}
	if err = c.attributes.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&c.inherit[0]), uintptr(len(c.inherit))*unsafe.Sizeof(c.inherit[0])); err != nil {
		return nil, err
	}
	return c, nil
}

// StartUserChild logs the login user on (the user's interactive session token when signed in, else S4U), drops every
// privilege from the token and starts spec's command as that user with an explicit environment block. The child
// inherits only its three standard handles and, for the host child, the supervisor pipe.
func StartUserChild(spec UserChildSpec) (result *UserChild, resultErr error) {
	if err := validUserChildSpec(spec); err != nil {
		return nil, err
	}
	dropPrivileges, err := enableOwnerLaunchPrivileges()
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, dropPrivileges()) }()
	queried, _, profile, err := enrolledSessionToken(spec.UserSID)
	if err != nil {
		var cleanupErr error
		if profile != nil {
			cleanupErr = errors.Join(cleanupErr, profile.Close())
		}
		if queried != 0 {
			cleanupErr = errors.Join(cleanupErr, queried.Close())
		}
		return nil, errors.Join(err, cleanupErr)
	}
	defer func() { resultErr = errors.Join(resultErr, queried.Close()) }()
	defer func() {
		if profile != nil {
			resultErr = errors.Join(resultErr, profile.Close())
		}
	}()
	var primary windows.Token
	access := uint32(windows.TOKEN_ASSIGN_PRIMARY | windows.TOKEN_DUPLICATE | windows.TOKEN_IMPERSONATE | windows.TOKEN_QUERY | windows.TOKEN_ADJUST_DEFAULT | windows.TOKEN_ADJUST_SESSIONID | windows.TOKEN_ADJUST_PRIVILEGES)
	if err := windows.DuplicateTokenEx(queried, access, nil, windows.SecurityImpersonation, windows.TokenPrimary, &primary); err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, primary.Close()) }()
	if err := validateOwnerToken(primary, spec.UserSID); err != nil {
		return nil, err
	}
	if err := ownNewObjectsAsUser(primary); err != nil {
		return nil, err
	}
	if err := stripOwnerTokenPrivileges(primary); err != nil {
		return nil, err
	}
	command, err := windows.UTF16FromString(windows.ComposeCommandLine(append([]string{spec.Executable}, spec.Arguments...)))
	if err != nil {
		return nil, err
	}
	// The working directory is the system directory, never the user-writable profile (no planted relative files).
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	workDir, err := windows.UTF16PtrFromString(system)
	if err != nil {
		return nil, err
	}
	profileEnvironment, err := primary.Environ(false)
	if err != nil {
		return nil, err
	}
	cio, err := prepareChildIO(spec, supervisorPipeSDDL)
	if err != nil {
		return nil, err
	}
	defer func() {
		if resultErr != nil {
			cio.closeAll()
		}
	}()
	var pipe io.ReadWriteCloser
	if cio.pipeServer != 0 {
		if pipe, err = winio.NewOpenFile(cio.pipeServer); err != nil {
			return nil, err
		}
		cio.pipeServer = 0 // pipe owns it now
		defer func() {
			if resultErr != nil {
				_ = pipe.Close()
			}
		}()
	}
	overrides := make(map[string]string, len(spec.Environment)+1)
	for key, value := range spec.Environment {
		overrides[key] = value
	}
	if spec.SupervisorPipe {
		overrides[SupervisorHandleEnv] = strconv.FormatUint(uint64(cio.pipeChild), 10)
	}
	environment, err := UserChildEnvironment(profileEnvironment, overrides)
	if err != nil {
		return nil, err
	}
	block, err := environmentBlock(environment)
	if err != nil {
		return nil, err
	}
	startup := &windows.StartupInfoEx{StartupInfo: enrolledProcessStartupInfo()}
	startup.Cb = uint32(unsafe.Sizeof(*startup))
	startup.Flags |= windows.STARTF_USESTDHANDLES
	startup.StdInput, startup.StdOutput, startup.StdErr = cio.stdin, cio.stdout, cio.stderr
	startup.ProcThreadAttributeList = cio.attributes.List()
	var info windows.ProcessInformation
	// hidden: userChildCreationFlags sets CREATE_NO_WINDOW.
	if err := windows.CreateProcessAsUser(primary, nil, &command[0], nil, nil, true, userChildCreationFlags(spec.Breakaway || spec.OwnJob), &block[0], workDir, &startup.StartupInfo, &info); err != nil {
		if (spec.Breakaway || spec.OwnJob) && errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return nil, errors.Join(errors.New("the Paperboat service runs in a job that does not allow its child process to break away"), err)
		}
		return nil, err
	}
	cio.closeChildEnds()
	var job windows.Handle
	if !spec.Breakaway {
		if job, err = killOnCloseJob(); err != nil {
			return nil, errors.Join(err, cleanFailedEnrolledLaunch(info, 0))
		}
		if err := windows.AssignProcessToJobObject(job, info.Process); err != nil {
			return nil, errors.Join(err, cleanFailedEnrolledLaunch(info, job))
		}
		if spec.OwnJob {
			if err := holdJobInProcess(job, info.Process); err != nil {
				return nil, errors.Join(err, cleanFailedEnrolledLaunch(info, job))
			}
		}
	}
	if _, err := windows.ResumeThread(info.Thread); err != nil {
		return nil, errors.Join(err, cleanFailedEnrolledLaunch(info, job))
	}
	_ = windows.Close(info.Thread)
	child := &UserChild{process: info.Process, job: job, pid: info.ProcessId, done: make(chan struct{}), ready: make(chan struct{}), sessions: make(chan struct{}, 1), pipe: pipe, ownJob: spec.OwnJob}
	child.profile, profile = profile, nil // loaded while the child runs
	if spec.Stdin != nil {
		stdin := os.NewFile(uintptr(cio.stdinWrite), "stdin")
		cio.stdinWrite = 0
		go func() {
			_, _ = stdin.Write(spec.Stdin)
			_ = stdin.Close()
		}()
	}
	if spec.CaptureStdout > 0 {
		child.outputEnd = make(chan struct{})
		stdout := os.NewFile(uintptr(cio.stdoutRead), "stdout")
		cio.stdoutRead = 0
		go func() {
			defer close(child.outputEnd)
			data, err := readAllLimited(stdout, spec.CaptureStdout)
			_ = stdout.Close()
			child.mu.Lock()
			child.output, child.outputErr = data, err
			child.mu.Unlock()
		}()
	}
	if spec.SupervisorPipe {
		go child.readSupervisor()
	}
	if err := child.watch(); err != nil {
		child.closePipe()
		return nil, errors.Join(err, child.closeHandles())
	}
	return child, nil
}

func readAllLimited(reader io.Reader, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, int64(limit)+1))
	if len(data) > limit {
		return data[:limit], errors.New("the child's output is larger than allowed")
	}
	return data, err
}

// readSupervisor closes Ready on the child's "ready" line and passes its "sessions" requests to Sessions. A line
// longer than 64 bytes is skipped. The pipe stays open until Stop or Release.
func (c *UserChild) readSupervisor() {
	c.mu.Lock()
	pipe := c.pipe
	c.mu.Unlock()
	if pipe == nil {
		return
	}
	// closePipe's Close cancels a pending Read (os.ErrClosed), so this goroutine never blocks it.
	reader := bufio.NewReaderSize(pipe, 64)
	long := false
	for {
		line, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			long = true // the rest of this line is read and skipped
			continue
		}
		if !long {
			switch strings.TrimSpace(string(line)) {
			case "ready":
				c.readyOnce.Do(func() { close(c.ready) })
			case "sessions":
				select {
				case c.sessions <- struct{}{}:
				default:
				}
			}
		}
		long = false
		if err != nil {
			return
		}
	}
}

func (c *UserChild) watch() error {
	var wait windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), c.process, windows.CurrentProcess(), &wait, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return errors.Join(err, c.terminate())
	}
	go func() {
		result, err := windows.WaitForSingleObject(wait, windows.INFINITE)
		var code uint32
		if err == nil && result == windows.WAIT_OBJECT_0 {
			err = windows.GetExitCodeProcess(wait, &code)
		} else if err == nil {
			err = windows.ERROR_INVALID_HANDLE
		}
		_ = windows.CloseHandle(wait)
		c.mu.Lock()
		c.code, c.waitErr = code, err
		c.mu.Unlock()
		close(c.done)
	}()
	return nil
}

func (c *UserChild) terminate() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.job != 0 {
		return windows.TerminateJobObject(c.job, 1)
	}
	if c.process != 0 {
		return windows.TerminateProcess(c.process, 1)
	}
	return nil
}

// PID is the child's process id.
func (c *UserChild) PID() uint32 { return c.pid }

// Ready is closed once the child wrote "ready" on the supervisor pipe (never for a child without one).
func (c *UserChild) Ready() <-chan struct{} { return c.ready }

// Sessions delivers the host child's requests to start the sessions process.
func (c *UserChild) Sessions() <-chan struct{} { return c.sessions }

// AnswerSessions writes paperboatd's answer to a sessions request; a host child that does not read within a second
// does not hold paperboatd.
func (c *UserChild) AnswerSessions(err error) error {
	c.mu.Lock()
	pipe := c.pipe
	c.mu.Unlock()
	if pipe == nil {
		return errors.New("the host child's supervisor pipe is closed")
	}
	deadline, ok := pipe.(interface{ SetWriteDeadline(time.Time) error })
	if ok {
		if err := deadline.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			return err
		}
	}
	_, writeErr := io.WriteString(pipe, supervisor.SessionsAnswerLine(err))
	if ok {
		// Cleared: left set, it failed Retire's write at the next install (canary-t 2026-12-17, Unix).
		writeErr = errors.Join(writeErr, deadline.SetWriteDeadline(time.Time{}))
	}
	return writeErr
}

// Done is closed when the child exited.
func (c *UserChild) Done() <-chan struct{} { return c.done }

// ExitCode is the child's exit code once Done is closed (-1 before, or when it could not be read).
func (c *UserChild) ExitCode() int {
	select {
	case <-c.done:
	default:
		return -1
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.waitErr != nil {
		return -1
	}
	return int(c.code)
}

// Output is the captured stdout (CaptureStdout) once the child exited and its stdout closed.
func (c *UserChild) Output() ([]byte, error) {
	if c.outputEnd == nil {
		return nil, nil
	}
	<-c.done
	<-c.outputEnd
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.output, c.outputErr
}

// userChildStopLimit bounds a child's own shutdown after its supervisor pipe closed when ctx has no deadline.
const userChildStopLimit = 20 * time.Second

// Stop closes the supervisor pipe (the child exits on EOF), waits until ctx's deadline (or userChildStopLimit), then
// ends the child's job or process and releases the handles.
func (c *UserChild) Stop(ctx context.Context) error {
	c.closePipe()
	limit := time.NewTimer(userChildStopLimit)
	defer limit.Stop()
	select {
	case <-c.done:
	case <-ctx.Done():
	case <-limit.C:
	}
	select {
	case <-c.done:
	default:
		if err := c.terminate(); err != nil {
			return err
		}
		select {
		case <-c.done:
		case <-time.After(15 * time.Second):
			return windows.ERROR_TIMEOUT
		}
	}
	return c.closeHandles()
}

func (c *UserChild) closePipe() {
	c.mu.Lock()
	pipe := c.pipe
	c.pipe = nil
	c.mu.Unlock()
	if pipe != nil {
		// Cancels readSupervisor's pending read (CancelIoEx), then closes paperboatd's only handle: the child reads EOF.
		_ = pipe.Close()
	}
}

func (c *UserChild) closeHandles() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var result error
	if c.process != 0 {
		result = errors.Join(result, windows.CloseHandle(c.process))
		c.process = 0
	}
	if c.job != 0 {
		result = errors.Join(result, windows.CloseHandle(c.job))
		c.job = 0
	}
	if c.profile != nil {
		result = errors.Join(result, c.profile.Close())
		c.profile = nil
	}
	return result
}

// holdJobInProcess duplicates job into process, which never uses the handle: it keeps the job (and its kill-on-close)
// alive exactly as long as that process runs, whoever else closes theirs.
func holdJobInProcess(job, process windows.Handle) error {
	var held windows.Handle
	return windows.DuplicateHandle(windows.CurrentProcess(), job, process, &held, 0, false, windows.DUPLICATE_SAME_ACCESS)
}

// Retire writes "retire" on the supervisor pipe: paperboatd restarts and exits without stopping the child (OwnJob),
// which hands over to the next host child once the pipe closes with paperboatd (L15).
func (c *UserChild) Retire() error {
	c.mu.Lock()
	pipe := c.pipe
	c.mu.Unlock()
	writer, ok := pipe.(io.Writer)
	if !ok {
		return windows.ERROR_INVALID_HANDLE
	}
	// The server end is overlapped, so this write does not queue behind readSupervisor's pending read.
	_, err := writer.Write([]byte("retire\n"))
	return err
}

// Release closes paperboatd's handles without ending a broken-away child (the sessions child) or one that holds its
// own job (OwnJob). The child's profile stays loaded until it exits, or paperboatd does.
func (c *UserChild) Release() error {
	c.mu.Lock()
	inJob := c.job != 0 && !c.ownJob
	var profile *loadedOwnerProfile
	if !inJob {
		profile, c.profile = c.profile, nil
	}
	c.mu.Unlock()
	if inJob {
		return errors.New("a child in a kill-on-close job cannot be released")
	}
	if profile != nil {
		go func() {
			<-c.done
			if err := profile.Close(); err != nil {
				slog.Warn("unload the user profile of an ended child", "error", err.Error())
			}
		}()
	}
	c.closePipe()
	return c.closeHandles()
}

// UserChildEnvironment builds the child's environment from the user's profile block (what CreateEnvironmentBlock
// returns for the user token with bInherit false) and paperboatd's overrides. It refuses a profile that belongs to
// LocalSystem or a service account (USERPROFILE in systemprofile or ServiceProfiles), so a token mix-up never starts
// a child with SYSTEM's environment. Keys are upper-cased (Windows names are case-insensitive) and sorted.
func UserChildEnvironment(profile []string, overrides map[string]string) ([]string, error) {
	values := make(map[string]string, len(profile)+len(overrides))
	for _, entry := range profile {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			// "=C:=C:\..." drive entries start with '='; the child needs none.
			continue
		}
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "PAPERBOAT_") {
			continue // only paperboatd's overrides set PAPERBOAT_* (the user's registry environment never does)
		}
		values[key] = value
	}
	userProfile := strings.ToLower(values["USERPROFILE"])
	if userProfile == "" || strings.Contains(userProfile, `\systemprofile`) || strings.Contains(userProfile, `\serviceprofiles\`) {
		return nil, ErrUserChildEnvironment
	}
	for key, value := range overrides {
		if !serviceEntryEnvironmentKey(key) || strings.ContainsAny(value, "\x00\r\n") {
			return nil, ErrUserChildEnvironment
		}
		values[strings.ToUpper(key)] = value
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	entries := make([]string, 0, len(keys))
	for _, key := range keys {
		entries = append(entries, key+"="+values[key])
	}
	return entries, nil
}

func environmentBlock(entries []string) ([]uint16, error) {
	block := make([]uint16, 0, len(entries)*16+2)
	for _, entry := range entries {
		if strings.ContainsRune(entry, '\x00') {
			return nil, windows.ERROR_INVALID_PARAMETER
		}
		encoded, err := windows.UTF16FromString(entry)
		if err != nil {
			return nil, err
		}
		block = append(block, encoded...)
	}
	if len(block) == 0 {
		block = append(block, 0)
	}
	return append(block, 0), nil
}
