//go:build windows

package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

var errCovR3win09Boom = errors.New("covr3win09 forced failure")

var covR3win09ProcGetHandleInformation = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetHandleInformation")
var covR3win09ProcGetProcessHandleCount = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount")

func covR3win09HandleFlags(handle windows.Handle) (uint32, error) {
	var flags uint32
	if result, _, err := covR3win09ProcGetHandleInformation.Call(uintptr(handle), uintptr(unsafe.Pointer(&flags))); result == 0 {
		return 0, err
	}
	return flags, nil
}

func covR3win09AssertHandleClosed(t *testing.T, handle windows.Handle) {
	t.Helper()
	if _, err := windows.GetFileType(handle); err == nil {
		t.Fatalf("handle %#x is still open", uintptr(handle))
	}
}

func covR3win09AssertHandleOpen(t *testing.T, handle windows.Handle) {
	t.Helper()
	if _, err := windows.GetFileType(handle); err != nil {
		t.Fatalf("handle %#x should be open: %v", uintptr(handle), err)
	}
}

func covR3win09Inherited(t *testing.T, handle windows.Handle) bool {
	t.Helper()
	flags, err := covR3win09HandleFlags(handle)
	if err != nil {
		t.Fatalf("GetHandleInformation(%#x): %v", uintptr(handle), err)
	}
	return flags&windows.HANDLE_FLAG_INHERIT != 0
}

func covR3win09ProcessHandleCount(t *testing.T) uint32 {
	t.Helper()
	var count uint32
	if result, _, err := covR3win09ProcGetProcessHandleCount.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&count))); result == 0 {
		t.Fatalf("GetProcessHandleCount: %v", err)
	}
	return count
}

// covR3win09SupervisorPipeSDDL matches the sibling supervisor-pipe tests: the
// production pipe allows only SYSTEM, so a non-SYSTEM test process adds its own
// account to open the child end by name.
func covR3win09SupervisorPipeSDDL(t *testing.T) string {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if user.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
		return supervisorPipeSDDL
	}
	return supervisorPipeSDDL + "(A;;GA;;;" + user.User.Sid.String() + ")"
}

// covR3win09RunningAsSystem reports whether this test process is LocalSystem:
// prepareChildIO (user_child_windows.go:237) hardcodes supervisorPipeSDDL.
func covR3win09RunningAsSystem() bool {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err != nil {
		return false
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		return false
	}
	return user.User.Sid.String() == "S-1-5-18"
}

type covR3win09FailReader struct {
	data []byte
	err  error
	done bool
}

func (r *covR3win09FailReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, r.err
	}
	r.done = true
	return copy(p, r.data), r.err
}

func TestCovR3Win09CloseChildEndsClosesInheritedHandles(t *testing.T) {
	var read1, write1 windows.Handle
	if err := windows.CreatePipe(&read1, &write1, inheritableAttributes(), 0); err != nil {
		t.Fatal(err)
	}
	var read2, write2 windows.Handle
	if err := windows.CreatePipe(&read2, &write2, inheritableAttributes(), 0); err != nil {
		_ = windows.CloseHandle(read1)
		_ = windows.CloseHandle(write1)
		t.Fatal(err)
	}
	inherit := []windows.Handle{read1, write2}
	attributes, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := attributes.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&inherit[0]), uintptr(len(inherit))*unsafe.Sizeof(inherit[0])); err != nil {
		t.Fatal(err)
	}
	cio := &childIO{inherit: inherit, attributes: attributes}
	cio.closeChildEnds()
	if cio.attributes != nil || cio.inherit != nil {
		t.Fatalf("closeChildEnds left attributes=%v inherit=%v", cio.attributes, cio.inherit)
	}
	covR3win09AssertHandleClosed(t, read1)
	covR3win09AssertHandleClosed(t, write2)
	// Only the listed handles were closed.
	covR3win09AssertHandleOpen(t, write1)
	covR3win09AssertHandleOpen(t, read2)
	// A second call is a safe no-op.
	cio.closeChildEnds()
	if cio.attributes != nil || cio.inherit != nil {
		t.Fatalf("second closeChildEnds left attributes=%v inherit=%v", cio.attributes, cio.inherit)
	}
	_ = windows.CloseHandle(write1)
	_ = windows.CloseHandle(read2)
}

