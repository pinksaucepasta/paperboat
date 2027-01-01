package runtime

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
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
// (auth.VerifiedPairingOwner). paperboatd's answer decides the owner pin; the elevated pb's only shows the account.
// The transport is productionTransport of this process's environment: for paperboatd (SYSTEM) that is the machine's
// (service environment, WinHTTP default proxy, LocalMachine roots), never the login user's.
func PairingOwner(ctx context.Context, controlURL, token string) (wire.PairingOwnerClaims, error) {
	return pairingStatement(ctx, controlURL, token, false)
}

// PairedMachine is the server's signed statement about the machine a used pairing token enrolled.
func PairedMachine(ctx context.Context, controlURL, token string) (wire.PairingOwnerClaims, error) {
	claims, err := pairingStatement(ctx, controlURL, token, true)
	if err == nil && claims.MachineID == "" {
		err = errors.New("the server's pairing statement names no machine")
	}
	return claims, err
}

func pairingStatement(ctx context.Context, controlURL, token string, enrolled bool) (wire.PairingOwnerClaims, error) {
	control, hc, err := controlClient(controlURL)
	if err != nil {
		return wire.PairingOwnerClaims{}, err
	}
	keys, err := productionJWKSCache(control, hc.Transport, "")
	if err != nil {
		return wire.PairingOwnerClaims{}, err
	}
	signed, err := clientapi.PairingOwner(ctx, strings.TrimRight(control.String(), "/"), token, enrolled, hc)
	if err != nil {
		return wire.PairingOwnerClaims{}, err
	}
	return auth.VerifiedPairingOwner(ctx, keys, signed, token, time.Now())
}

// MachineOf is GET /v1/machines/{id} with an access token, over PairingOwner's transport.
func MachineOf(ctx context.Context, controlURL, accessToken, machineID string) (clientapi.UserMachine, error) {
	control, hc, err := controlClient(controlURL)
	if err != nil {
		return clientapi.UserMachine{}, err
	}
	return clientapi.New(strings.TrimRight(control.String(), "/"), clientconfig.Credential{AccessToken: accessToken, TokenType: "Bearer"}, hc).GetUserMachine(ctx, machineID)
}

// AccountOf is GET /v1/me with an access token, over PairingOwner's transport: the account (id, email) that signed in.
func AccountOf(ctx context.Context, controlURL, accessToken string) (clientapi.Me, error) {
	control, hc, err := controlClient(controlURL)
	if err != nil {
		return clientapi.Me{}, err
	}
	return clientapi.New(strings.TrimRight(control.String(), "/"), clientconfig.Credential{AccessToken: accessToken, TokenType: "Bearer"}, hc).Me(ctx)
}

func controlClient(controlURL string) (*url.URL, *http.Client, error) {
	control, err := validatedControlURL(controlURL)
	if err != nil {
		return nil, nil, err
	}
	// In the elevated pb the login user sets PAPERBOAT_CONTROL_CA_FILE: at worst a forged display (paperboatd re-checks).
	transport, err := productionTransport(os.Getenv("PAPERBOAT_CONTROL_CA_FILE"), os.Getenv)
	if err != nil {
		return nil, nil, err
	}
	return control, &http.Client{Transport: transport, Timeout: 30 * time.Second}, nil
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
