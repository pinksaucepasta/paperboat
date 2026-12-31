package routes

import (
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/ee/teamidentity"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
)

// registerSCIM mounts the SCIM server that a team's identity provider calls with one of the team's tokens.
func registerSCIM(mux *http.ServeMux, opts httpapi.Options, s *teamidentity.Service) {
	limits := opts.Config.RateLimits
	handler, err := s.SCIMHandler(teamidentity.SCIMLimits{
		Failures: ratelimit.New(limits.TokenFailuresPerMinute, limits.TokenFailuresBurst, limits.MaxClients),
		Requests: ratelimit.New(limits.SCIMPerMinute, limits.SCIMBurst, limits.MaxClients),
		Address:  httpapi.LimitedAddress,
	})
	if err != nil {
		panic(err) // the schemas are constants of this build
	}
	mux.Handle("/scim/v2/", handler)
}