func TestCovR3Win09CloseAllZeroesParentEnds(t *testing.T) {
	var stdin, stdinWrite windows.Handle
	if err := windows.CreatePipe(&stdin, &stdinWrite, inheritableAttributes(), 0); err != nil {
		t.Fatal(err)
	}
	var stdoutRead, stdout windows.Handle
	if err := windows.CreatePipe(&stdoutRead, &stdout, inheritableAttributes(), 0); err != nil {
		t.Fatal(err)
	}
	pipeServer, err := openNul(windows.GENERIC_READ)
	if err != nil {
		t.Fatal(err)
	}
	inherit := []windows.Handle{stdin, stdout}
	attributes, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := attributes.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&inherit[0]), uintptr(len(inherit))*unsafe.Sizeof(inherit[0])); err != nil {
		t.Fatal(err)
	}
	cio := &childIO{inherit: inherit, stdinWrite: stdinWrite, stdoutRead: stdoutRead, pipeServer: pipeServer, attributes: attributes}
	captured := []windows.Handle{stdin, stdout, stdinWrite, stdoutRead, pipeServer}
	cio.closeAll()
	if cio.stdinWrite != 0 || cio.stdoutRead != 0 || cio.pipeServer != 0 {
		t.Fatalf("closeAll left parent ends: stdinWrite=%#x stdoutRead=%#x pipeServer=%#x", uintptr(cio.stdinWrite), uintptr(cio.stdoutRead), uintptr(cio.pipeServer))
	}
	if cio.attributes != nil || cio.inherit != nil {
		t.Fatalf("closeAll left attributes=%v inherit=%v", cio.attributes, cio.inherit)
	}
	for _, handle := range captured {
		covR3win09AssertHandleClosed(t, handle)
	}
	// A second closeAll is a safe no-op.
	cio.closeAll()
	if cio.stdinWrite != 0 || cio.stdoutRead != 0 || cio.pipeServer != 0 || cio.attributes != nil || cio.inherit != nil {
		t.Fatalf("second closeAll mutated state: %+v", cio)
	}
}

func TestCovR3Win09NewSupervisorPipeConnectsAndRoundTrips(t *testing.T) {
	sddl := covR3win09SupervisorPipeSDDL(t)
	server, child, err := newSupervisorPipe(sddl)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = windows.CloseHandle(child) }()
	defer func() { _ = windows.CloseHandle(server) }()
	if server == 0 || child == 0 || server == child {
		t.Fatalf("newSupervisorPipe handles server=%#x child=%#x", uintptr(server), uintptr(child))
	}
	var written uint32
	if err := windows.WriteFile(child, []byte("ready\n"), &written, nil); err != nil {
		t.Fatalf("write to pipe child: %v", err)
	}
	buffer := make([]byte, 64)
	var readCount uint32
	if err := windows.ReadFile(server, buffer, &readCount, nil); err != nil {
		t.Fatalf("read from pipe server: %v", err)
	}
	if got := string(buffer[:readCount]); got != "ready\n" {
		t.Fatalf("pipe round-trip = %q, want %q", got, "ready\n")
	}
	// While the first pipe is open, a second must succeed (FILE_FLAG_FIRST_PIPE_INSTANCE
	// refuses an already-taken random name) with distinct handles and payload.
	server2, child2, err := newSupervisorPipe(sddl)
	if err != nil {
		t.Fatalf("second newSupervisorPipe: %v", err)
	}
	defer func() { _ = windows.CloseHandle(child2) }()
	defer func() { _ = windows.CloseHandle(server2) }()
	if server2 == 0 || child2 == 0 || server2 == server || child2 == child || server2 == child || child2 == server {
		t.Fatalf("second pipe handles collide: server=%#x child=%#x server2=%#x child2=%#x", uintptr(server), uintptr(child), uintptr(server2), uintptr(child2))
	}
	if err := windows.WriteFile(child2, []byte("second\n"), &written, nil); err != nil {
		t.Fatalf("write to second pipe child: %v", err)
	}
	if err := windows.ReadFile(server2, buffer, &readCount, nil); err != nil {
		t.Fatalf("read from second pipe server: %v", err)
	}
	if got := string(buffer[:readCount]); got != "second\n" {
		t.Fatalf("second pipe round-trip = %q, want %q", got, "second\n")
	}
}

