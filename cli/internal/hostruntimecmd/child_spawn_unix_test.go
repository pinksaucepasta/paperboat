//go:build linux || darwin

package hostruntimecmd

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A root paperboatd starts its children as an account with more than 16 groups (a macOS admin user has ~20):
// macOS's setgroups(2) refused that list with EINVAL and every child failed with "fork/exec ...: invalid argument".
func TestChildSpawnAsRootWithManyGroups(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: the spawn drops to another uid and sets its groups")
	}
	account := childAccount{Name: "spawn-test", UID: 4242, GID: 4242, Home: "/"}
	for group := uint32(4300); group < 4320; group++ {
		account.Groups = append(account.Groups, group)
	}
	command := exec.Command("/usr/bin/id", "-u")
	command.Dir = account.Home
	command.SysProcAttr = childSysProcAttr(account, true)
	output, err := command.Output()
	if err != nil {
		t.Fatalf("spawn as uid 4242 with %d groups: %v", len(account.Groups), err)
	}
	if got := strings.TrimSpace(string(output)); got != "4242" {
		t.Fatalf("child uid = %q, want 4242", got)
	}
}
