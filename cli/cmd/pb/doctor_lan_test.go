package main

import (
	"errors"
	"strings"
	"testing"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
)

func TestDoctorLANCheckSaysWhatGoesThroughTheProxy(t *testing.T) {
	exit := lanroute.Routes{Exit: "  return proxy;\n"}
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
		{name: "no exit node", goos: "linux", status: doctorpkg.StatusPass, summary: []string{"No exit node is in use"}},
		{name: "installed", goos: "windows", pac: "http://127.0.0.1:5/proxy-a.pac", routes: exit, status: doctorpkg.StatusPass, summary: []string{"goes through your exit node"}},
		{name: "macOS setting is the guard's", goos: "darwin", routes: exit, status: doctorpkg.StatusPass, summary: []string{"goes through your exit node"}},
		{name: "no desktop", goos: "linux", routes: exit, status: doctorpkg.StatusWarning, summary: []string{"browsers are not set to use the proxy"}, recovery: "GNOME-family desktop"},
		{name: "journal unreadable", goos: "windows", routes: exit, pacErr: errors.New("bad journal"), status: doctorpkg.StatusWarning, summary: []string{"could not be read"}, recovery: "pb service restart"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := doctorLANCheck(c.goos, c.routes, c.routesErr, c.pac, c.pacErr)
			if got.Status != c.status || got.Code != "exit_node" {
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