func checkCovR3Win09PrepareChildIO(t *testing.T, supervisorPipe bool) {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "child.log")
	// Pre-create the log as the sibling test does: openServiceLog gives a newly
	// created file a SYSTEM+Administrators-only DACL the unelevated test cannot read.
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Size Stdin to the payload written below: prepareChildIO sizes the pipe to len(Stdin)+1.
	spec := UserChildSpec{Stdin: []byte("hello"), CaptureStdout: 4096, SupervisorPipe: supervisorPipe, LogPath: logPath}
	cio, err := prepareChildIO(spec)
	if err != nil {
		t.Fatal(err)
	}
	defer cio.closeAll()
	if cio.attributes == nil {
		t.Fatal("prepareChildIO left attributes nil")
	}
	want := map[windows.Handle]bool{cio.stdin: true, cio.stdout: true, cio.stderr: true}
	parents := map[string]windows.Handle{"stdinWrite": cio.stdinWrite, "stdoutRead": cio.stdoutRead}
	if supervisorPipe {
		want[cio.pipeChild] = true
		parents["pipeServer"] = cio.pipeServer
	} else if cio.pipeChild != 0 || cio.pipeServer != 0 {
		t.Fatalf("without SupervisorPipe, pipe handles should be zero: server=%#x child=%#x", uintptr(cio.pipeServer), uintptr(cio.pipeChild))
	}
	if len(want) != len(parents)+1 {
		t.Fatalf("child handles collide: stdin=%#x stdout=%#x stderr=%#x pipeChild=%#x", uintptr(cio.stdin), uintptr(cio.stdout), uintptr(cio.stderr), uintptr(cio.pipeChild))
	}
	if len(cio.inherit) != len(want) {
		t.Fatalf("len(inherit) = %d, want %d", len(cio.inherit), len(want))
	}
	for _, handle := range cio.inherit {
		if !want[handle] {
			t.Fatalf("unexpected inherited handle %#x", uintptr(handle))
		}
		delete(want, handle)
	}
	if len(want) != 0 {
		t.Fatalf("inherited list misses child handles %v", want)
	}
	for _, handle := range cio.inherit {
		if !covR3win09Inherited(t, handle) {
			t.Fatalf("child end %#x is not inheritable", uintptr(handle))
		}
	}
	for name, handle := range parents {
		if handle == 0 {
			t.Fatalf("%s is zero", name)
		}
		if covR3win09Inherited(t, handle) {
			t.Fatalf("parent end %s (%#x) is inheritable", name, uintptr(handle))
		}
	}
	write := func(handle windows.Handle, payload string) {
		t.Helper()
		var written uint32
		if err := windows.WriteFile(handle, []byte(payload), &written, nil); err != nil {
			t.Fatalf("write %#x: %v", uintptr(handle), err)
		}
		if written != uint32(len(payload)) {
			t.Fatalf("write %#x wrote %d bytes, want %d", uintptr(handle), written, len(payload))
		}
	}
	read := func(handle windows.Handle, want string) {
		t.Helper()
		buffer := make([]byte, 64)
		var readCount uint32
		if err := windows.ReadFile(handle, buffer, &readCount, nil); err != nil {
			t.Fatalf("read %#x: %v", uintptr(handle), err)
		}
		if got := string(buffer[:readCount]); got != want {
			t.Fatalf("read %#x = %q, want %q", uintptr(handle), got, want)
		}
	}
	write(cio.stdinWrite, "hello")
	read(cio.stdin, "hello")
	write(cio.stdout, "world")
	read(cio.stdoutRead, "world")
	write(cio.stderr, "log-line\n")
	if supervisorPipe {
		write(cio.pipeChild, "ready\n")
		read(cio.pipeServer, "ready\n")
	}
	cio.closeAll()
	contents, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "log-line\n" {
		t.Fatalf("log contents = %q, want %q", contents, "log-line\n")
	}
}

