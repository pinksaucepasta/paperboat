package mobile

import (
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"

	"tailscale.com/net/netmon"
)

// Android refuses net.Interfaces to apps (netlink RTM_GETLINK is denied from API 30), so without help the peer
// transport sees no network interface and publishes no endpoint: a machine on the same Wi-Fi can never reach the
// phone. The app lists its interfaces through java.net.NetworkInterface instead, and the core hands them to netmon,
// as tailscale-android does (libtailscale/tailscale.go:43 RegisterInterfaceGetter, libtailscale/net.go:45
// getInterfaces, android/.../App.kt:390 getInterfacesAsJson). The parser follows libtailscale/ifaceparse/ifaceparse.go.

// interfacesPlatform is the open Core's platform; netmon's getter is process-wide, so it reads whichever is current.
var (
	interfacesPlatform atomic.Pointer[Platform]
	registerInterfaces sync.Once
)

func useInterfacesFrom(platform Platform) {
	interfacesPlatform.Store(&platform)
	registerInterfaces.Do(func() { netmon.RegisterInterfaceGetter(platformInterfaces) })
}

func platformInterfaces() ([]netmon.Interface, error) {
	platform := interfacesPlatform.Load()
	if platform == nil {
		return nil, errors.New("the app has not listed its network interfaces")
	}
	raw, err := (*platform).Interfaces()
	if err != nil {
		return nil, err
	}
	return parseInterfaces([]byte(raw))
}

type interfaceJSON struct {
	Name         string `json:"name"`
	Index        int    `json:"index"`
	MTU          int    `json:"mtu"`
	Up           bool   `json:"up"`
	Broadcast    bool   `json:"broadcast"`
	Loopback     bool   `json:"loopback"`
	PointToPoint bool   `json:"pointToPoint"`
	Multicast    bool   `json:"multicast"`
	Addrs        []struct {
		IP        string `json:"ip"`
		PrefixLen int    `json:"prefixLen"`
	} `json:"addrs"`
}

// parseInterfaces reads the app's interface list; an interface without a name or an address that does not parse is
// left out alone.
func parseInterfaces(raw []byte) ([]netmon.Interface, error) {
	var in []interfaceJSON
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, errors.New("the app's network interface list could not be read")
	}
	out := make([]netmon.Interface, 0, len(in))
	for _, it := range in {
		if it.Name == "" {
			continue
		}
		nif := netmon.Interface{Interface: &net.Interface{Name: it.Name, Index: it.Index, MTU: it.MTU}, AltAddrs: []net.Addr{}}
		for flag, set := range map[net.Flags]bool{net.FlagUp: it.Up, net.FlagBroadcast: it.Broadcast, net.FlagLoopback: it.Loopback,
			net.FlagPointToPoint: it.PointToPoint, net.FlagMulticast: it.Multicast} {
			if set {
				nif.Flags |= flag
			}
		}
		for _, a := range it.Addrs {
			addr, err := netip.ParseAddr(a.IP)
			if err != nil {
				continue
			}
			ip, bits := net.IP(slices.Clone(addr.AsSlice())), addr.BitLen()
			switch {
			case addr.Zone() != "": // a zoned address has no *net.IPNet form
				nif.AltAddrs = append(nif.AltAddrs, &net.IPAddr{IP: ip, Zone: addr.Zone()})
			case a.PrefixLen < 0 || a.PrefixLen > bits:
				nif.AltAddrs = append(nif.AltAddrs, &net.IPAddr{IP: ip})
			default:
				nif.AltAddrs = append(nif.AltAddrs, &net.IPNet{IP: ip, Mask: net.CIDRMask(a.PrefixLen, bits)})
			}
		}
		out = append(out, nif)
	}
	return out, nil
}
