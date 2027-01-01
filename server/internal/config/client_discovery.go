package config

import (
	"cmp"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/shared/installline"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// InstallerSelection is what this server's install lines add to the shared installer: its own address and version. Both are
// empty on Paperboat's own server, which publishes the releases: pb is built for it and the installer takes the newest.
func (c Config) InstallerSelection() (server, version string) {
	issuer := NormalizeIssuer(c.HTTP.PublicBaseURL)
	if c.ReleaseDirectory != "" || !strings.HasPrefix(issuer, "https://") {
		return "", ""
	}
	if releaseindex.IsVersion(buildinfo.Version) {
		version = buildinfo.Version
	}
	return issuer, version
}

// InstallCommand is the Linux and macOS install line, which a container uses too; the consoles make the Windows one from it.
// On a server of somebody's own it always installs that server's version.
func (c Config) InstallCommand() string {
	base := cmp.Or(NormalizeIssuer(c.ReleaseBaseURL), NormalizeIssuer(c.HTTP.PublicBaseURL))
	variables := ""
	if server, version := c.InstallerSelection(); server != "" {
		variables = "PB_SERVER='" + server + "' "
		if version != "" {
			variables += "PB_VERSION='" + version + "' "
		}
	}
	return "curl -fsSL " + strings.TrimRight(base, "/") + " | " + variables + "sh"
}

// PublishedSSHEndings is ssh_endings as clients get it: always with the local access domain.
func (c Config) PublishedSSHEndings() []string {
	endings := slices.Clone(c.SSHEndings)
	if !slices.Contains(endings, c.LocalAccessBaseDomain) {
		endings = append(endings, c.LocalAccessBaseDomain)
	}
	return endings
}

// ValidateClientDiscovery rejects incomplete discovery instead of publishing
// defaults that clients could mistake for deployment-owned authority.
func (c Config) ValidateClientDiscovery() error {
	for name, value := range map[string]string{
		"local_access_base_domain": c.LocalAccessBaseDomain,
		"tunnel.base_domain":       c.Tunnel.BaseDomain,
		"runtime_base_domain":      c.RuntimeBaseDomain,
	} {
		if !validEndpointBaseDomain(value) || net.ParseIP(value) != nil {
			return fmt.Errorf("client discovery requires configured %s", name)
		}
	}
	if _, err := sshnames.New(c.LocalAccessBaseDomain, c.PublishedSSHEndings()); err != nil {
		return fmt.Errorf("client discovery requires valid ssh_endings: %w", err)
	}
	for name, value := range map[string]string{
		"http.public_base_url":      c.HTTP.PublicBaseURL,
		"http.browser_login_origin": c.HTTP.BrowserLoginOrigin,
		"release_base_url":          c.ReleaseBaseURL,
		"cli_auth.verification_url": c.CLIAuth.VerificationURL,
		"cli_auth.machines_url":     c.CLIAuth.MachinesURL,
	} {
		u, err := url.Parse(value)
		if err != nil || len(value) > 2048 || !installline.Address(value) || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(c.Environment != EnvironmentProduction && u.Scheme == "http")) {
			return fmt.Errorf("client discovery requires a valid configured %s", name)
		}
	}
	return nil
}
