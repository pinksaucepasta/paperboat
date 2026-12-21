package main

import (
	"context"
	"os"
	"runtime"
	"strings"
	"time"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	hostconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// probeDoctorLAN reads the exit node in use from the daemon and this user's installed browser proxy setting.
func probeDoctorLAN(ctx context.Context) doctorpkg.Check {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var routes lanroute.Routes
	paths, err := localapi.CurrentPaths(max(os.Geteuid(), 0))
	if err == nil {
		var client *localapi.Client
		if client, err = localapi.NewClient(paths.SocketPath, 3*time.Second); err == nil {
			routes, err = client.LANRoutes(ctx)
		}
	}
	pac, pacErr := "", error(nil)
	if runtime.GOOS != "darwin" { // macOS: the machine guard owns the one system setting (its own checks cover it)
		pac, pacErr = privateproxyconfig.InstalledPAC(privateproxyconfig.JournalPath(hostconfig.RuntimeRoot()))
	}
	return doctorLANCheck(runtime.GOOS, routes, err, pac, pacErr)
}

// doctorLANCheck says whether an exit node carries this computer's browser traffic and whether browsers are set to use it.
func doctorLANCheck(goos string, routes lanroute.Routes, routesErr error, pac string, pacErr error) doctorpkg.Check {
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
	parts := []string{"Web browsing goes through your exit node"}
	var recovery []string
	switch {
	case goos == "darwin":
	case pacErr != nil:
		check.Status = doctorpkg.StatusWarning
		parts = append(parts, "the browser proxy setting could not be read")
		recovery = append(recovery, "Run `pb service restart`; Paperboat restores or reinstalls the setting when it starts.")
	case pac == "":
		check.Status = doctorpkg.StatusWarning
		parts = append(parts, "but browsers are not set to use the proxy yet")
		if goos == "linux" {
			recovery = append(recovery, "Log in to a GNOME-family desktop session; Paperboat sets the proxy there within a minute.")
		} else {
			recovery = append(recovery, "Log in to Windows as this user; Paperboat sets the proxy within a minute.")
		}
	}
	check.Summary = truncateDoctorText(strings.Join(parts, "; ")+".", 512)
	check.Recovery = truncateDoctorText(strings.Join(recovery, " "), 512)
	return check
}

func truncateDoctorText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit-len("…")] + "…"
}
