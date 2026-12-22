//go:build darwin

package machineservices

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

// maximumNetstatBytes bounds what is read from netstat, which prints every TCP socket; only LISTEN lines are kept,
// within maximumSnapshotBytes.
const maximumNetstatBytes = 4 * maximumSnapshotBytes

// ephemeralFrom is macOS' net.inet.ip.portrange.first.
func ephemeralFrom() int { return 49152 }

// snapshot reads every user's listeners from `netstat -anv -p tcp`, which names each socket's process without
// privileges (lsof shows only the caller's own sockets), and their users from ps.
// The root machine guard answers first: macOS 27 can hide other users' sockets from this process. Without a guard
// that lists them, the daemon reads the socket table itself.
func snapshot(ctx context.Context) ([]Service, error) {
	guardCtx, cancelGuard := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancelGuard()
	services, guardErr := askGuard(guardCtx)
	// A guard that closes the connection mid-request is restarting or handing over: one new connection answers.
	if errors.Is(guardErr, io.EOF) || errors.Is(guardErr, net.ErrClosed) {
		services, guardErr = askGuard(guardCtx)
	}
	if guardErr == nil {
		guardFailing.Store(false)
		return services, nil
	}
	// The table read has its own deadline: a slow guard must not withdraw every port.
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	reportGuardFailure(ctx, guardErr)
	return tableSnapshot(runCtx, uint64(os.Geteuid()))
}

var guardFailing atomic.Bool

var askGuard = guardSnapshot // a variable for tests

// reportGuardFailure reports, once until the guard answers again, that a running guard failed to list: the table
// read that follows may silently hold only this user's sockets. No guard, or one too old to list, is not reported.
func reportGuardFailure(ctx context.Context, err error) {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, errNoGuard) || strings.Contains(err.Error(), "unknown machine guard operation") || !guardFailing.CompareAndSwap(false, true) {
		return
	}
	errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "runtime_observation", "reconciliation", "service_failed", errors.Join(ErrDiscoveryUnavailable, err))
}

var errNoGuard = errors.New("no machine guard")

func guardSnapshot(ctx context.Context) ([]Service, error) {
	client, err := machineguard.Connect(ctx, "")
	if err != nil {
		return nil, errors.Join(errNoGuard, err)
	}
	defer client.Close()
	listeners, err := client.TCPListeners(ctx)
	if err != nil {
		return nil, err
	}
	// An empty answer is not "no ports": the table read below decides.
	if len(listeners) == 0 {
		return nil, errSocketTableHidden
	}
	services := make([]Service, 0, len(listeners))
	for _, listener := range listeners {
		loopback := "127.0.0.1"
		if listener.IPv6 {
			loopback = "::1"
		}
		services = append(services, Service{Port: listener.Port, Loopback: loopback, OtherUser: listener.Other, UDP: listener.UDP})
	}
	return services, nil
}

// GuardLister is what the machine guard runs for "tcp_listeners": the socket table read as root, marked and
// filtered for the asking user.
func GuardLister() func(context.Context, uint32) ([]machineguard.TCPListener, error) {
	return func(ctx context.Context, uid uint32) ([]machineguard.TCPListener, error) {
		runCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		// The guard is root: its own-user fallback would answer with root's listeners, so an empty table is an error.
		services, err := readTable(runCtx, uint64(uid))
		if err != nil {
			return nil, err
		}
		listeners := make([]machineguard.TCPListener, 0, len(services))
		for _, service := range services {
			listeners = append(listeners, machineguard.TCPListener{Port: service.Port, IPv6: service.Loopback == "::1", Other: service.OtherUser, UDP: service.UDP})
		}
		return listeners, nil
	}
}

func tableSnapshot(ctx context.Context, uid uint64) ([]Service, error) {
	services, err := readTable(ctx, uid)
	if errors.Is(err, errSocketTableHidden) {
		return ownListeners(ctx, uid)
	}
	return services, err
}

// readTable lists the socket table as ownerUID sees it.
func readTable(runCtx context.Context, ownerUID uint64) ([]Service, error) {
	runCtx, cancel := context.WithCancel(runCtx)
	defer cancel()
	listening, err := netstatLines(runCtx, "tcp", " LISTEN ")
	if err != nil {
		return nil, err
	}
	if len(listening) == 0 {
		return nil, errSocketTableHidden
	}
	unconnected, err := netstatLines(runCtx, "udp", " *.* ")
	if err != nil {
		return nil, err
	}
	listening = append(listening, unconnected...)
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
	return parseNetstat(listening, parseProcesses(table.Bytes()), ownerUID), nil
}

// netstatLines returns the lines of netstat's table of one protocol that hold mark.
func netstatLines(runCtx context.Context, protocol, mark string) ([]byte, error) {
	runCtx, cancel := context.WithCancel(runCtx)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "/usr/sbin/netstat", "-anv", "-p", protocol)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.Join(ErrDiscoveryUnavailable, err)
	}
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(ErrDiscoveryUnavailable, err)
	}
	lines, readErr := keepLines(stdout, mark)
	if readErr != nil {
		cancel()
	}
	err = cmd.Wait()
	if errors.Is(readErr, ErrSnapshotTooLarge) {
		return nil, readErr
	}
	if readErr == nil && runCtx.Err() != nil {
		return nil, runCtx.Err()
	}
	if err = errors.Join(readErr, err); err != nil {
		return nil, errors.Join(ErrDiscoveryUnavailable, err)
	}
	return lines, nil
}

