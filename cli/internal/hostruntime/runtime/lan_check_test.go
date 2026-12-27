//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// A full check reports every open port of a private device, keeps the first of too many, and gives up when the device
// stops answering. A name that leads to the internet is never swept.
func TestLANFullCheck(t *testing.T) {
	x := newWatchTest(t)
	x.interfaces = func() ([]netip.Prefix, error) { return []netip.Prefix{netip.MustParsePrefix("10.0.0.2/24")}, nil }
	x.neighbor = func(context.Context, netip.Addr) (string, error) { return "", nil }
	x.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	open := 2
	x.sweep = func(_ context.Context, _ netip.Addr, ports []int, _ *lanscan.Tempo) (out []int, _ error) {
		return ports[:min(open, len(ports))], nil
	}
	x.answers["10.0.0.5"] = true
	request := wire.ProbeRequest{ServiceID: "svc", Target: "10.0.0.5", Full: true, Urgent: true}
	x.used = make(chan wire.UsedPort, lanUsedAtOnce)
	got, err := x.checkPorts(t.Context(), request)
	known, others := lanscan.PortOrder()
	if err != nil || len(got) != 2*(1+(len(others)+lanOpenedChunk-1)/lanOpenedChunk) || got[0] != known[0] || !slices.IsSorted(got[2:]) {
		t.Fatalf("%d open, %v", len(got), err)
	}
	if len(x.used) != 2 {
		t.Fatalf("%d ports listed before the check ended", len(x.used))
	}
	x.answers["10.0.0.5"] = false
	if _, err = x.checkPorts(t.Context(), request); err == nil {
		t.Fatal("a device that went away was checked to the end")
	}
	request.Target = "nas.example.test"
	if _, err = x.checkPorts(t.Context(), request); !errors.Is(err, lanscan.ErrRefusedTarget) {
		t.Fatalf("a public address: %v", err)
	}
	x.sweep = func(context.Context, netip.Addr, []int, *lanscan.Tempo) ([]int, error) {
		t.Error("an address outside the bounds was asked")
		return nil, nil
	}
	for why, target := range map[string]string{"this machine": "10.0.0.2", "the broadcast address": "10.0.0.255",
		"a routed network": "192.168.77.5", "the metadata address": "fd00:ec2::254", "loopback": "127.0.0.1"} {
		request.Target = target
		if _, err = x.checkPorts(t.Context(), request); !errors.Is(err, lanscan.ErrRefusedTarget) {
			t.Errorf("%s: %v", why, err)
		}
	}
}
