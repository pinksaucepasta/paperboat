//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
	services "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

func startSleeper(t *testing.T, attr *syscall.SysProcAttr) *exec.Cmd {
	t.Helper()
	command := exec.Command("sleep", "60")
	command.SysProcAttr = attr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	return command
}

// The host child and its worker share a process group; a command run for a person, another program and a stopped host do not.
func TestHostWorkerIsOnlyTheHostChildsOwnGroup(t *testing.T) {
	leader := startSleeper(t, &syscall.SysProcAttr{Setsid: true})
	other := startSleeper(t, &syscall.SysProcAttr{Setpgid: true})
	d := newPaperboatd(&unixPlatform{}, statedir.Install{LoginUser: "alice"}, io.Discard, io.Discard)
	if d.HostWorker(leader.Process.Pid) {
		t.Fatal("a process was taken for the worker while no host child runs")
	}
	d.host = &unixHost{command: leader}
	for name, tc := range map[string]struct {
		pid  int
		want bool
	}{
		"the host child": {leader.Process.Pid, true}, "a command in its own group": {other.Process.Pid, false},
		"this process": {os.Getpid(), false}, "unknown": {0, false},
	} {
		if got := d.HostWorker(tc.pid); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestLANScanRunsAsRootOnAMacOnlyAndOnceAtATime(t *testing.T) {
	previous := lanScan
	t.Cleanup(func() { lanScan = previous })
	root := newPaperboatd(&unixPlatform{root: true}, statedir.Install{LoginUser: "alice"}, io.Discard, io.Discard)
	lanScan = func(_ context.Context, warm bool) ([]services.Neighbor, error) {
		if _, err := root.LANScan(context.Background(), adminapi.LANScanArgs{}); err == nil || errors.Is(err, adminapi.ErrNotRoot) {
			t.Errorf("a second scan beside this one: %v", err)
		}
		return []services.Neighbor{{IP: "192.168.1.20"}}, nil
	}
	found, err := root.LANScan(context.Background(), adminapi.LANScanArgs{Warm: true})
	if runtime.GOOS == "darwin" && (err != nil || len(found.Items) != 1) || runtime.GOOS != "darwin" && !errors.Is(err, adminapi.ErrNotRoot) {
		t.Fatalf("as root: %+v, %v", found, err)
	}
	user := newPaperboatd(&unixPlatform{}, statedir.Install{LoginUser: "alice"}, io.Discard, io.Discard)
	if _, err := user.LANScan(context.Background(), adminapi.LANScanArgs{}); !errors.Is(err, adminapi.ErrNotRoot) {
		t.Fatalf("without root: %v", err)
	}
}

// The root service checks one part at a time, within its bounds, and never answers with a part that was cut off.
func TestRootSweepIsBoundedAndOneAtATime(t *testing.T) {
	prefixes, sweep := lanPrefixes, lanSweepPorts
	t.Cleanup(func() { lanPrefixes, lanSweepPorts = prefixes, sweep })
	lanPrefixes = func() ([]netip.Prefix, error) { return []netip.Prefix{netip.MustParsePrefix("192.168.1.5/24")}, nil }
	var running atomic.Int32
	asked, started := make(chan []int, 8), make(chan struct{}, 8)
	var hang atomic.Bool
	lanSweepPorts = func(ctx context.Context, _ func(context.Context, string, string) (net.Conn, error), _ netip.Addr, ports []int, _ *lanscan.Tempo) []int {
		if running.Add(1) != 1 {
			t.Error("two parts at once")
		}
		defer running.Add(-1)
		asked <- ports
		if hang.Load() {
			started <- struct{}{}
			<-ctx.Done()
		}
		return ports[:1]
	}
	good := adminapi.LANSweep{Address: netip.MustParseAddr("192.168.1.20"), Ports: []int{80, 80, 22}, Tempo: lanscan.Tempo{Max: lanscan.SweepAtOnce, PerSecond: lanscan.SweepRate, Refused: 22}}
	found, err := sweepOwnSubnet(t.Context(), good)
	if err != nil || !slices.Equal(<-asked, []int{80, 22}) || !slices.Equal(found.Open, []int{80}) {
		t.Fatalf("%+v %v", found, err)
	}
	many := make([]int, lanscan.SweepPart+1)
	for i := range many {
		many[i] = i + 1
	}
	for why, change := range map[string]func(*adminapi.LANSweep){
		"no pace":              func(s *adminapi.LANSweep) { s.Tempo.PerSecond = 0 },
		"too fast":             func(s *adminapi.LANSweep) { s.Tempo.PerSecond = lanscan.SweepRate + 1 },
		"too many at once":     func(s *adminapi.LANSweep) { s.Tempo.Max = lanscan.SweepAtOnce + 1 },
		"too many ports":       func(s *adminapi.LANSweep) { s.Ports, s.Tempo.Refused = many, 0 },
		"port 0":               func(s *adminapi.LANSweep) { s.Ports = []int{0, 22} },
		"a canary not asked":   func(s *adminapi.LANSweep) { s.Tempo.Refused = 443 },
		"a routed network":     func(s *adminapi.LANSweep) { s.Address = netip.MustParseAddr("10.9.9.9") },
		"this Mac":             func(s *adminapi.LANSweep) { s.Address = netip.MustParseAddr("192.168.1.5") },
		"the broadcast":        func(s *adminapi.LANSweep) { s.Address = netip.MustParseAddr("192.168.1.255") },
		"a public address":     func(s *adminapi.LANSweep) { s.Address = netip.MustParseAddr("93.184.216.34") },
		"the metadata address": func(s *adminapi.LANSweep) { s.Address = netip.MustParseAddr("fd00:ec2::254") },
	} {
		bad := good
		change(&bad)
		if _, err := sweepOwnSubnet(t.Context(), bad); !errors.Is(err, lanscan.ErrRefusedTarget) {
			t.Errorf("%s: %v", why, err)
		}
	}
	// A newer part ends the one before, which is an error; so is one whose caller's time ran out.
	hang.Store(true)
	first := make(chan error, 1)
	go func() {
		_, err := sweepOwnSubnet(context.Background(), good)
		first <- err
	}()
	<-started
	ctx, cancel := context.WithCancel(t.Context())
	second := make(chan error, 1)
	go func() {
		_, err := sweepOwnSubnet(ctx, good)
		second <- err
	}()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("the part before: %v", err)
	}
	<-started
	cancel()
	if err := <-second; !errors.Is(err, context.Canceled) {
		t.Fatalf("a part cut off: %v", err)
	}
}
