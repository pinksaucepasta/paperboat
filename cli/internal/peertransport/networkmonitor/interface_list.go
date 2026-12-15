package networkmonitor

import (
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=android-interface-getter
	"tailscale.com/net/netmon"
)

// Android refuses net.Interfaces to apps (netlink RTM_GETLINK is denied from API 30), so without help netmon sees no
// network interface and the peer transport publishes no endpoint. An app lists its interfaces itself
// (java.net.NetworkInterface) and hands them over here, as tailscale-android does (libtailscale/tailscale.go:43
// RegisterInterfaceGetter, libtailscale/net.go:45 getInterfaces, android/.../App.kt:390 getInterfacesAsJson). The
// parser follows libtailscale/ifaceparse/ifaceparse.go.

// maxInterfaceList bounds the app's list; a phone has a few dozen interfaces at most.
const maxInterfaceList = 1 << 20

// InterfaceJSON is one entry of the list an app hands to UseInterfaceList.
type InterfaceJSON struct {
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

// UseInterfaceList makes netmon read the process's network interfaces from list (a JSON array of InterfaceJSON)
// instead of the OS. It is process-wide; call it once.
func UseInterfaceList(list func() (string, error)) {
	netmon.RegisterInterfaceGetter(func() ([]netmon.Interface, error) {
		raw, err := list()
		if err != nil {
			return nil, err
		}
		return parseInterfaceList([]byte(raw))
	})
}

// parseInterfaceList reads an app's interface list; an interface without a name or an address that does not parse
// is left out alone.
func parseInterfaceList(raw []byte) ([]netmon.Interface, error) {
	var in []InterfaceJSON
	if len(raw) > maxInterfaceList || json.Unmarshal(raw, &in) != nil {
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
