package httptransport

import (
	"errors"
	"net/http"
	"os"
	"sync/atomic"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

// A route asks the server's front door to serve this process's requests from the named release during a rollout
// ("next" while a new server version runs beside the old one). Transport sends it as RouteHeader on every request.
// It holds no secret or account data and is unrelated to pb's own update channel.
//
// The machine's setting (`pb config set route`) is persisted in the config file, which the CLI and the background
// daemon both read; the program registers its reader with SetRouteSource. RouteEnv overrides it for one process.
const (
	RouteEnv    = "PAPERBOAT_ROUTE"
	RouteHeader = "Paperboat-Route"
)

var routeValue = lazyre.New(`^[a-z][a-z0-9-]{0,31}$`)

// ValidRoute reports whether value can be a route: lowercase letters, digits and dashes, starting with a letter.
func ValidRoute(value string) bool { return routeValue.MatchString(value) }

var routeSource atomic.Pointer[func() string]

// SetRouteSource registers where the persisted route is read from, once per request so a changed setting reaches a
// running daemon without a restart.
func SetRouteSource(source func() string) { routeSource.Store(&source) }

// CurrentRoute is the route in force: RouteEnv, else the persisted setting, else "". fromEnv says which.
func CurrentRoute() (value string, fromEnv bool) {
	if value = os.Getenv(RouteEnv); value != "" {
		return value, true
	}
	if source := routeSource.Load(); source != nil && *source != nil {
		return (*source)(), false
	}
	return "", false
}

// withRoute adds the header. A malformed route fails the request, so a typo never silently reaches the old server.
func withRoute(request *http.Request) (*http.Request, error) {
	route, fromEnv := CurrentRoute()
	if route == "" || request.Header.Get(RouteHeader) != "" {
		return request, nil
	}
	if !ValidRoute(route) {
		where := "the route in the config file (fix it with pb config set route, or pb config set route default)"
		if fromEnv {
			where = RouteEnv + " (fix or unset it)"
		}
		return nil, errors.New(where + " must be lowercase letters, digits and dashes, such as \"next\"")
	}
	request = request.Clone(request.Context()) // a RoundTripper must not modify the caller's request
	request.Header.Set(RouteHeader, route)
	return request, nil
}
