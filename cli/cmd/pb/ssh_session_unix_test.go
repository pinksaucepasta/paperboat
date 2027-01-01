//go:build !windows

package main

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const sshdHelper = "PB_TEST_SSHD_HELPER"

// TestSSHDHelper is not a test: under the name sshd it starts a shell and prints its process id, as a session does.
func TestSSHDHelper(t *testing.T) {
	if os.Getenv(sshdHelper) == "" {
		t.Skip("the child of TestSudoOverSSHIsKnown")
	}
	child := exec.Command("/bin/sh", "-c", "read line")
	input, err := child.StdinPipe()
	if err != nil || child.Start() != nil {
		os.Exit(1)
	}
	_, _ = os.Stdout.WriteString("pid " + strconv.Itoa(child.Process.Pid) + "\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
	_ = input.Close()
	_ = child.Wait()
	os.Exit(0)
}

// `sudo pb` over SSH has lost the SSH_* variables, but sshd is still above it.
func TestSudoOverSSHIsKnown(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sshd := filepath.Join(t.TempDir(), "sshd")
	if err := os.Link(self, sshd); err != nil {
		data, err := os.ReadFile(self) // the test binary is on another file system
		if err == nil {
			err = os.WriteFile(sshd, data, 0o700)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	command := exec.Command(sshd, "-test.run=^TestSSHDHelper$")
	command.Env = append(os.Environ(), sshdHelper+"=1")
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close(); _ = command.Wait() })
	pid := 0
	for lines := bufio.NewScanner(output); pid == 0 && lines.Scan(); {
		if text, ok := strings.CutPrefix(lines.Text(), "pid "); ok {
			pid, _ = strconv.Atoi(text)
		}
	}
	if pid == 0 {
		t.Fatal("the helper named no process")
	}
	if !sshdAbove(t.Context(), pid) {
		t.Fatal("a process below sshd was not known as an SSH session")
	}
	if sshdAbove(t.Context(), 1) {
		t.Fatal("the first process was taken for an SSH session")
	}
}
