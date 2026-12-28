//go:build darwin || linux

package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	goruntime "runtime"
	"slices"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// lanThroughRoot: on a Mac this process, the login user's, sees no neighbours and may be kept from its own network, so
// paperboatd (root) scans and opens the sockets. Without a root paperboatd (user mode) there is nobody to ask.
var lanThroughRoot = goruntime.GOOS == "darwin" && !usermode.Enabled()

// openLAN is adminapi.OpenLAN (a test seam).
var openLAN = adminapi.OpenLAN

// scanLAN runs one scan: on a Mac paperboatd's (root) does it, because macOS shows this process no neighbours.
func scanLAN(ctx context.Context, warm bool) ([]wire.Neighbor, error) {
	if !lanThroughRoot {
		return lanscan.Scan(ctx, warm)
	}
	found, err := scanThroughRoot(ctx, adminapi.LANScanArgs{Warm: warm})
	return found.Items, err
}

// sweepLAN checks ports of one device (lanscan.SweepPorts). On a Mac paperboatd's (root) does it, as its admin socket
// is not for a connection a port.
func sweepLAN(ctx context.Context, addr netip.Addr, ports []int, tempo *lanscan.Tempo) ([]int, error) {
	if !lanThroughRoot {
		return lanscan.SweepPorts(ctx, lanscan.SweepDial, addr, ports, tempo), nil
	}
	return sweepInParts(ports, tempo, func(part adminapi.LANSweep) (adminapi.LANScan, error) {
		part.Address = addr
		return scanThroughRoot(ctx, adminapi.LANScanArgs{Sweep: &part})
	})
}

// sweepInParts asks the root service ports in calls within its bounds (lanscan.SweepPart), at one tempo.
func sweepInParts(ports []int, tempo *lanscan.Tempo, call func(adminapi.LANSweep) (adminapi.LANScan, error)) ([]int, error) {
	var open []int
	for part := range slices.Chunk(ports, lanscan.SweepPart) {
		if !slices.Contains(part, tempo.Refused) {
			tempo.Refused = 0 // of an earlier part: this one finds its own
		}
		found, err := call(adminapi.LANSweep{Ports: part, Tempo: *tempo})
		if err != nil {
			return nil, err
		}
		if found.Tempo != nil {
			*tempo = *found.Tempo
		}
		open = append(open, found.Open...)
	}
	return open, nil
}

// macOf is the neighbour table's MAC for target, from paperboatd on a Mac for the same reason.
func macOf(ctx context.Context, target netip.Addr) (string, error) {
	if !lanThroughRoot {
		return lanscan.Lookup(ctx, target)
	}
	found, err := scanThroughRoot(ctx, adminapi.LANScanArgs{MACOf: target})
	return found.MAC, err
}

func scanThroughRoot(ctx context.Context, scan adminapi.LANScanArgs) (adminapi.LANScan, error) {
	var found adminapi.LANScan
	args, err := json.Marshal(scan)
	if err != nil {
		return found, err
	}
	response, err := adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpLANScan, Args: args})
	if err != nil {
		return found, fmt.Errorf("scan this Mac's network: %w", err)
	}
	if err := json.Unmarshal(response.Result, &found); err != nil {
		return found, fmt.Errorf("read the scan of this Mac's network: %w", err)
	}
	return found, nil
}

// dialLAN connects (TCP, or a connected UDP socket) to an address its caller admitted and checked. Only hosts of this machine's own networks need root: the
// rest, this machine itself included, is dialed here.
func dialLAN(ctx context.Context, network, address string) (net.Conn, error) {
	target, err := netip.ParseAddrPort(address)
	if err != nil || !lanThroughRoot {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	own, err := lanscan.InterfacePrefixes()
	if err != nil {
		return nil, err
	}
	if lanscan.Refused(target.Addr(), own) != "" || !lanscan.OnOwnNetwork(target.Addr(), own) {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	return dialThroughRoot(ctx, network, target)
}

func dialThroughRoot(ctx context.Context, network string, target netip.AddrPort) (net.Conn, error) {
	failed := func(err error) error {
		return &net.OpError{Op: "dial", Net: network, Addr: net.TCPAddrFromAddrPort(target), Err: err}
	}
	args := adminapi.LANOpenArgs{TCP: target}
	if network == "udp" {
		args = adminapi.LANOpenArgs{UDP: target}
	}
	file, err := openLAN(ctx, args)
	if err != nil {
		return nil, failed(err)
	}
	if network == "udp" {
		defer file.Close()
		conn, err := net.FileConn(file)
		if err != nil {
			return nil, failed(err)
		}
		return conn, nil
	}
	conn, err := lanscan.Connected(ctx, file)
	if err != nil {
		return nil, failed(err)
	}
	return conn, nil
}

// wakeLAN sends one Wake-on-LAN packet.
func wakeLAN(mac net.HardwareAddr, target netip.Addr) error {
	if !lanThroughRoot {
		return lanscan.Wake(mac, target)
	}
	file, err := openLAN(context.Background(), adminapi.LANOpenArgs{Wake: target})
	if err != nil {
		return err
	}
	defer file.Close()
	conn, err := net.FileConn(file)
	if err != nil {
		return err
	}
	return lanscan.SendWake(conn, mac)
}
