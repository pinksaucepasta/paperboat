package main

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/machineservices"
)

func TestTunnelServiceNamesOnePortOfAnAppOrDevice(t *testing.T) {
	scheme, name, port, err := parseTunnelService("tcp://nas.homelab:22")
	if err != nil || scheme != "tcp" || name != "nas.homelab" || port != 22 {
		t.Fatalf("got %q %q %d %v", scheme, name, port, err)
	}
	for _, wrong := range []string{"", ":22", "nas:0", "nas:x", "unix://nas", "https://"} {
		if _, _, _, err := parseTunnelService(wrong); err == nil {
			t.Errorf("%q was accepted", wrong)
		}
	}
	app := api.Service{MachineID: "m", Name: "jellyfin", Kind: machineservices.KindHostPort, Port: 8096}
	device := api.Service{MachineID: "m", Name: "nas", Kind: machineservices.KindHost, Ports: "22,443"}
	single := api.Service{MachineID: "m", Name: "cam", Kind: machineservices.KindHost, Ports: "554"}
	everywhere := api.Service{Name: "web", Kind: machineservices.KindPort, Port: 3000}
	network := api.Service{MachineID: "m", Name: "lan", Kind: machineservices.KindSubnet}
	for _, c := range []struct {
		service     api.Service
		asked, want int
	}{{app, 0, 8096}, {app, 8096, 8096}, {app, 22, 0}, {device, 443, 443}, {device, 0, 0}, {single, 0, 554}, {everywhere, 0, 0}, {network, 80, 0}} {
		if got, err := tunnelServicePort(c.service, c.asked); got != c.want || (err == nil) != (c.want != 0) {
			t.Errorf("%s:%d gave %d, %v; want %d", c.service.Name, c.asked, got, err, c.want)
		}
	}
}
