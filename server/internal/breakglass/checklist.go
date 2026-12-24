package breakglass

import (
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// Provider is a third-party credential this tool cannot rotate by itself.
type Provider struct {
	Name  string `json:"name"`
	What  string `json:"what"`
	Where string `json:"where"`
	Link  string `json:"link"`
}

// ThirdParty is the manual checklist shown with the preview and after the run: only what this server is configured
// with. A build's own parts add theirs (app.Parts.Credentials).
func ThirdParty(c config.Config) []Provider {
	var list []Provider
	add := func(has bool, p Provider) {
		if has {
			list = append(list, p)
		}
	}
	var github []string
	if c.Secrets.GitHubAppPrivateKey != "" {
		github = append(github, "App private key")
	}
	if c.Secrets.GitHubClientSecret != "" {
		github = append(github, "OAuth client secret")
	}
	add(len(github) > 0, Provider{"GitHub", strings.Join(github, ", "), "GitHub, Developer settings", "https://github.com/settings/apps"})
	add(c.Secrets.SMTPPassword != "", Provider{"Mail server", "password of the mail account", "the mail service, then PAPERBOAT_SMTP_PASSWORD", ""})
	add(c.Certificates.Enabled || c.Secrets.CertificateDNSToken != "", Provider{"Cloudflare and ACME", "DNS API token, ACME account key", "Cloudflare, My Profile, API tokens", "https://dash.cloudflare.com/profile/api-tokens"})
	add(c.Secrets.DiagnosticsAccessKey != "", Provider{"Diagnostics storage", "access key pair of the diagnostics bucket", "the object storage provider's access keys", ""})
	// The DSN an official build carries is not this server's to rotate.
	ownDSN := c.Secrets.SentryDSN != "" && c.Secrets.SentryDSN != config.DefaultSentryDSN
	add(c.Secrets.SentryAPIToken != "" || ownDSN, Provider{"Error tracker", "API token, DSNs", "the error tracker's API tokens and client keys", ""})
	add(c.Secrets.PostHogPersonalKey != "" || c.Analytics.PostHogCaptureKey != "", Provider{"PostHog", "personal API key, project key", "PostHog, Personal API keys", "https://app.posthog.com/settings/user-api-keys"})
	add(true, Provider{"Database", "role password and DSN", "the database provider, then PAPERBOAT_DATABASE_DSN", ""})
	return list
}
