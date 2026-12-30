package config

import (
	"cmp"
	"net"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// applyDomain derives the server's public names from its one input, the base domain D, the way Pangolin's installer
// asks only for a base domain and defaults the dashboard to pangolin.<base> (install/main.go): tunnels
// are <name>.tunnel.D (one domain for both: separate tunnel certificates are not supported yet), the API api.D.
// Every other name hangs off the API host's parent (the infrastructure domain, D unless the API moves): app.<infra>
// the console, runtime.<infra> host runtimes. D itself is the operator's own site and is never derived into a
// marketing site (Mail.SiteURL, allowed origins): production sets those explicitly. Local-access names are under
// DefaultLocalAccessBaseDomain, shared by every server like Tailscale's ts.net; a source build has none and takes
// local.<infra>, whose wildcard record to 127.100.0.1 the server makes (selfhost.NodeNames). challenges.<infra> is the ACME DNS-01 zone; those labels are reserved tunnel names (defaultReservedSubdomains). A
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
	set(&c.Tunnel.BaseDomain, def.Tunnel.BaseDomain, "tunnel."+d)
	set(&c.HTTP.PublicBaseURL, def.HTTP.PublicBaseURL, "https://api."+d)
	infra := d
	if u, err := url.Parse(c.HTTP.PublicBaseURL); err == nil {
		if parent := parentDomain(u.Hostname()); parent != "" {
			infra = parent
		}
	}
	set(&c.HTTP.BrowserLoginOrigin, def.HTTP.BrowserLoginOrigin, "https://app."+infra)
	console := c.HTTP.BrowserLoginOrigin
	set(&c.HTTP.AdminOrigin, def.HTTP.AdminOrigin, "https://admin."+infra)
	site := c.Mail.SiteURL // only ever explicit (PAPERBOAT_MAIL_SITE_URL)
	if slices.Equal(c.HTTP.AllowedOrigins, def.HTTP.AllowedOrigins) {
		c.HTTP.AllowedOrigins = slices.Clone(c.HTTP.TrustedBrowserOrigins())
		if !slices.Contains(c.HTTP.AllowedOrigins, c.HTTP.AdminOrigin) {
			c.HTTP.AllowedOrigins = append(c.HTTP.AllowedOrigins, c.HTTP.AdminOrigin)
		}
		if site != "" && !slices.Contains(c.HTTP.AllowedOrigins, site) {
			c.HTTP.AllowedOrigins = append(c.HTTP.AllowedOrigins, site)
		}
	}
	set(&c.CLIAuth.VerificationURL, def.CLIAuth.VerificationURL, console+"/cli/authorize")
	set(&c.CLIAuth.MachinesURL, def.CLIAuth.MachinesURL, console+"/machines")
	set(&c.Mail.ConsoleOrigin, def.Mail.ConsoleOrigin, console)
	mailDomain := infra
	if u, err := url.Parse(site); err == nil && u.Hostname() != "" {
		mailDomain = u.Hostname()
	}
	set(&c.Mail.From, def.Mail.From, "Paperboat <noreply@mail."+mailDomain+">")
	set(&c.RuntimeBaseDomain, def.RuntimeBaseDomain, "runtime."+infra)
	set(&c.LocalAccessBaseDomain, def.LocalAccessBaseDomain, cmp.Or(DefaultLocalAccessBaseDomain, "local."+infra))
	for _, ending := range splitCSV(DefaultSSHEndings) { // after the operator's own, which is then the one shown
		if !slices.Contains(c.SSHEndings, ending) {
			c.SSHEndings = append(c.SSHEndings, ending)
		}
	}
	set(&c.Certificates.ChallengeZone, def.Certificates.ChallengeZone, "challenges."+infra)
	if c.Secrets.TestFixturesToken != "" {
		set(&c.TestFixtures.Domain, def.TestFixtures.Domain, "smoke."+infra)
	}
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
