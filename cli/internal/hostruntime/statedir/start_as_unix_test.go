//go:build linux || darwin

package statedir

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

const startAsHelper = "PB_TEST_START_AS_HELPER"

// TestStartAsHelper is not a test: it is the child of TestStartAsLeavesRootForGood, before and after it starts again.
func TestStartAsHelper(t *testing.T) {
	if os.Getenv(startAsHelper) == "" {
		t.Skip("the child of TestStartAsLeavesRootForGood")
	}
	if err := StartAsLoginUser(); err != nil {
		fmt.Println("failed:", err)
		os.Exit(1)
	}
	folder, _ := os.Getwd()
	fmt.Printf("now %d:%d regained=%t told=%q pid=%d in %s\n", os.Getuid(), os.Getegid(), syscall.Setuid(0) == nil, os.Getenv(startAsVariable), os.Getpid(), folder)
	os.Exit(0)
}

func TestStartAsLeavesRootForGood(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	account, err := user.Lookup("nobody")
	if err != nil {
		t.Skip(err)
	}
	if _, err := strconv.ParseUint(account.Uid, 10, 31); err != nil {
		account.Uid, account.Gid = "4242", "4242" // macOS: nobody is -2, which Go reads as 4294967294
	}
	// The account must be able to start the test binary, which go test builds in a folder of root's own.
	dir, err := os.MkdirTemp("/tmp", "pb-start-as-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "child")
	if err := os.WriteFile(binary, data, 0o755); err != nil || os.Chmod(dir, 0o755) != nil || os.Chmod(binary, 0o755) != nil {
		t.Fatal(err)
	}
	home, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	run := func(as string) (string, int, error) {
		command := exec.Command(binary, "-test.run=^TestStartAsHelper$")
		command.Dir = "/"
		command.Env = append(os.Environ(), startAsHelper+"=1", "HOME="+home, startAsVariable+"="+as)
		output, err := command.CombinedOutput()
		return string(output), command.ProcessState.Pid(), err
	}
	output, pid, err := run(account.Uid + ":" + account.Gid + ":nobody")
	want := fmt.Sprintf("now %s:%s regained=false told=\"\" pid=%d in %s\n", account.Uid, account.Gid, pid, home)
	if err != nil || !strings.Contains(output, want) {
		t.Fatalf("child: %v\n%s\nwant %s", err, output, want)
	}
	for _, bad := range []string{"0:0:root", "501:20:", "x:20:alice", "501"} {
		if output, _, err := run(bad); err == nil || strings.Contains(output, "now ") {
			t.Fatalf("%q was accepted: %s", bad, output)
		}
	}
}
