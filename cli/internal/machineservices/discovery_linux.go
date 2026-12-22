//go:build linux

package machineservices

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtimeport"
)

func snapshot(ctx context.Context) ([]Service, error) {
	if services, err := listenersByDiag(ctx, uint64(os.Geteuid())); err == nil {
		return services, nil
	} else if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// A kernel or sandbox without sock_diag (gVisor, WSL1) still answers from /proc/net/tcp.
	return snapshotProc(ctx)
}

func snapshotProc(ctx context.Context) ([]Service, error) {
	remaining := int64(maximumSnapshotBytes)
	var services []Service
	for _, path := range []string{"/proc/net/tcp", "/proc/net/tcp6", "/proc/net/udp", "/proc/net/udp6"} {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		data, readErr := readBounded(file, remaining)
		closeErr := file.Close()
		if readErr != nil {
			return nil, readErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		remaining -= int64(len(data))
		services = append(services, parseProc(data, strings.HasSuffix(path, "6"), strings.Contains(path, "udp"), uint64(os.Geteuid()))...)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return services, nil
}

// paperboatRuntimeListener says whether a 127.0.0.1 listener of uid is that account's Paperboat runtime: it
// takes the first free port of its own window (runtimeport.Candidates of the uid). Linux does not show which
// process holds another user's socket, so the window is the identification; an explicit allow still publishes it.
func paperboatRuntimeListener(uid uint64, port uint16) bool {
	return runtimeport.IsCandidate(strconv.FormatUint(uid, 10), port)
}

// ephemeralFrom is the first port the kernel gives to a socket that asks for none.
func ephemeralFrom() int {
	data, _ := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	var low int
	if _, err := fmt.Sscan(string(data), &low); err != nil || low < 1024 {
		return 32768 // the kernel's default
	}
	return low
}

func parseProc(data []byte, ipv6, udp bool, ownerUID uint64) []Service {
	state := "0A" // TCP_LISTEN
	if udp {
		state = "07" // TCP_CLOSE: a UDP socket that is not connected
	}
	var services []Service
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 4096), 64<<10)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 8 || fields[3] != state {
			continue
		}
		uid, err := strconv.ParseUint(fields[7], 10, 32)
		if err != nil {
			continue
		}
		address, portText, ok := strings.Cut(fields[1], ":")
		if !ok {
			continue
		}
		portValue, err := strconv.ParseUint(portText, 16, 16)
		if err != nil || portValue == 0 || udp && !udpService(uint16(portValue)) {
			continue
		}
		loopback := ""
		if ipv6 {
			decoded, err := hex.DecodeString(address)
			if err != nil || len(decoded) != 16 {
				continue
			}
			switch {
			case bytes.Equal(decoded, make([]byte, 16)):
				loopback = "::1"
			case bytes.Equal(decoded, []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0}):
				loopback = "::1"
			}
		} else {
			switch {
			case address == "00000000":
				loopback = "127.0.0.1"
			case address == "0100007F":
				loopback = "127.0.0.1"
			}
		}
		other := uid != ownerUID
		if loopback != "" && !(!udp && other && !ipv6 && address == "0100007F" && paperboatRuntimeListener(uid, uint16(portValue))) {
			services = append(services, Service{Port: uint16(portValue), Loopback: loopback, OtherUser: other, UDP: udp})
		}
	}
	return services
}
