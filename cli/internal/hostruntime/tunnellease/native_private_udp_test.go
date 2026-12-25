package tunnellease

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// A UDP port asks for its own grant, never opens on a TCP one, and never on a connection that has no datagrams.
func TestOpenMachinePacketsNeedsAUDPGrantAndDatagrams(t *testing.T) {
	for _, protocol := range []string{"tcp", "udp"} {
		t.Run(protocol+" grant", func(t *testing.T) {
			dials := 0
			access, err := NewNativePrivateTCPAccess(NativePrivateTCPAccessConfig{
				Grants: nativePrivateGrantIssuerFunc(func(_ context.Context, r api.NativePrivateGrantRequest) (api.NativePrivateGrant, error) {
					if r.ResourceKind != "machine_service" || r.RouteID != "udp:5432" || r.Protocol != "udp" {
						t.Fatalf("wrong request: %+v", r)
					}
					g := machineGrant(time.Now().UTC())
					g.Target.RouteID, g.Target.Protocol, g.Target.TargetScheme = protocol+":5432", protocol, protocol
					return g, nil
				}),
				DialSession: func(context.Context, string, uint64) (NativePrivateSession, error) {
					t.Fatal("UDP was opened on the TCP association")
					return nil, nil
				},
				DialPackets: func(context.Context, string, uint64) (NativePrivateSession, error) {
					dials++
					return &nativePrivateTestSession{}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = access.OpenMachinePackets(t.Context(), "machine", 5432, func(netip.AddrPort, []byte) {})
			if err == nil || dials != map[string]int{"tcp": 0, "udp": 1}[protocol] || errors.Is(err, errNoPrivateDatagrams) != (protocol == "udp") {
				t.Fatalf("%d dials, %v", dials, err)
			}
		})
	}
}
