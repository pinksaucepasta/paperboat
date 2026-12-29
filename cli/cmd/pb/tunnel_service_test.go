package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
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

// A route leads to a published device by name: the request names the service, never the device's address, and an update that
// leaves the target alone keeps it.
func TestRouteOfAService(t *testing.T) {
	for name, args := range map[string][]string{
		"add":    {"route", "add", "tun_1", "--name", "apps", "--service", "home:80"},
		"update": {"route", "update", "tun_1", "route_1", "--service", "home:80"},
		"keep":   {"route", "update", "tun_1", "route_1", "--host-header", "app.example.test"},
	} {
		t.Run(name, func(t *testing.T) {
			route := validCommandRoute("route_1", "apps")
			route.Origin.Address, route.Origin.Service = "home:80", &tunnelv1.RouteService{ID: "pn_home", Name: "home", Port: 80}
			sent := false
			deps := tunnelCommandFixture(t, func(w http.ResponseWriter, r *http.Request) {
				var data any
				switch r.Method + " " + r.URL.Path {
				case "GET /v1/services":
					data = map[string]any{"services": []api.Service{{ID: "pn_home", Name: "home", MachineID: "mch_1", Kind: machineservices.KindHost, Target: "192.168.31.144", Ports: "80,443"}}}
				case "GET /v1/tunnels/tun_1":
					tunnel := validCommandTunnel()
					w.Header().Set("ETag", tunnel.ETag)
					data = tunnel
				case "GET /v1/tunnels/tun_1/routes":
					data = api.TunnelRoutePage{Items: []api.TunnelRoute{route}}
				case "POST /v1/tunnels/tun_1/routes", "PATCH /v1/tunnels/tun_1/routes/route_1":
					body, _ := io.ReadAll(r.Body)
					var input api.TunnelRouteInput
					if err := json.Unmarshal(body, &input); err != nil || input.Origin.Service == nil || input.Origin.Service.ID != "pn_home" || input.Origin.Service.Port != 80 || strings.Contains(string(body), "192.168.") {
						t.Errorf("sent %s, %v", body, err)
					}
					sent = true
					w.Header().Set("ETag", route.ETag)
					data = api.TunnelRouteMutation{Route: route, Operation: validCommandOperation("route", route.ID), Changed: true}
				default:
					t.Errorf("request=%s %s", r.Method, r.URL.Path)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
			})
			command := tunnelCobraCommandV1()
			command.SetOut(io.Discard)
			command.SetArgs(args)
			if err := command.ExecuteContext(deps.context(t.Context())); err != nil || !sent {
				t.Fatalf("sent %v, %v", sent, err)
			}
		})
	}
}
