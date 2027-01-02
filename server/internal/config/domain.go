package config

import (
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// applyDomain derives the server's public names from its one input, the base domain D, the way Pangolin's installer
// asks only for a base domain and defaults the dashboard to pangolin.<base> (install/main.go): tunnels
// are <name>.tunnel.D (one domain for both: separate tunnel certificates are not supported yet), the API api.D.
// Every other name hangs off the API host's parent (the infrastructure domain, D unless the API moves;
// installation.PartsDomain): app.<infra> the console, s3.<infra> the file storage, runtime.<infra> host runtimes. D itself is the operator's own site and is never derived into a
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
	infra := installation.PartsDomain(URLHost(c.HTTP.PublicBaseURL), d)
	set(&c.HTTP.BrowserLoginOrigin, def.HTTP.BrowserLoginOrigin, "https://app."+infra)
	console := c.HTTP.BrowserLoginOrigin
	set(&c.HTTP.AdminOrigin, def.HTTP.AdminOrigin, "https://admin."+infra)
	set(&c.StorageHost, def.StorageHost, "s3."+infra)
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

// partNames are the public names of the installation's parts, by the setting that gives each.
func (c Config) partNames() map[string]string {
	return map[string]string{installation.APIAddress: URLHost(c.HTTP.PublicBaseURL), installation.ConsoleOrigin: URLHost(c.HTTP.BrowserLoginOrigin),
		installation.AdminOrigin: URLHost(c.HTTP.AdminOrigin), installation.StorageHost: c.StorageHost, installation.TrackerHost: c.Reporting.TrackerHost}
}

// checkNames refuses names of parts that are no DNS names, that two parts share, or that lie in a domain of tunnels, machine
// connections or people's own computers.
func (c Config) checkNames() error {
	for setting, host := range map[string]string{installation.StorageHost: c.StorageHost, installation.TrackerHost: c.Reporting.TrackerHost} {
		if host != "" && !validEndpointBaseDomain(host) {
			return fmt.Errorf("%s must be a DNS hostname", setting)
		}
	}
	domains := map[string]string{installation.TunnelDomain: c.Tunnel.BaseDomain, installation.RuntimeDomain: c.RuntimeBaseDomain,
		installation.LocalAccessDomain: c.LocalAccessBaseDomain}
	if err := installation.CheckNames(c.Domain, c.partNames(), domains); err != nil {
		return err
	}
	for _, origin := range c.HTTP.BrowserLoginExtraOrigins { // one of them may be the admin panel's
		if err := installation.CheckNames(c.Domain, map[string]string{installation.ConsoleOrigin: URLHost(origin)}, domains); err != nil {
			return err
		}
	}
	return nil
}

// URLHost is the host name in raw, in lower case, "" without one.
func URLHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}
