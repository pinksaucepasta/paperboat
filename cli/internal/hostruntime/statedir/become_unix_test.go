//go:build linux || darwin

package statedir

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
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
	fmt.Printf("leaked=%s%s\n", os.Getenv("PAPERBOAT_CONFIG"), os.Getenv("SSH_AUTH_SOCK"))
	fmt.Printf("groups=%s\n", sortedFields(string(groups)))
	var unreadable []string // files only one group may read: the kernel's own membership check
	for _, path := range strings.Fields(os.Getenv("PB_STATEDIR_GROUP_FILES")) {
		if _, err := os.ReadFile(path); err != nil {
			unreadable = append(unreadable, filepath.Base(path))
		}
	}
	fmt.Printf("unreadable=%s\n", strings.Join(unreadable, " "))
}

func sortedFields(value string) string {
	fields := strings.Fields(value)
	slices.Sort(fields)
	return strings.Join(fields, " ")
}

func runBecomeHelper(t *testing.T, record Install, env ...string) string {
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
	command.Env = append(os.Environ(), "PB_STATEDIR_BECOME_HELPER=1", "SUDO_USER=someone", "PAPERBOAT_CONFIG=/root/x.json", "SSH_AUTH_SOCK=/root/agent", localtestroot.EnvName+"="+dir)
	command.Env = append(command.Env, env...)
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
	files := t.TempDir()
	for _, dir := range []string{filepath.Dir(files), files} { // t.TempDir's parent is 0700 too
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var paths []string
	for _, group := range strings.Fields(string(want)) {
		path := filepath.Join(files, group)
		id, _ := strconv.Atoi(group)
		if err := os.WriteFile(path, nil, 0o040); err != nil || os.Chown(path, 0, id) != nil || os.Chmod(path, 0o040) != nil {
			t.Fatalf("group file %s: %v", path, err)
		}
		paths = append(paths, path)
	}
	output := runBecomeHelper(t, Install{LoginUser: name, UID: uid, GID: gid, Home: account.HomeDir}, "PB_STATEDIR_GROUP_FILES="+strings.Join(paths, " "))
	for _, line := range []string{"groups=" + sortedFields(string(want)) + "\n", "unreadable=\n"} {
		if !strings.Contains(output, line) {
			t.Fatalf("helper said %s, want %q", output, line)
		}
	}
}

// sudo pb X continues as the recorded login user, for good.
func TestBecomeLoginUserDropsRootForGood(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	output := runBecomeHelper(t, Install{LoginUser: "nobody", UID: 65534, GID: 65534, Home: "/nonexistent"})
	for _, want := range []string{"uid=65534 euid=65534 gid=65534 home=/nonexistent user=nobody sudo= regained=false\n", "leaked=\n"} {
		if !strings.Contains(output, want) {
			t.Fatalf("helper said %s, want %q", output, want)
		}
	}
}

// The credential list puts the primary gid first, once, keeps the order and never passes the OS limit.
func TestCredentialGroups(t *testing.T) {
	if got := CredentialGroups(20, []uint32{12, 20, 61}); !slices.Equal(got, []uint32{20, 12, 61}) {
		t.Fatalf("CredentialGroups = %v, want [20 12 61]", got)
	}
	many := make([]uint32, 0, 40)
	for group := uint32(100); group < 140; group++ {
		many = append(many, group)
	}
	got := CredentialGroups(20, many)
	if want := min(len(many)+1, maxCredentialGroups); len(got) != want || got[0] != 20 || got[1] != 100 {
		t.Fatalf("CredentialGroups of 40 groups = %v, want %d starting 20, 100", got, want)
	}
}
