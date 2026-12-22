package main

import (
	"context"
	"os"
	"time"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// probeDoctorLAN reads the exit node in use from the daemon and this user's system proxy setting.
func probeDoctorLAN(ctx context.Context) doctorpkg.Check {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	routes, err := daemonLANRoutes(ctx)
	browser, browserErr := privateproxyconfig.BrowserProxy(ctx)
	return doctorLANCheck(routes, err, browser, browserErr)
}

// doctorLANCheck says whether an exit node is selected and whether browsers are set to use it.
func doctorLANCheck(routes lanroute.Routes, routesErr error, browser privateproxyconfig.Browser, browserErr error) doctorpkg.Check {
	check := doctorpkg.Check{Category: "local", Code: "exit_node", Status: doctorpkg.StatusPass}
	if routesErr != nil {
		check.Status = doctorpkg.StatusUnavailable
		check.Summary = "The exit node could not be read from the local Paperboat service."
		check.Recovery = "Start it with `pb service start`, then run pb doctor again."
		return check
	}
	if routes.Exit == "" {
		check.Summary = "No exit node is in use."
		return check
	}
	check.Status = doctorpkg.StatusWarning
	switch {
	case browserErr != nil:
		check.Summary = "An exit node is selected, but the system proxy setting could not be read."
		check.Recovery = "Run `pb service restart`; Paperboat restores or sets it when it starts."
	case browser == privateproxyconfig.BrowserPaperboat:
		check.Status = doctorpkg.StatusPass
		check.Summary = "Web browsing is set to go through your exit node."
	case browser == privateproxyconfig.BrowserOther:
		check.Summary = "Web browsing does not go through your exit node: this computer uses another proxy setting, which Paperboat leaves in place."
		check.Recovery = "Turn that proxy setting off to use the exit node, or run `pb exit off`."
	case browser == privateproxyconfig.BrowserNoDesktop:
		check.Summary = "Web browsing does not go through your exit node: there is no desktop session whose proxy Paperboat can set."
		check.Recovery = "Log in to a GNOME-family desktop session; Paperboat sets the proxy there within a minute."
	default:
		check.Summary = "Web browsing does not go through your exit node yet: the system proxy is not set."
		check.Recovery = "Paperboat sets it within a minute. If it does not, run `pb service restart`."
	}
	return check
}

func daemonLANRoutes(ctx context.Context) (lanroute.Routes, error) {
	paths, err := localapi.CurrentPaths(max(os.Geteuid(), 0))
	if err != nil {
		return lanroute.Routes{}, err
	}
	client, err := localapi.NewClient(paths.SocketPath, 3*time.Second)
	if err != nil {
		return lanroute.Routes{}, err
	}
	return client.LANRoutes(ctx)
}
