package hostruntimecmd

import (
	"context"
	"errors"
	"os"
	"runtime"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
)

// lanScan and lanLookup are lanscan's (test seams).
var lanScan, lanLookup = lanscan.Scan, lanscan.Lookup

// LANScan is OpLANScan, on a Mac only: macOS 27 gives a program below ours an empty neighbour table without an error,
// and keeps the local network from it until the person allows it. A root launchd daemon is exempt from both (Apple
// TN3179); tailscaled and ZeroTier run as one too. Everywhere else the worker scans by itself.
func (d *paperboatd) LANScan(ctx context.Context, args adminapi.LANScanArgs) (adminapi.LANScan, error) {
	if runtime.GOOS != "darwin" || !d.platform.Root() {
		return adminapi.LANScan{}, adminapi.ErrNotRoot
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
