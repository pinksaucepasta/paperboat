//go:build linux

package mobile

import (
	"context"
	"crypto/x509"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// A self-hosted or test server instead of the build's, chosen on the sign-in screen: the device's version of pb's
// --server and Tailscale's "Use an alternate server". It is kept in the app's private storage, across sign-outs, and
// used by New for the next sign-in; server.set "" goes back to the build's. A signed-in account stays on its own
// server (its slot's, accounts.go).
const serverFile = "server-url"

// serverAddress accepts an https origin only: no user info, path, query or fragment. Plain http would carry the
// sign-in tokens in the clear, and Android refuses cleartext for this app anyway (network_security_config.xml).
func serverAddress(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" ||
		strings.HasSuffix(u.Hostname(), ".") || !ascii(u.Hostname()) {
		return "", errors.New("not an https server address") // non-ASCII: type the punycode form, so lookalikes show as such
	}
	return config.NormalizeIssuer(u.Scheme + "://" + u.Host)
}

// checkServer asks the address for its client configuration, which every Paperboat server answers without sign-in.
// A variable only so tests need no TLS server.
var checkServer = func(ctx context.Context, c *Core, issuer string) error {
	_, err := api.New(issuer, config.Credential{}, c.http).ClientConfiguration(ctx)
	return err
}

// serverSet chooses the server for the next sign-in ({url: ""} goes back to the build's). Only a signed-out device can
// change it: the saved sign-in belongs to the server it was made on. Kotlin reopens the core afterwards.
func (c *Core) serverSet(a arguments) (any, error) {
	c.mu.Lock()
	busy := c.session != nil || c.signIn != nil
	c.mu.Unlock()
	if _, err := c.store.Load(c.issuer); busy || !errors.Is(err, config.ErrNoCredentials) && !errors.Is(err, os.ErrNotExist) {
		// A sign-in in progress or saved (or one that cannot be read) belongs to this server: tokens on it must not be
		// left behind unrevoked.
		return nil, failure("invalid_request", "Sign out before choosing another server.", err)
	}
	_ = os.Remove(c.domainFile()) // the local domain is the server's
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
		// A server with its own CA: installing that CA is the fix (user_cas.go), read when the app starts.
		var unknown x509.UnknownAuthorityError
		if errors.As(err, &unknown) {
			return nil, failure("network", "This phone does not trust the certificate of "+issuer+". Install the server's CA certificate in Android's settings, then close and open Paperboat again.", err)
		}
		return nil, failure("network", "Paperboat could not reach a Paperboat server at "+issuer+". Check the address and the connection.", err)
	}
	if err := os.WriteFile(path, []byte(issuer+"\n"), 0o600); err != nil {
		return nil, failure("internal", "Paperboat could not save the server address. Restart the app.", err)
	}
	return map[string]any{"serverUrl": issuer}, nil
}

func ascii(s string) bool {
	for _, r := range s {
		if r > 0x7e {
			return false
		}
	}
	return true
}

// domainAllowed: a server the user chose may only claim local names under its own registrable domain
// (api.example.com may use boats.example.com). Otherwise a hostile server could make the device answer, and the local
// CA sign, names of any site. The build's server is trusted with its configured domain, and any server may use the default
// one official servers share: it is ours, its public names lead to the device itself, and no website is under it.
func (c *Core) domainAllowed(domain string) bool {
	if !c.customServer || domain != "" && domain == buildinfo.DefaultLocalAccessDomain {
		return true
	}
	u, err := url.Parse(c.issuer)
	if err != nil {
		return false
	}
	own, err := publicsuffix.EffectiveTLDPlusOne(strings.ToLower(u.Hostname()))
	return err == nil && (domain == own || strings.HasSuffix(domain, "."+own))
}
