package ownerpath

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// RootOnlyGroup reports a group only root belongs to, so its write access on a root-owned directory is root's own.
// Only daemon (1) qualifies, for macOS's /private/var/run (root:daemon 0775), and only while root alone belongs to it
// (EternalTerminal SecureFileUnix.cpp checks gr_mem the same way). No production folder needs wheel (0).
func RootOnlyGroup(gid uint32) bool { return gid == 1 && daemonRootOnly() }

// shortcut: read once per process, so a member added to daemon later is seen after a restart.
var daemonRootOnly = sync.OnceValue(func() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dscl := func(args ...string) string {
		out, err := exec.CommandContext(ctx, "/usr/bin/dscl", append([]string{"."}, args...)...).Output()
		if err != nil {
			return ""
		}
		return string(out)
	}
	return daemonRootOnlyRecords(dscl("-read", "/Groups/daemon"), dscl("-read", "/Users/root", "GeneratedUID"),
		dscl("-list", "/Users", "PrimaryGroupID"))
})

// daemonRootOnlyRecords reports dscl output in which root alone belongs to daemon: its GroupMembership names only root,
// its GroupMembers hold only root's GeneratedUID, it nests no group, and no account but root and daemon has it as
// primary group.
func daemonRootOnlyRecords(group, rootUser, primaryGroups string) bool {
	daemon, rootUID := dsclRecord(group), dsclRecord(rootUser)["GeneratedUID"]
	if !slices.Equal(daemon["GroupMembership"], []string{"root"}) || len(daemon["NestedGroups"]) != 0 || len(rootUID) != 1 {
		return false
	}
	for _, member := range daemon["GroupMembers"] {
		if member != rootUID[0] {
			return false
		}
	}
	for _, line := range strings.Split(primaryGroups, "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && fields[1] == "1" && fields[0] != "root" && fields[0] != "daemon" {
			return false
		}
	}
	return strings.TrimSpace(primaryGroups) != ""
}

// dsclRecord reads `dscl -read` output: "Key: v1 v2" lines, or "Key:" followed by indented value lines.
func dsclRecord(out string) map[string][]string {
	record, key := map[string][]string{}, ""
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, " ") {
			record[key] = append(record[key], strings.Fields(line)...)
		} else if name, values, ok := strings.Cut(line, ":"); ok {
			key = name
			record[key] = append(record[key], strings.Fields(values)...)
		}
	}
	return record
}
