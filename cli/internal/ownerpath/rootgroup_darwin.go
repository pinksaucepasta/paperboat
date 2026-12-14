package ownerpath

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// RootOnlyGroup reports a group only root belongs to, so its write access on a root-owned directory is root's own.
// Only daemon (1) qualifies, for macOS's /private/var/run (root:daemon 0775), and only while its record lists root
// alone (EternalTerminal SecureFileUnix.cpp checks gr_mem the same way). No production folder needs wheel (0).
func RootOnlyGroup(gid uint32) bool { return gid == 1 && daemonRootOnly() }

// shortcut: read once per process, so a member added to daemon later is seen after a restart.
var daemonRootOnly = sync.OnceValue(func() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/dscl", ".", "-read", "/Groups/daemon", "GroupMembership").Output()
	return err == nil && rootOnlyMembership(string(out))
})

// rootOnlyMembership reports a dscl GroupMembership record that names root and nobody else.
func rootOnlyMembership(record string) bool {
	members, ok := strings.CutPrefix(strings.TrimSpace(record), "GroupMembership:")
	return ok && strings.Join(strings.Fields(members), " ") == "root"
}
