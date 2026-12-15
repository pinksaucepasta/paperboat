package tunnel

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
)

// PathTo is the one name of the carrier in use, shown by pb status and the app: a regional relay reached over its
// HTTPS 443 WebSocket is "wss", over UDP "relay", like a peer relay.
func TestNativeTransportPathToNamesTheCarrier(t *testing.T) {
	paths := map[string]string{"m_direct": "direct", "m_peer": "peer_relay", "m_regional": "regional_relay"}
	for _, tc := range []struct {
		machine, transport, want string
	}{
		{"m_direct", "derp_wss", "direct"},
		{"m_peer", "derp_wss", "relay"},
		{"m_regional", "derp_quic", "relay"},
		{"m_regional", "derp_wss", "wss"},
		{"m_idle", "derp_quic", ""},
	} {
		native := NativeTransport{Paths: paths, Relay: tailnet.RegionalStatus{LocalTransport: tc.transport}}
		if got := native.PathTo(tc.machine); got != tc.want {
			t.Errorf("PathTo(%s) over %s = %q, want %q", tc.machine, tc.transport, got, tc.want)
		}
	}
}

// FailedStep names the last path a failed connection tried: only direct with no usable relay, else the relay's carrier.
func TestNativeTransportFailedStepNamesTheLastPath(t *testing.T) {
	for _, tc := range []struct {
		relay tailnet.RegionalStatus
		want  string
	}{
		{tailnet.RegionalStatus{}, "direct"},
		{tailnet.RegionalStatus{Reason: "all_relays_unreachable", LocalTransport: "derp_wss"}, "direct"},
		{tailnet.RegionalStatus{NodeID: "relay_a", LocalTransport: "derp_quic"}, "relay"},
		{tailnet.RegionalStatus{NodeID: "relay_a", LocalTransport: "derp_wss"}, "wss"},
	} {
		if got := (NativeTransport{Relay: tc.relay}).FailedStep(); got != tc.want {
			t.Errorf("FailedStep with relay %+v = %q, want %q", tc.relay, got, tc.want)
		}
	}
}
