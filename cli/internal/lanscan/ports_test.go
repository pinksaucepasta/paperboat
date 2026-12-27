package lanscan

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"sync"
	"testing"
)

func TestAllPortsAreEveryPortOnceWebAndKnownFirst(t *testing.T) {
	all := AllPorts()
	if len(all) != 65535 || all[0] != 22 || all[1] != 80 {
		t.Fatalf("%d ports, starting %v", len(all), all[:3])
	}
	sorted := slices.Clone(all)
	slices.Sort(sorted)
	if len(slices.Compact(sorted)) != 65535 || sorted[0] != 1 {
		t.Fatal("a port is missing or twice")
	}
}

func TestSweepPortsFindsTheOpenOnesWithinItsBounds(t *testing.T) {
	var mu sync.Mutex
	running, most := 0, 0
	dial := func(_ context.Context, _, address string) (net.Conn, error) {
		mu.Lock()
		running++
		most = max(most, running)
		mu.Unlock()
		defer func() { mu.Lock(); running--; mu.Unlock() }()
		if port := netip.MustParseAddrPort(address).Port(); port != 7 && port != 300 {
			return nil, net.ErrClosed
		}
		client, peer := net.Pipe()
		_ = peer.Close()
		return client, nil
	}
	ports := []int{300}
	for port := 1; port < 100; port++ {
		ports = append(ports, port)
	}
	got := SweepPorts(t.Context(), dial, netip.MustParseAddr("192.168.1.20"), ports, 4, 5000)
	if !slices.Equal(got, []int{300, 7}) || most > 4 {
		t.Fatalf("open %v with %d at once", got, most)
	}
}
