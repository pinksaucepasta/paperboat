package hostruntimecmd

import (
	"io"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// A Mac account in more than 16 groups (an administrator has about 20) keeps them all: its child takes them itself.
func TestChildWithManyGroupsStartsAsRootAndLeavesIt(t *testing.T) {
	account := childAccount{Name: "alice", UID: 501, GID: 20, Home: "/Users/alice", Shell: "/bin/sh"}
	p := &unixPlatform{executable: "/bin/echo", root: true, stdout: io.Discard, stderr: io.Discard,
		account: func(statedir.Install) (childAccount, error) { return account, nil }}
	folders := map[bool]string{false: "/Users/alice", true: "/"} // root may not enter a home on a network drive
	for count, itself := range map[int]bool{16: false, 17: true} {
		account.Groups = make([]uint32, count)
		command, err := p.command(t.Context(), statedir.Install{}, nil, "daemon", "__host")
		if err != nil {
			t.Fatal(err)
		}
		told := slices.Contains(command.Env, "PAPERBOAT_START_AS=501:20:alice")
		if told != itself || (command.SysProcAttr.Credential == nil) != itself || command.Dir != folders[itself] {
			t.Fatalf("%d groups: told %t, credential %+v, starts in %s", count, told, command.SysProcAttr.Credential, command.Dir)
		}
	}
}
