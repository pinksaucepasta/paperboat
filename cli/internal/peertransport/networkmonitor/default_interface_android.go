//go:build android

package networkmonitor

import (
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=selected-network-monitor
	"tailscale.com/net/netmon"
)

// SetDefaultInterface names the device's default network interface ("" when it has none) for the network monitor.
// Android denies apps its route table, so without it every change looks non-viable and nothing is rebound
// (netmon.go NewChangeDelta); the app says it before each LinkChanged, as tailscale-android does
// (~/ref/tailscale-android libtailscale/net.go:255-256).
func SetDefaultInterface(name string) {
	netmon.UpdateLastKnownDefaultRouteInterface(name)
}
