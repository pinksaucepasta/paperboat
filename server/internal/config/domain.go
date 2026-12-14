package config

import (
	"net"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// applyDomain derives the server's public names from its one input, the preview and tunnel domain, the way
// Pangolin's installer asks only for a base domain and defaults the dashboard to pangolin.<base>
// (install/main.go): previews and tunnels are <name>.<domain>, the API api.<domain>. Every other name hangs off
// the API host's parent (the infrastructure domain; the preview domain itself unless the API moves): app.<infra>
// the console (its parent, when that is not the preview domain, the marketing site), runtime.<infra> host runtimes,
// local.<infra> local-access names (resolved only on clients, like Tailscale's ts.net and NetBird's DNS domain),
// challenges.<infra> the ACME DNS-01 zone. Those labels are reserved tunnel names (defaultReservedSubdomains). A
// field changed from its default (by the environment or a config file) keeps its value, so a deployment overrides
// only what differs.
func (c *Config) applyDomain() {
	d := c.Domain
	if d == "" {
		return
	}
	def := Default()
	set := func(target *string, defaultValue, derived string) {
		if *target == defaultValue {
			*target = derived
		}
	}
	set(&c.Preview.BaseDomain, def.Preview.BaseDomain, d)
	set(&c.Tunnel.BaseDomain, def.Tunnel.BaseDomain, c.Preview.BaseDomain)
	set(&c.HTTP.PublicBaseURL, def.HTTP.PublicBaseURL, "https://api."+d)
	infra := d
	if u, err := url.Parse(c.HTTP.PublicBaseURL); err == nil {
		if parent := parentDomain(u.Hostname()); parent != "" {
			infra = parent
		}
	}
	set(&c.HTTP.BrowserLoginOrigin, def.HTTP.BrowserLoginOrigin, "https://app."+infra)
	console := c.HTTP.BrowserLoginOrigin
	site := parentOrigin(console)
	if u, err := url.Parse(site); err != nil || u.Hostname() == c.Preview.BaseDomain || site == console {
		site = "" // no marketing site of its own: mail links the console
	}
	if slices.Equal(c.HTTP.AllowedOrigins, def.HTTP.AllowedOrigins) {
		c.HTTP.AllowedOrigins = c.HTTP.TrustedBrowserOrigins()
		if site != "" && !slices.Contains(c.HTTP.AllowedOrigins, site) {
			c.HTTP.AllowedOrigins = append(c.HTTP.AllowedOrigins, site)
		}
	}
	set(&c.CLIAuth.VerificationURL, def.CLIAuth.VerificationURL, console+"/cli/authorize")
	set(&c.CLIAuth.MachinesURL, def.CLIAuth.MachinesURL, console+"/machines")
	set(&c.Mail.ConsoleOrigin, def.Mail.ConsoleOrigin, console)
	set(&c.Mail.SiteURL, def.Mail.SiteURL, site)
	mailDomain := infra
	if u, err := url.Parse(site); err == nil && u.Hostname() != "" {
		mailDomain = u.Hostname()
	}
	set(&c.Mail.From, def.Mail.From, "Paperboat <noreply@mail."+mailDomain+">")
	set(&c.RuntimeBaseDomain, def.RuntimeBaseDomain, "runtime."+infra)
	set(&c.LocalAccessBaseDomain, def.LocalAccessBaseDomain, "local."+infra)
	set(&c.Certificates.ChallengeZone, def.Certificates.ChallengeZone, "challenges."+infra)
	if c.Secrets.TestFixturesToken != "" {
		set(&c.TestFixtures.Domain, def.TestFixtures.Domain, "smoke."+infra)
		set(&c.TestFixtures.ZoneID, def.TestFixtures.ZoneID, c.Certificates.DNSZoneID)
	}
}

// parentOrigin is the origin one label up from a console origin (https://app.example.com -> https://example.com): the
// marketing site. A host whose parent is a public suffix (example.co.uk, x.vercel.app) is its own parent.
func parentOrigin(origin string) string {
	u, err := url.Parse(origin)
	if err != nil {
		return origin
	}
	if parent := parentDomain(u.Hostname()); parent != "" {
		port := u.Port()
		u.Host = parent
		if port != "" {
			u.Host = net.JoinHostPort(parent, port)
		}
	}
	return u.String()
}

// parentDomain is host without its first label, or "" when that remainder is a public suffix (co.uk, vercel.app) or
// a single label: a name under a suffix has no parent of its own that we may treat as ours.
func parentDomain(host string) string {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if net.ParseIP(host) != nil {
		return ""
	}
	_, parent, ok := strings.Cut(host, ".")
	if !ok || !strings.Contains(parent, ".") {
		return ""
	}
	if suffix, _ := publicsuffix.PublicSuffix(parent); suffix == parent {
		return ""
	}
	return parent
}