func TestCovR3Win09PrepareChildIOInheritsOnlyChildEnds(t *testing.T) {
	t.Run("standard_handles", func(t *testing.T) {
		checkCovR3Win09PrepareChildIO(t, false)
	})
	t.Run("with_supervisor_pipe", func(t *testing.T) {
		if !covR3win09RunningAsSystem() {
			t.Skip("prepareChildIO (user_child_windows.go:237) hardcodes supervisorPipeSDDL; testing SupervisorPipe:true as a non-SYSTEM user needs an sddl parameter in product code")
		}
		checkCovR3Win09PrepareChildIO(t, true)
	})
}

func TestCovR3Win09PrepareChildIOErrorRollsBackHandles(t *testing.T) {
	spec := UserChildSpec{Stdin: []byte("x"), CaptureStdout: 4096, LogPath: filepath.Join(t.TempDir(), "missing-dir", "child.log")}
	// Warm up lazy runtime and DLL state before measuring.
	if cio, err := prepareChildIO(spec); err == nil {
		t.Fatalf("prepareChildIO with a missing log directory succeeded: %+v", cio)
	}
	before := covR3win09ProcessHandleCount(t)
	for i := 0; i < 20; i++ {
		cio, err := prepareChildIO(spec)
		if err == nil {
			t.Fatalf("attempt %d: prepareChildIO with a missing log directory succeeded: %+v", i, cio)
		}
		if cio != nil {
			t.Fatalf("attempt %d: failed prepareChildIO returned a childIO", i)
		}
	}
	after := covR3win09ProcessHandleCount(t)
	// Without the rollback defer each attempt leaks its stdin and stdout pipe
	// handles (4 per attempt, 80 total); allow a few transient runtime handles.
	if after > before+8 {
		t.Fatalf("failed prepareChildIO leaked handles: before=%d after=%d", before, after)
	}
}

func TestCovR3Win09ReadAllLimitedTruncatesPastLimit(t *testing.T) {
	data, err := readAllLimited(strings.NewReader("12345"), 3)
	if string(data) != "123" || err == nil {
		t.Fatalf("limit 3: data=%q err=%v, want %q and an error", data, err, "123")
	}
	data, err = readAllLimited(strings.NewReader("12345"), 5)
	if string(data) != "12345" || err != nil {
		t.Fatalf("limit 5: data=%q err=%v, want %q and nil", data, err, "12345")
	}
	data, err = readAllLimited(strings.NewReader("12345"), 10)
	if string(data) != "12345" || err != nil {
		t.Fatalf("limit 10: data=%q err=%v, want %q and nil", data, err, "12345")
	}
	failing := &covR3win09FailReader{data: []byte("ab"), err: errCovR3win09Boom}
	data, err = readAllLimited(failing, 10)
	if string(data) != "ab" || !errors.Is(err, errCovR3win09Boom) {
		t.Fatalf("failing reader: data=%q err=%v, want %q and errCovR3win09Boom", data, err, "ab")
	}
}
