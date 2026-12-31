//go:build !windows

package ownerpath

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

func TestCheckAncestorsRefusesAWritableOrLinkedAncestor(t *testing.T) {
	root := t.TempDir()
	private := filepath.Join(root, "a", "private")
	if err := os.MkdirAll(private, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckAncestors(private, os.Geteuid()); err != nil {
		t.Fatalf("a private tree was refused: %v", err)
	}
	if err := os.Chmod(filepath.Join(root, "a"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := CheckAncestors(private, os.Geteuid()); err == nil {
		t.Fatal("a world-writable ancestor was accepted")
	}
	if err := os.Chmod(filepath.Join(root, "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Join(root, "a"), link); err != nil {
		t.Fatal(err)
	}
	if err := CheckAncestors(filepath.Join(link, "private"), os.Geteuid()); err != nil {
		t.Fatalf("this user's own link to a private tree was refused: %v", err)
	}
	open := filepath.Join(root, "open")
	if err := os.Mkdir(open, 0o777); err != nil || os.Chmod(open, 0o777) != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(open, "private"), 0o700); err != nil {
		t.Fatal(err)
	}
	openLink := filepath.Join(root, "openlink")
	if err := os.Symlink(open, openLink); err != nil {
		t.Fatal(err)
	}
	if err := CheckAncestors(filepath.Join(openLink, "private", "leaf"), os.Geteuid()); err == nil {
		t.Fatal("a link into a world-writable directory was accepted")
	}
	if err := CheckAncestors("relative/dir", os.Geteuid()); err == nil {
		t.Fatal("a relative path was accepted")
	}
}

// Under umask 002 with user-private groups (the Ubuntu and Fedora default), the user's directories are group
// writable by a group only they belong to: accepted, as Debian's OpenSSH accepts them.
func TestCheckAncestorsAcceptsTheOwnersPrivateGroup(t *testing.T) {
	owner, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	if err != nil {
		t.Skip(err)
	}
	group, err := user.LookupGroupId(strconv.Itoa(os.Getegid()))
	if err != nil || group.Name != owner.Username || os.Geteuid() == 0 {
		t.Skip("this account has no user-private primary group")
	}
	parent := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(parent, 0o770); err != nil || os.Chmod(parent, 0o770) != nil {
		t.Fatal(err)
	}
	if err := CheckAncestors(filepath.Join(parent, "private"), os.Geteuid()); err != nil {
		t.Fatalf("a parent writable only by the owner's private group was refused: %v", err)
	}
}

// A group named after its owner is private only while nobody else is in it: `usermod -aG alice www-data` lets the web
// server write alice's group-writable directories.
func TestPrivateGroupHasNoOtherMember(t *testing.T) {
	const accounts = "root:x:0:0::/root:/bin/sh\nalice:x:1000:1000::/home/alice:/bin/sh\nbob:x:1001:1001::/home/bob:/bin/sh\n"
	for name, c := range map[string]struct {
		groups, accounts string
		want             bool
	}{
		"alone":                   {"alice:x:1000:\n", accounts, true},
		"herself and root listed": {"alice:x:1000:alice,root\n", accounts, true},
		"another member":          {"alice:x:1000:www-data\n", accounts, false},
		"another after her":       {"alice:x:1000:alice,bob\n", accounts, false},
		"second line of the gid":  {"alice:x:1000:\nshared:x:1000:bob\n", accounts, false},
		"primary group of bob":    {"alice:x:1000:\n", accounts + "carol:x:1002:1000::/:/bin/sh\n", false},
		"named otherwise":         {"staff:x:1000:\n", accounts, false},
		"not listed":              {"bob:x:1001:\n", accounts, false},
	} {
		if got := onlyOwnerInGroup(c.groups, c.accounts, "alice", 1000, 1000); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// CheckAncestors asks the member list.
func TestCheckAncestorsRefusesASharedPrivateGroup(t *testing.T) {
	owner, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	if err != nil || os.Geteuid() == 0 {
		t.Skip("needs an account that is not root")
	}
	parent := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(parent, 0o770); err != nil || os.Chmod(parent, 0o770) != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	before := groupFile
	defer func() { groupFile = before }()
	groupFile = filepath.Join(t.TempDir(), "group")
	line := fmt.Sprintf("%s:x:%d:somebody\n", owner.Username, info.Sys().(*syscall.Stat_t).Gid)
	if err := os.WriteFile(groupFile, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckAncestors(filepath.Join(parent, "private"), os.Geteuid()); !errors.Is(err, ErrChangeableByOthers) {
		t.Fatalf("a parent another member of the group can write: %v", err)
	}
}

// The run directory as the OS ships it must pass: macOS's /var/run is /private/var/run, root:daemon 0775, and the
// sessions child refused it, so a fresh Mac's pb pair never came online.
func TestCheckAncestorsAcceptsTheSystemRunDirectory(t *testing.T) {
	run := "/var/run"
	if _, err := os.Stat(run); err != nil {
		t.Skipf("no %s here: %v", run, err)
	}
	if err := CheckAncestors(filepath.Join(run, "paperboat"), os.Geteuid()); err != nil {
		t.Fatalf("%s refused: %v", run, err)
	}
}
