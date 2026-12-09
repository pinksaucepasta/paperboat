package runtime

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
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

// PairingOwner asks the server which account the pairing token enrols its machine into and verifies the signed answer
// for the elevated installer (auth.VerifiedPairingOwner), over ElevatedTransport; the JWKS is not persisted.
func PairingOwner(ctx context.Context, controlURL, token string) (wire.PairingOwnerClaims, error) {
	control, err := validatedControlURL(controlURL)
	if err != nil {
		return wire.PairingOwnerClaims{}, err
	}
	transport := ElevatedTransport()
	keys, err := productionJWKSCache(control, transport, "")
	if err != nil {
		return wire.PairingOwnerClaims{}, err
	}
	signed, err := clientapi.PairingOwner(ctx, strings.TrimRight(control.String(), "/"), token, &http.Client{Transport: transport, Timeout: 30 * time.Second})
	if err != nil {
		return wire.PairingOwnerClaims{}, err
	}
	return auth.VerifiedPairingOwner(ctx, keys, signed, token, time.Now())
}

// ElevatedTransport is the control-plane transport of an elevated pb deciding whose managed-SSH CAs SYSTEM trusts
// (pb pair, pb ssh trust). The login user sets that process's environment and config, so it trusts the system roots
// only and takes no proxy or CA override (PAPERBOAT_CONTROL_CA_FILE, *_PROXY): a forged answer cannot pass TLS.
func ElevatedTransport() http.RoundTripper {
	return &http.Transport{
		Proxy:                 nil,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS13},
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
	}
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
