//go:build windows

package service

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

const ownJobHelperEnv = "PAPERBOAT_TEST_OWN_JOB_HELPER"

// L15: the host child holds its own kill-on-close job. paperboatd closing its handle (it exits for an update or
// reinstall) leaves the child and its children running, so it can hand over to the next host child; the child's own
// exit still ends its children (the runtime worker), as paperboatd's job did. Before, the host child shared a job that
// died with paperboatd.
func TestOwnJobOutlivesTheParentHandleAndEndsWithTheChild(t *testing.T) {
	child := exec.Command(os.Args[0], "-test.run=^TestOwnJobHelper$")
	child.Env = append(os.Environ(), ownJobHelperEnv+"=child")
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_DUP_HANDLE|windows.SYNCHRONIZE, false, uint32(child.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	job, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		_ = windows.CloseHandle(job)
		t.Fatal(err)
	}
	if err := holdJobInProcess(job, process); err != nil {
		_ = windows.CloseHandle(job)
		t.Fatal(err)
	}
	_ = windows.CloseHandle(job) // paperboatd exits
	if alive(t, process) == false {
		t.Fatal("the child ended with paperboatd's job handle")
	}
	// Started after the assignment, the grandchild is in the child's job.
	if _, err := io.WriteString(stdin, "go\n"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("grandchild pid %q: %v", line, err)
	}
	grandchild, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(grandchild)
	t.Cleanup(func() { _ = windows.TerminateProcess(grandchild, 1) })
	if !alive(t, grandchild) {
		t.Fatal("the grandchild did not start")
	}
	_ = child.Process.Kill() // the host child exits: its job handle closes
	if event, err := windows.WaitForSingleObject(grandchild, 10_000); err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("the grandchild outlived the child that held its job (wait %d, %v)", event, err)
	}
}

func alive(t *testing.T, process windows.Handle) bool {
	t.Helper()
	event, err := windows.WaitForSingleObject(process, 200)
	if err != nil {
		t.Fatal(err)
	}
	return event == uint32(windows.WAIT_TIMEOUT)
}

// TestOwnJobHelper is the child (it starts a grandchild on "go" and prints its pid) and the grandchild (it sleeps).
func TestOwnJobHelper(t *testing.T) {
	switch os.Getenv(ownJobHelperEnv) {
	case "child":
		if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		grandchild := exec.Command(os.Args[0], "-test.run=^TestOwnJobHelper$")
		grandchild.Env = append(os.Environ(), ownJobHelperEnv+"=grandchild")
		if err := grandchild.Start(); err != nil {
			t.Fatal(err)
		}
		os.Stdout.WriteString(strconv.Itoa(grandchild.Process.Pid) + "\n")
		time.Sleep(2 * time.Minute)
	case "grandchild":
		time.Sleep(2 * time.Minute)
	default:
		t.Skip("helper process")
	}
}

// The host child's spec holds the supervisor pipe and its own job; a broken-away child (sessions) holds neither.
func TestUserChildSpecOwnJob(t *testing.T) {
	host := UserChildSpec{Executable: `C:\Program Files\Paperboat\bin\pb.exe`, Arguments: []string{"daemon", "__host"}, UserSID: "S-1-5-21-1-2-3-1001", SupervisorPipe: true, OwnJob: true}
	if err := validUserChildSpec(host); err != nil {
		t.Fatalf("host child spec refused: %v", err)
	}
	both := host
	both.SupervisorPipe, both.Breakaway = false, true
	if err := validUserChildSpec(both); err == nil {
		t.Fatal("Breakaway (no job) and OwnJob together must be refused")
	}
}

// paperboatd's "retire" reaches the host child while paperboatd's own read of the pipe is pending (the synchronous
// server end would otherwise queue the write behind that read, as closePipe's did).
func TestSupervisorPipeCarriesRetireWhileParentReads(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	server, childHandle, err := newSupervisorPipe(supervisorPipeSDDL + "(A;;GA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	pipe, err := winio.NewOpenFile(server)
	if err != nil {
		t.Fatal(err)
	}
	parent := &UserChild{pipe: pipe, ready: make(chan struct{})}
	go parent.readSupervisor()
	end := os.NewFile(uintptr(childHandle), "supervisor-child")
	defer end.Close()
	got := make(chan string, 1)
	go func() {
		lines := bufio.NewScanner(end)
		for lines.Scan() {
			if lines.Text() == "retire" {
				got <- "retire"
				return
			}
		}
		got <- "EOF"
	}()
	time.Sleep(100 * time.Millisecond) // paperboatd's read is now pending
	retired := make(chan error, 1)
	go func() { retired <- parent.Retire() }()
	select {
	case err := <-retired:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal(`writing "retire" blocked behind paperboatd's pending read`)
	}
	select {
	case line := <-got:
		if line != "retire" {
			t.Fatalf("the child read %s, want retire", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal(`the child never read "retire"`)
	}
	parent.closePipe()
}