// -ww: without a terminal ps cuts the path at about 79 columns, which loses the "pb" of an installed runtime.
var psArguments = []string{"-axwwo", "pid=,uid=,comm="}

var errSocketTableHidden = errors.New("netstat listed no listening socket")

// ownListeners answers when netstat lists nothing: macOS 27 hides other processes' sockets from netstat under some
// parents, so an empty table never means "no ports". lsof still reads this user's processes (libproc); the failure
// is reported, since other users' listeners are missing from this answer.
func ownListeners(ctx context.Context, uid uint64) ([]Service, error) {
	errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "runtime_observation", "reconciliation", "service_failed", errors.Join(ErrDiscoveryUnavailable, errSocketTableHidden))
	var services []Service
	remaining := maximumSnapshotBytes
	for _, family := range []struct{ flag, loopback string }{{"-i4TCP", "127.0.0.1"}, {"-i6TCP", "::1"}} {
		output := boundedBuffer{limit: remaining}
		cmd := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "-a", "-u", strconv.FormatUint(uid, 10), family.flag, "-sTCP:LISTEN", "-Fn")
		cmd.Stdout = &output
		err := cmd.Run()
		if errors.Is(output.err, ErrSnapshotTooLarge) {
			return nil, output.err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// lsof exits 1 when it has nothing to list.
		var exit *exec.ExitError
		if err != nil && !(errors.As(err, &exit) && output.Len() == 0) {
			return nil, errors.Join(ErrDiscoveryUnavailable, err)
		}
		remaining -= output.Len()
		services = append(services, parseLsof(output.Bytes(), family.loopback)...)
	}
	if len(services) == 0 {
		return nil, errors.Join(ErrDiscoveryUnavailable, errSocketTableHidden)
	}
	return services, nil
}

// parseLsof reads the "n<host>:<port>" fields of `lsof -Fn`.
func parseLsof(data []byte, loopback string) []Service {
	var services []Service
	for _, line := range strings.Split(string(data), "\n") {
		separator := strings.LastIndex(line, ":")
		if separator < 1 || line[0] != 'n' {
			continue
		}
		host := line[1:separator]
		port, err := strconv.ParseUint(line[separator+1:], 10, 16)
		if err != nil || port == 0 {
			continue
		}
		if host == "*" || loopback == "127.0.0.1" && host == "127.0.0.1" || loopback == "::1" && host == "[::1]" {
			services = append(services, Service{Port: uint16(port), Loopback: loopback})
		}
	}
	return services
}

func keepLines(r io.Reader, mark string) ([]byte, error) {
	limited := &io.LimitedReader{R: r, N: maximumNetstatBytes + 1}
	scanner := bufio.NewScanner(limited)
	var kept bytes.Buffer
	for scanner.Scan() {
		if !bytes.Contains(scanner.Bytes(), []byte(mark)) {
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

// The columns after LISTEN (tcp) or the foreign address *.* (udp, which has no state): "rxbytes txbytes rhiwat shiwat process:pid ..." (the name may hold spaces), or on
// earlier releases "rhiwat shiwat pid epid ...".
var (
	netstatNamedPID = lazyre.New(`(?:LISTEN|\s\*\.\*)\s+\d+\s+\d+\s+\d+\s+\d+\s+\S.*?:(\d+)\s`)
	netstatPID      = lazyre.New(`(?:LISTEN|\s\*\.\*)\s+\d+\s+\d+\s+(\d+)\s+\d+\s`)
)

// parseNetstat lists the wildcard or loopback listeners in `netstat -anv -p tcp` and `-p udp` output (tcp46 listens on both
// families), except another user's Paperboat processes (the machine guard and other accounts' daemons).
func parseNetstat(data []byte, processes map[int]processInfo, ownerUID uint64) []Service {
	var services []Service
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		udp := len(fields) >= 6 && strings.HasPrefix(fields[0], "udp") && fields[4] == "*.*"
		if !udp && (len(fields) < 6 || !strings.HasPrefix(fields[0], "tcp") || fields[5] != "LISTEN") {
			continue
		}
		separator := strings.LastIndex(fields[3], ".")
		if separator < 0 {
			continue
		}
		host := fields[3][:separator]
		port, err := strconv.ParseUint(fields[3][separator+1:], 10, 16)
		if err != nil || port == 0 || udp && !udpService(uint16(port)) {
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
		if (other || udp) && (process.name == "pb" || process.name == "io.paperboat.machineguard") {
			continue
		}
		if !strings.HasSuffix(fields[0], "p6") && (host == "*" || host == "127.0.0.1") {
			services = append(services, Service{Port: uint16(port), Loopback: "127.0.0.1", OtherUser: other, UDP: udp})
		}
		if !strings.HasSuffix(fields[0], "p4") && (host == "*" || host == "::1") {
			services = append(services, Service{Port: uint16(port), Loopback: "::1", OtherUser: other, UDP: udp})
		}
	}
	return services
}

type boundedBuffer struct {
	buf   bytes.Buffer // not embedded: its ReadFrom (io.Copy, os/exec) would bypass Write's bound
	err   error
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.limit {
		b.err = ErrSnapshotTooLarge
		return 0, b.err
	}
	return b.buf.Write(p)
}

func (b *boundedBuffer) Bytes() []byte { return b.buf.Bytes() }
func (b *boundedBuffer) Len() int      { return b.buf.Len() }
