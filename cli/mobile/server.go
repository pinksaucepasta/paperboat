package mobile

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// A self-hosted or test server instead of the build's, chosen on the sign-in screen: the phone's version of pb's
// --server and Tailscale's "Use an alternate server". It is kept in the app's private storage, used by New, and
// removed by sign-out, which puts the phone back on the build's server.
const serverFile = "server-url"

// serverAddress accepts an https origin only: no user info, path, query or fragment. Plain http would carry the
// sign-in tokens in the clear, and Android refuses cleartext for this app anyway (network_security_config.xml).
func serverAddress(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("not an https server address")
	}
	return config.NormalizeIssuer(u.Scheme + "://" + u.Host)
}

// checkServer asks the address for its client configuration, which every Paperboat server answers without sign-in.
// A variable only so tests need no TLS server.
var checkServer = func(ctx context.Context, c *Core, issuer string) error {
	_, err := api.New(issuer, config.Credential{}, c.http).ClientConfiguration(ctx)
	return err
}

// serverSet chooses the server for the next sign-in ({url: ""} goes back to the build's). Only a signed-out phone can
// change it: the saved sign-in belongs to the server it was made on. Kotlin reopens the core afterwards.
func (c *Core) serverSet(a arguments) (any, error) {
	if profile, err := c.store.Load(c.issuer); err == nil && profile.CLIClientSessionID != "" {
		return nil, failure("invalid_request", "Sign out before choosing another server.", nil)
	}
	path := filepath.Join(c.dataDir, serverFile)
	raw := strings.TrimSpace(a.str("url"))
	if raw == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, failure("internal", "Paperboat could not forget the other server. Restart the app.", err)
		}
		return nil, nil
	}
	issuer, err := serverAddress(raw)
	if err != nil {
		return nil, failure("invalid_request", "Enter the server's https address, like https://paperboat.example.com.", err)
	}
	ctx, cancel := context.WithTimeout(c.lifetime, 15*time.Second)
	defer cancel()
	if err := checkServer(ctx, c, issuer); err != nil {
		return nil, failure("network", "Paperboat could not reach a Paperboat server at "+issuer+". Check the address and the connection.", err)
	}
	if err := os.WriteFile(path, []byte(issuer+"\n"), 0o600); err != nil {
		return nil, failure("internal", "Paperboat could not save the server address. Restart the app.", err)
	}
	return map[string]any{"serverUrl": issuer}, nil
}
