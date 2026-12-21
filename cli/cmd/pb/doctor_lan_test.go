package main

import (
	"errors"
	"strings"
	"testing"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
)

func TestDoctorLANCheckSaysWhatGoesThroughTheProxy(t *testing.T) {
	routes := lanroute.Routes{Hosts: []string{"nas.home.example.test"}, Subnets: []string{"10.20.0.0/16"}, Skipped: []string{"192.168.1.0/24"}, Exit: "  return proxy;\n"}
	cases := []struct {
		name, goos, pac string
		routes          lanroute.Routes
		routesErr       error
		pacErr          error
		status          string
		summary         []string
		recovery        string
	}{
		{name: "daemon down", goos: "linux", routesErr: errors.New("dial"), status: doctorpkg.StatusUnavailable, summary: []string{"could not be read"}},
		{name: "nothing published", goos: "linux", status: doctorpkg.StatusPass, summary: []string{"No LAN services"}},
		{name: "installed", goos: "windows", pac: "http://127.0.0.1:5/proxy-a.pac", routes: lanroute.Routes{Hosts: []string{"nas.home.example.test"}}, status: doctorpkg.StatusPass, summary: []string{"1 LAN services and 0 subnets"}},
		{name: "overlap and exit", goos: "darwin", routes: routes, status: doctorpkg.StatusWarning, summary: []string{"exit node is selected", "overlap this computer's own network: 192.168.1.0/24"}, recovery: "reach them directly"},
		{name: "no desktop", goos: "linux", routes: lanroute.Routes{Subnets: []string{"10.20.0.0/16"}}, status: doctorpkg.StatusWarning, summary: []string{"browsers are not set to use the proxy"}, recovery: "GNOME-family desktop"},
		{name: "journal unreadable", goos: "windows", routes: lanroute.Routes{Subnets: []string{"10.20.0.0/16"}}, pacErr: errors.New("bad journal"), status: doctorpkg.StatusWarning, summary: []string{"could not be read"}, recovery: "pb service restart"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := doctorLANCheck(c.goos, c.routes, c.routesErr, c.pac, c.pacErr)
			if got.Status != c.status || got.Code != "lan_routes" {
				t.Fatalf("check = %+v", got)
			}
			for _, part := range c.summary {
				if !strings.Contains(got.Summary, part) {
					t.Fatalf("summary %q lacks %q", got.Summary, part)
				}
			}
			if !strings.Contains(got.Recovery, c.recovery) {
				t.Fatalf("recovery %q lacks %q", got.Recovery, c.recovery)
			}
		})
	}
}
