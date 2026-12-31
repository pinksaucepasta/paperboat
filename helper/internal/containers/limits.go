package containers

import (
	"strconv"
	"syscall"
)

// On a machine that also runs the server, tunnels and pages may not take the memory of the server and the database: each of them
// gets at most a quarter, and Go's collector works harder before that. The server gets its processor time first and is the last to
// go when memory runs out; the database has the same from its own unit.

const shareStep = 128 << 20

// totalMemory is this machine's memory in bytes; a variable for tests.
var totalMemory = func() uint64 {
	var info syscall.Sysinfo_t
	if syscall.Sysinfo(&info) != nil {
		return 0
	}
	return uint64(info.Totalram) * uint64(info.Unit)
}

// Memory is this machine's memory in bytes, 0 when it is not known.
func Memory() uint64 { return totalMemory() }

// besideServer are the docker flags of a part next to the server.
func besideServer() []string {
	quarter := totalMemory() / 4 / shareStep * shareStep
	if quarter == 0 {
		return nil // not known, or a machine too small to divide
	}
	return []string{"--memory", strconv.FormatUint(max(quarter, 512<<20), 10), "--env", "GOMEMLIMIT=" + strconv.FormatUint(max(quarter, 512<<20)/10*9, 10)}
}

// serverPriority: Docker's normal share is 1024.
var serverPriority = []string{"--cpu-shares", "4096", "--oom-score-adj", "-500"}
