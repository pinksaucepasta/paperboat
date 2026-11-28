//go:build darwin

package machineservices

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// maximumNetstatBytes bounds what is read from netstat, which prints every TCP socket; only LISTEN lines are kept,
// within maximumSnapshotBytes.
const maximumNetstatBytes = 4 * maximumSnapshotBytes

// snapshot reads every user's listeners from `netstat -anv -p tcp`, which names each socket's process without
// privileges (lsof shows only the caller's own sockets), and their users from ps.
func snapshot(ctx context.Context) ([]Service, error) {
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "/usr/sbin/netstat", "-anv", "-p", "tcp")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.Join(ErrDiscoveryUnavailable, err)
	}
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(ErrDiscoveryUnavailable, err)
	}
	listening, readErr := listenLines(stdout)
	if readErr != nil {
		cancel()
	}
	err = cmd.Wait()
	if errors.Is(readErr, ErrSnapshotTooLarge) {
		return nil, readErr
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err = errors.Join(readErr, err); err != nil {
		return nil, errors.Join(ErrDiscoveryUnavailable, err)
	}
	table := boundedBuffer{limit: maximumSnapshotBytes}
	ps := exec.CommandContext(runCtx, "/bin/ps", psArguments...)
	ps.Stdout = &table
	if err := ps.Run(); errors.Is(table.err, ErrSnapshotTooLarge) {
		return nil, table.err
	} else if runCtx.Err() != nil {
		return nil, runCtx.Err()
	} else if err != nil {
		// Without the process list another user's Paperboat listeners cannot be told apart: list nothing.
		return nil, errors.Join(ErrDiscoveryUnavailable, err)
	}
	return parseNetstat(listening, parseProcesses(table.Bytes()), uint64(os.Geteuid())), nil
}

// -ww: without a terminal ps cuts the path at about 79 columns, which loses the "pb" of an installed runtime.
var psArguments = []string{"-axwwo", "pid=,uid=,comm="}

func listenLines(r io.Reader) ([]byte, error) {
	limited := &io.LimitedReader{R: r, N: maximumNetstatBytes + 1}
	scanner := bufio.NewScanner(limited)
	var kept bytes.Buffer
	for scanner.Scan() {
		if !bytes.Contains(scanner.Bytes(), []byte(" LISTEN ")) {
			continue
		}
		if kept.Len()+len(scanner.Bytes()) >= maximumSnapshotBytes {
			return nil, ErrSnapshotTooLarge
		}
		kept.Write(scanner.Bytes())
		kept.WriteByte('\n')
	}
	if limited.N == 0 {
		return nil, ErrSnapshotTooLarge
	}
	return kept.Bytes(), scanner.Err()
}

type processInfo struct {
	uid  uint64
	name string
}

func parseProcesses(data []byte) map[int]processInfo {
	processes := make(map[int]processInfo)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, pidErr := strconv.Atoi(fields[0])
		uid, uidErr := strconv.ParseUint(fields[1], 10, 32)
		if pidErr != nil || uidErr != nil {
			continue
		}
		processes[pid] = processInfo{uid: uid, name: path.Base(strings.Join(fields[2:], " "))}
	}
	return processes
}

// The columns after LISTEN: "rxbytes txbytes rhiwat shiwat process:pid ..." (the name may hold spaces), or on
// earlier releases "rhiwat shiwat pid epid ...".
var (
	netstatNamedPID = regexp.MustCompile(`LISTEN\s+\d+\s+\d+\s+\d+\s+\d+\s+\S.*?:(\d+)\s`)
	netstatPID      = regexp.MustCompile(`LISTEN\s+\d+\s+\d+\s+(\d+)\s+\d+\s`)
)

// parseNetstat lists the wildcard or loopback listeners in `netstat -anv -p tcp` output (tcp46 listens on both
// families), except another user's Paperboat processes (the machine guard and other accounts' daemons).
func parseNetstat(data []byte, processes map[int]processInfo, ownerUID uint64) []Service {
	var services []Service
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || !strings.HasPrefix(fields[0], "tcp") || fields[5] != "LISTEN" {
			continue
		}
		separator := strings.LastIndex(fields[3], ".")
		if separator < 0 {
			continue
		}
		host := fields[3][:separator]
		port, err := strconv.ParseUint(fields[3][separator+1:], 10, 16)
		if err != nil || port == 0 {
			continue
		}
		pid := 0
		match := netstatNamedPID.FindStringSubmatch(line)
		if match == nil {
			match = netstatPID.FindStringSubmatch(line)
		}
		if match != nil {
			pid, _ = strconv.Atoi(match[1])
		}
		process, known := processes[pid]
		other := !known || process.uid != ownerUID
		// The machine guard is installed under its launchd label (machineguard/install_darwin.go), not as "pb".
		if other && (process.name == "pb" || process.name == "io.paperboat.machineguard") {
			continue
		}
		if fields[0] != "tcp6" && (host == "*" || host == "127.0.0.1") {
			services = append(services, Service{Port: uint16(port), Loopback: "127.0.0.1", OtherUser: other})
		}
		if fields[0] != "tcp4" && (host == "*" || host == "::1") {
			services = append(services, Service{Port: uint16(port), Loopback: "::1", OtherUser: other})
		}
	}
	return services
}

type boundedBuffer struct {
	bytes.Buffer
	err   error
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.limit {
		b.err = ErrSnapshotTooLarge
		return 0, b.err
	}
	return b.Buffer.Write(p)
}
