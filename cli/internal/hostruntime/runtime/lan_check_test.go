//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// Only a private address on this machine's own networks has all its ports asked, on every system.
func TestLANFullCheckStaysOnOwnNetworks(t *testing.T) {
	x := newWatchTest(t)
	x.interfaces = func() ([]netip.Prefix, error) { return []netip.Prefix{netip.MustParsePrefix("10.0.0.2/24")}, nil }
	x.sweep = func(context.Context, netip.Addr, []int, *lanscan.Tempo) ([]int, error) {
		t.Error("an address outside the bounds was asked")
		return nil, nil
	}
	for why, target := range map[string]string{"this machine": "10.0.0.2", "the broadcast address": "10.0.0.255",
		"a routed network": "192.168.77.5", "the metadata address": "fd00:ec2::254", "loopback": "127.0.0.1"} {
		_, err := x.checkPorts(t.Context(), wire.ProbeRequest{ServiceID: "svc", Target: target, Full: true, Urgent: true})
		if !errors.Is(err, lanscan.ErrRefusedTarget) {
			t.Errorf("%s: %v", why, err)
		}
	}
}
