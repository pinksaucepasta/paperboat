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
	if got, want := names(c), "GitHub, Mail server, DNS company and ACME, Diagnostics storage, Error tracker, PostHog, Database"; got != want {
		t.Fatalf("a full server: %q, want %q", got, want)
	}
	for _, have := range []struct{ key, secret, what string }{
		{"x", "", "App private key"}, {"", "x", "OAuth client secret"}, {"x", "x", "App private key, OAuth client secret"},
	} {
		var c config.Config
		c.Secrets.GitHubAppPrivateKey, c.Secrets.GitHubClientSecret = have.key, have.secret
		if got := ThirdParty(c)[0]; got.Name != "GitHub" || got.What != have.what {
			t.Errorf("GitHub with %+v: %+v", have, got)
		}
	}
}
