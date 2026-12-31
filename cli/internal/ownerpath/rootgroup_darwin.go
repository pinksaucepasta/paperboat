package ownerpath

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// RootOnlyGroup reports a group only root belongs to, so its write access on a root-owned directory is root's own.
// Only daemon (1) qualifies, for macOS's /private/var/run (root:daemon 0775), and only while root alone belongs to it
// (EternalTerminal SecureFileUnix.cpp checks gr_mem the same way). No production folder needs wheel (0).
func RootOnlyGroup(gid uint32) bool { return gid == 1 && daemonRootOnly() }

// daemonRootOnly asks again after a minute: a member may be added to daemon while a service runs.
var daemonRootOnly = forAMinute(time.Now, readDaemonRootOnly)

// forAMinute keeps read's answer that long. A read that failed is no answer: the one before it stays (without one, no) and
// the next call reads again.
func forAMinute(now func() time.Time, read func() (bool, error)) func() bool {
	var mu sync.Mutex
	var asked time.Time
	var answer bool
	return func() bool {
		mu.Lock()
		defer mu.Unlock()
		if at := now(); asked.IsZero() || at.Sub(asked) >= time.Minute {
			if fresh, err := read(); err == nil {
				answer, asked = fresh, at
			}
		}
		return answer
	}
}

func readDaemonRootOnly() (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var failed error
	dscl := func(args ...string) string {
		out, err := exec.CommandContext(ctx, "/usr/bin/dscl", append([]string{"."}, args...)...).Output()
		failed = errors.Join(failed, err)
		return string(out)
	}
	rootOnly := daemonRootOnlyRecords(dscl("-read", "/Groups/daemon"), dscl("-read", "/Users/root", "GeneratedUID"),
		dscl("-list", "/Users", "PrimaryGroupID"))
	return rootOnly, failed
}

// daemonRootOnlyRecords reports dscl output in which root alone belongs to daemon: its GroupMembership names only root,
// its GroupMembers hold only root's GeneratedUID, it nests no group, and no account but root and daemon has it as
// primary group.
func daemonRootOnlyRecords(group, rootUser, primaryGroups string) bool {
	daemon, rootUID := dsclRecord(group), dsclRecord(rootUser)["GeneratedUID"]
	if !slices.Equal(daemon["PrimaryGroupID"], []string{"1"}) || !slices.Equal(daemon["GroupMembership"], []string{"root"}) ||
		len(daemon["NestedGroups"]) != 0 || len(rootUID) != 1 {
		return false
	}
	for _, member := range daemon["GroupMembers"] {
		if member != rootUID[0] {
			return false
		}
	}
	listed := false
	for _, line := range strings.Split(primaryGroups, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		// A line that is not "name gid" (a spaced name, several values) fails closed: it could hide gid 1.
		if gid, err := strconv.Atoi(fields[len(fields)-1]); len(fields) != 2 || err != nil ||
			gid == 1 && fields[0] != "root" && fields[0] != "daemon" {
			return false
		}
		listed = listed || fields[0] == "daemon"
	}
	return listed
}

// dsclRecord reads `dscl -read` output: "Key: v1 v2" lines, or "Key:" followed by indented value lines.
func dsclRecord(out string) map[string][]string {
	record, key := map[string][]string{}, ""
	for _, line := range strings.Split(out, "\n") {
		name, values, ok := strings.Cut(line, ": ")
		if !ok {
			name, ok = strings.CutSuffix(line, ":")
		}
		switch {
		case strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t"):
			record[key] = append(record[key], strings.Fields(line)...)
		case ok && name != "" && !strings.ContainsAny(name, " \t<"):
			key = name
			record[key] = append(record[key], strings.Fields(values)...)
		default:
			key = "" // an unindented line that is not a key ends the value it followed
		}
	}
	return record
}
