//go:build linux || darwin

package statedir

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// The helper process: become the login user, then report who it is and whether root can be regained.
func TestBecomeLoginUserHelper(t *testing.T) {
	if os.Getenv("PB_STATEDIR_BECOME_HELPER") != "1" {
		t.Skip("helper process")
	}
	if err := BecomeLoginUser(); err != nil {
		fmt.Printf("error=%v\n", err)
		return
	}
	regained := syscall.Setuid(0) == nil
	fmt.Printf("uid=%d euid=%d gid=%d home=%s user=%s sudo=%s regained=%v\n", os.Getuid(), os.Geteuid(), os.Getgid(), os.Getenv("HOME"), os.Getenv("USER"), os.Getenv("SUDO_USER"), regained)
}

// sudo pb X continues as the recorded login user, for good.
func TestBecomeLoginUserDropsRootForGood(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(localtestroot.EnvName, dir)
	record := Install{LoginUser: "nobody", UID: 65534, GID: 65534, Home: "/nonexistent"}
	if err := Ensure(record); err != nil {
		t.Fatal(err)
	}
	if err := WriteInstall(record); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(os.Args[0], "-test.run=^TestBecomeLoginUserHelper$", "-test.v")
	command.Env = append(os.Environ(), "PB_STATEDIR_BECOME_HELPER=1", "SUDO_USER=someone", localtestroot.EnvName+"="+dir)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	want := "uid=65534 euid=65534 gid=65534 home=/nonexistent user=nobody sudo= regained=false"
	if !strings.Contains(string(output), want) {
		t.Fatalf("helper said %s, want %q", output, want)
	}
}
