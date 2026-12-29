package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
)

// lanScan, lanLookup and lanSweep are lanscan's (test seams).
var lanScan, lanLookup, lanSweep = lanscan.Scan, lanscan.Lookup, sweepOwnSubnet

// lanPrefixes and lanSweepPorts are lanscan's (test seams).
var lanPrefixes, lanSweepPorts = lanscan.InterfacePrefixes, lanscan.SweepPorts

// lanSweeps lets one part of a port check run at a time. The newest ends the one before: its worker gave it up.
var lanSweeps struct {
	one    sync.Mutex // held while a part runs
	mu     sync.Mutex
	cancel context.CancelFunc // ends the newest
}

// sweepOwnSubnet is one part of a full port check: only a host on this Mac's own networks, within fixed bounds. A part
// that was cut off is an error, never a result.
func sweepOwnSubnet(ctx context.Context, sweep adminapi.LANSweep) (adminapi.LANScan, error) {
	own, err := lanPrefixes()
	if err != nil {
		return adminapi.LANScan{}, err
	}
	if !lanscan.Sweepable(sweep.Address, own) {
		return adminapi.LANScan{}, fmt.Errorf("%w: %s is not a host of this Mac's own networks", lanscan.ErrRefusedTarget, sweep.Address)
	}
	ports, asked := []int{}, map[int]bool{}
	for _, port := range sweep.Ports {
		if !asked[port] {
			ports, asked[port] = append(ports, port), true
		}
	}
	tempo := sweep.Tempo
	out := func(port int) bool { return port < 1 || port > 65535 }
	late := func(d time.Duration) bool { return d < 0 || d > time.Second }
	if len(ports) > lanscan.SweepPart || slices.ContainsFunc(ports, out) || tempo.Max < 1 || tempo.Max > lanscan.SweepAtOnce ||
		tempo.PerSecond < 1 || tempo.PerSecond > lanscan.SweepRate || tempo.InFlight < 0 ||
		late(tempo.Mean) || late(tempo.Spread) || late(tempo.Fastest) || tempo.Refused != 0 && !asked[tempo.Refused] {
		return adminapi.LANScan{}, fmt.Errorf("%w: a port check outside its bounds", lanscan.ErrRefusedTarget)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lanSweeps.mu.Lock()
	if lanSweeps.cancel != nil {
		lanSweeps.cancel()
	}
	lanSweeps.cancel = cancel
	lanSweeps.mu.Unlock()
	lanSweeps.one.Lock()
	defer lanSweeps.one.Unlock()
	open := []int{}
	if ctx.Err() == nil {
		open = lanSweepPorts(ctx, lanscan.SweepDial, sweep.Address, ports, &tempo)
	}
	if err := ctx.Err(); err != nil {
		return adminapi.LANScan{}, fmt.Errorf("the port check was cut off: %w", err)
	}
	return adminapi.LANScan{Open: open, Tempo: &tempo}, nil
}

// LANScan is OpLANScan, on a Mac only: macOS 27 gives a program below ours an empty neighbour table without an error,
// and keeps the local network from it until the person allows it. A root launchd daemon is exempt from both (Apple
// TN3179); tailscaled and ZeroTier run as one too. Everywhere else the worker scans by itself.
func (d *paperboatd) LANScan(ctx context.Context, args adminapi.LANScanArgs) (adminapi.LANScan, error) {
	if runtime.GOOS != "darwin" || !d.platform.Root() {
		return adminapi.LANScan{}, adminapi.ErrNotRoot
	}
	if args.Sweep != nil {
		return lanSweep(ctx, *args.Sweep)
	}
	if args.MACOf.IsValid() {
		mac, err := lanLookup(ctx, args.MACOf)
		return adminapi.LANScan{MAC: mac}, err
	}
	if !d.scanning.TryLock() {
		return adminapi.LANScan{}, errors.New("a scan of this network is already running")
	}
	defer d.scanning.Unlock()
	items, err := lanScan(ctx, args.Warm)
	return adminapi.LANScan{Items: items}, err
}

// lanOpenTCP, lanOpenUDP and lanOpenWake are lanscan's (test seams).
var lanOpenTCP, lanOpenUDP, lanOpenWake = lanscan.OpenTCP, lanscan.OpenUDP, lanscan.OpenWake

// LANOpen is OpLANOpen, on a Mac only, for the same reason as LANScan. Who may reach the host was decided by the server and
// the worker's dialer before this; paperboatd repeats the address checks, opens the socket and never sees the traffic.
func (d *paperboatd) LANOpen(args adminapi.LANOpenArgs) (*os.File, error) {
	if runtime.GOOS != "darwin" || !d.platform.Root() {
		return nil, adminapi.ErrNotRoot
	}
	if args.Wake.IsValid() {
		return lanOpenWake(args.Wake)
	}
	if args.UDP.IsValid() {
		return lanOpenUDP(args.UDP)
	}
	return lanOpenTCP(args.TCP)
}

// HostWorker: the host child leads its own process group and its worker stays in it; a command or shell it starts for
// a person gets a group of its own (execprocess).
func (d *paperboatd) HostWorker(pid int) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	host, ok := d.host.(interface{ Leads(pid int) bool })
	return ok && pid > 0 && host.Leads(pid)
}
