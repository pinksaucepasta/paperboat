package config

import (
	"net/url"
	"slices"
	"strings"
)

// applyDomain derives the server's public names from its one base domain, the way Pangolin's installer asks only for
// a base domain and defaults the dashboard to pangolin.<base> (install/main.go), Headscale derives them from
// server_url and Teleport from its cluster name: api.<domain> serves the API, app.<domain> the console (its parent
// the marketing site), get.<domain> releases, runtime.<domain> host runtimes, apps.<domain> previews and tunnels,
// local.<domain> local-access names and challenges.<domain> the delegated ACME DNS-01 zone. A field changed from its
// default (by the environment or a config file) keeps its value, so a deployment overrides only what differs.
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
	set(&c.HTTP.PublicBaseURL, def.HTTP.PublicBaseURL, "https://api."+d)
	set(&c.HTTP.BrowserLoginOrigin, def.HTTP.BrowserLoginOrigin, "https://app."+d)
	console := c.HTTP.BrowserLoginOrigin
	site := parentOrigin(console)
	if slices.Equal(c.HTTP.AllowedOrigins, def.HTTP.AllowedOrigins) {
		c.HTTP.AllowedOrigins = c.HTTP.TrustedBrowserOrigins()
		if !slices.Contains(c.HTTP.AllowedOrigins, site) {
			c.HTTP.AllowedOrigins = append(c.HTTP.AllowedOrigins, site)
		}
	}
	set(&c.CLIAuth.VerificationURL, def.CLIAuth.VerificationURL, console+"/cli/authorize")
	set(&c.CLIAuth.MachinesURL, def.CLIAuth.MachinesURL, console+"/machines")
	set(&c.Mail.ConsoleOrigin, def.Mail.ConsoleOrigin, console)
	set(&c.Mail.SiteURL, def.Mail.SiteURL, site)
	if u, err := url.Parse(site); err == nil {
		set(&c.Mail.From, def.Mail.From, "Paperboat <noreply@mail."+u.Hostname()+">")
	}
	set(&c.RuntimeBaseDomain, def.RuntimeBaseDomain, "runtime."+d)
	set(&c.ReleaseBaseURL, def.ReleaseBaseURL, "https://get."+d)
	if c.Environment == EnvironmentProduction {
		// The container path deploy/compose.yaml mounts the published release origin at.
		set(&c.ReleaseDirectory, def.ReleaseDirectory, "/srv/paperboat-releases/current")
	}
	set(&c.Preview.BaseDomain, def.Preview.BaseDomain, "apps."+d)
	set(&c.Tunnel.BaseDomain, def.Tunnel.BaseDomain, c.Preview.BaseDomain)
	set(&c.LocalAccessBaseDomain, def.LocalAccessBaseDomain, "local."+d)
	set(&c.Certificates.ChallengeZone, def.Certificates.ChallengeZone, "challenges."+d)
	if c.Secrets.TestFixturesToken != "" {
		set(&c.TestFixtures.Domain, def.TestFixtures.Domain, "smoke."+d)
		set(&c.TestFixtures.ZoneID, def.TestFixtures.ZoneID, c.Certificates.DNSZoneID)
	}
}

// parentOrigin is the origin one label up from a console origin (https://app.example.com -> https://example.com): the
// marketing site. A two-label host is its own parent.
func parentOrigin(origin string) string {
	u, err := url.Parse(origin)
	if err != nil {
		return origin
	}
	if _, parent, ok := strings.Cut(u.Host, "."); ok && strings.Contains(parent, ".") {
		u.Host = parent
	}
	return u.String()
}
