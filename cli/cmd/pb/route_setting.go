package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

// configSetRoute stores the route every request of the CLI and the daemon asks the server to answer from during a
// rollout (such as next), or clears it with default. The daemon reads the config file per request: no restart.
func configSetRoute(cfg *config.Config, value string) error {
	switch {
	case value == "default":
		cfg.Route = ""
	case httptransport.ValidRoute(value):
		cfg.Route = value
	default:
		return localArgumentError("route must be lowercase letters, digits and dashes, such as next, or default")
	}
	return nil
}

// tellServiceRoute gives the Paperboat service (paperboatd) the route: it never reads the login user's config, so
// its own requests, the updater's TUF fetches among them, take it from root/route. The config is already saved.
func tellServiceRoute(ctx context.Context, route string) error {
	raw, _ := json.Marshal(adminapi.SetRouteArgs{Route: route})
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := adminDo(ctx, adminapi.Request{Op: adminapi.OpSetRoute, Args: raw}); err != nil {
		return fmt.Errorf("the route is saved for pb, but the Paperboat service did not take it, so its update checks keep the old route: %w; start the service and run this command again", err)
	}
	return nil
}

// directTransport serves the clients of cmd/pb that talk to the server without the API client (sign-in, the
// update-policy check, the client-caps refresh): one pool, the route header and the proxy policy of every other request.
var directTransport = api.SharedTransport()

// routeSource is where this process reads the persisted route: a root process never reads the login user's files
// (AMENDMENT 1 B8), so it takes root/route, which `pb config set route` has paperboatd store; everyone else, the host
// child included, reads the login user's config.
func routeSource(privileged bool) func() string {
	if privileged {
		return statedir.RootRoute
	}
	return config.RouteSetting
}

// routeLine is what `pb status` says when a route is in force; nothing when requests go the default way.
func routeLine() string {
	route, fromEnv := httptransport.CurrentRoute()
	switch {
	case route == "":
		return ""
	case fromEnv:
		return fmt.Sprintf("Route: %s (set by %s)", route, httptransport.RouteEnv)
	}
	return fmt.Sprintf("Route: %s (pb config set route; clear with pb config set route default)", route)
}

func writeRouteLine(output io.Writer) {
	if line := routeLine(); line != "" {
		fmt.Fprintln(output, line)
	}
}
