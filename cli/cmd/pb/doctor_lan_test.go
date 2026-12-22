package main

import (
	"errors"
	"strings"
	"testing"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
)

func TestDoctorLANCheckSaysWhatGoesThroughTheProxy(t *testing.T) {
	exit := lanroute.Routes{Exit: "  return proxy;\n"}
	cases := []struct {
		name       string
		browser    privateproxyconfig.Browser
		routes     lanroute.Routes
		routesErr  error
		browserErr error
		status     string
		summary    []string
		recovery   string
	}{
		{name: "daemon down", routesErr: errors.New("dial"), status: doctorpkg.StatusUnavailable, summary: []string{"could not be read"}},
		{name: "no exit node", browser: privateproxyconfig.BrowserOther, status: doctorpkg.StatusPass, summary: []string{"No exit node is in use"}},
		{name: "set", browser: privateproxyconfig.BrowserPaperboat, routes: exit, status: doctorpkg.StatusPass, summary: []string{"go through your exit node"}},
		{name: "company proxy", browser: privateproxyconfig.BrowserOther, routes: exit, status: doctorpkg.StatusWarning, summary: []string{"does not go through", "another proxy setting"}, recovery: "pb exit off"},
		{name: "no desktop", browser: privateproxyconfig.BrowserNoDesktop, routes: exit, status: doctorpkg.StatusWarning, summary: []string{"does not go through"}, recovery: "GNOME-family desktop"},
		{name: "not set yet", browser: privateproxyconfig.BrowserUnset, routes: exit, status: doctorpkg.StatusWarning, summary: []string{"not set"}, recovery: "pb service restart"},
		{name: "unreadable", routes: exit, browserErr: errors.New("registry"), status: doctorpkg.StatusWarning, summary: []string{"could not be read"}, recovery: "pb service restart"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := doctorLANCheck(c.routes, c.routesErr, c.browser, c.browserErr)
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
