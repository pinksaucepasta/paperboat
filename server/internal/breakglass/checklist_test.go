package breakglass

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

func TestChecklistNamesOnlyWhatThisServerHas(t *testing.T) {
	names := func(c config.Config) string {
		var out []string
		for _, p := range ThirdParty(c) {
			out = append(out, p.Name)
		}
		return strings.Join(out, ", ")
	}
	if got := names(config.Config{}); got != "Database" {
		t.Fatalf("a bare server: %q", got)
	}
	var c config.Config
	c.Secrets.GitHubClientSecret, c.Secrets.SMTPPassword, c.Secrets.DiagnosticsAccessKey = "x", "x", "x"
	c.Secrets.SentryAPIToken, c.Secrets.PostHogPersonalKey, c.Certificates.Enabled = "x", "x", true
	if got, want := names(c), "GitHub OAuth, Mail server, Cloudflare and ACME, Diagnostics storage, Error tracker, PostHog, Database"; got != want {
		t.Fatalf("a full server: %q, want %q", got, want)
	}
}
