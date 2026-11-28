package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineservices"
)

// A full announcement drops other users' ports first, never the daemon user's own or 80 and 443, and the daemon
// user's listener wins a port another user holds on the other address family.
func TestMachineServicesTruncationKeepsOwnAndWebPorts(t *testing.T) {
	observed := []machineservices.Service{{Port: 80, Loopback: "127.0.0.1", OtherUser: true}, {Port: 443, Loopback: "127.0.0.1", OtherUser: true}}
	for port := 2000; port < 2100; port++ {
		observed = append(observed, machineservices.Service{Port: uint16(port), Loopback: "127.0.0.1", OtherUser: true})
	}
	observed = append(observed, machineservices.Service{Port: 2000, Loopback: "::1"}, machineservices.Service{Port: 9000, Loopback: "127.0.0.1"})
	sender := &runtimeObservationSender{installationGeneration: 1, lazyBootID: "boot-012345678901", lazyStartedAt: time.Now(), machineServicesPolicy: api.MachineServicesPolicy{Generation: 1, AutomaticDiscoveryEnabled: true},
		machineServicesDiscover: func(context.Context) ([]machineservices.Service, error) { return observed, nil }}
	got := sender.machineServicesObservation(context.Background())
	if got == nil || len(got.Services) != 64 {
		t.Fatalf("snapshot=%#v", got)
	}
	families := map[int]string{}
	for _, port := range got.Services {
		families[port.Port] = port.AddressFamily
	}
	if families[80] == "" || families[443] == "" || families[9000] == "" || families[2000] != "ipv6" {
		t.Fatalf("services=%#v", got.Services)
	}
}
