//go:build linux || darwin

package statedir

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strconv"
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
	groups, _ := exec.Command("id", "-G").Output() // the system's view, which on macOS resolves more than 16 groups
	fmt.Printf("uid=%d euid=%d gid=%d home=%s user=%s sudo=%s regained=%v\n", os.Getuid(), os.Geteuid(), os.Getgid(), os.Getenv("HOME"), os.Getenv("USER"), os.Getenv("SUDO_USER"), regained)
	fmt.Printf("groups=%s\n", sortedFields(string(groups)))
}

func sortedFields(value string) string {
	fields := strings.Fields(value)
	slices.Sort(fields)
	return strings.Join(fields, " ")
}

func runBecomeHelper(t *testing.T, record Install) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(localtestroot.EnvName, dir)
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
	return string(output)
}

// The login user keeps exactly the groups the system gives that account (id -G <user>), all of them.
func TestBecomeLoginUserTakesTheAccountGroups(t *testing.T) {
	name := os.Getenv("SUDO_USER")
	if os.Geteuid() != 0 || name == "" || name == "root" {
		t.Skip("needs root started by sudo from a login user")
	}
	account, err := user.Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := strconv.Atoi(account.Uid)
	gid, _ := strconv.Atoi(account.Gid)
	want, err := exec.Command("id", "-G", name).Output()
	if err != nil {
		t.Fatal(err)
	}
	output := runBecomeHelper(t, Install{LoginUser: name, UID: uid, GID: gid, Home: account.HomeDir})
	if line := "groups=" + sortedFields(string(want)) + "\n"; !strings.Contains(output, line) {
		t.Fatalf("helper said %s, want %q", output, line)
	}
}

// sudo pb X continues as the recorded login user, for good.
func TestBecomeLoginUserDropsRootForGood(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	output := runBecomeHelper(t, Install{LoginUser: "nobody", UID: 65534, GID: 65534, Home: "/nonexistent"})
	want := "uid=65534 euid=65534 gid=65534 home=/nonexistent user=nobody sudo= regained=false"
	if !strings.Contains(output, want) {
		t.Fatalf("helper said %s, want %q", output, want)
	}
}
