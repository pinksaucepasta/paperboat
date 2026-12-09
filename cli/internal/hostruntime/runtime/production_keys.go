package runtime

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"net/http"
	"net/url"
	"os"
	"time"
)

func productionJWKSCache(control *url.URL, transport http.RoundTripper, path string) (*auth.JWKSCache, error) {
	fetcher, err := auth.NewHTTPJWKSFetcher(control.ResolveReference(&url.URL{Path: "/.well-known/jwks.json"}).String(), []string{control.Hostname()}, transport)
	if err != nil {
		return nil, err
	}
	cache, err := auth.NewJWKSCache(auth.JWKSConfig{Fetcher: fetcher, Clock: productionClock{}, TTL: 5 * time.Minute, RetainMissing: auth.DefaultRetainMissing, PersistencePath: path})
	if err != nil {
		return nil, err
	}
	// Loading persisted keys is local. jwksRefreshService renews asynchronously;
	// the verifier refreshes a missing key before deciding authorization.
	return cache, nil
}

// ServerKeys is the server's JWKS exactly as the host child builds it (productionJWKSCache over productionTransport),
// for paperboatd's own checks of server-signed documents; path is where the cache persists.
func ServerKeys(controlURL, path string) (*auth.JWKSCache, error) {
	control, err := validatedControlURL(controlURL)
	if err != nil {
		return nil, err
	}
	transport, err := productionTransport(os.Getenv("PAPERBOAT_CONTROL_CA_FILE"), os.Getenv)
	if err != nil {
		return nil, err
	}
	return productionJWKSCache(control, transport, path)
}
