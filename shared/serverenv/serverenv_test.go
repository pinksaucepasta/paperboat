package serverenv

import (
	"regexp"
	"strings"
	"testing"
)

var name = regexp.MustCompile(`^PAPERBOAT_[A-Z0-9_]+$`)

func TestEveryNameIsWellFormedAndInExactlyOneList(t *testing.T) {
	seen := map[string]bool{}
	for _, n := range append(append(append([]string{}, Settable...), Secrets...), Owned...) {
		if !name.MatchString(n) || seen[n] || strings.HasSuffix(n, "_FILE") {
			t.Errorf("%q is malformed, a file path, or listed twice", n)
		}
		seen[n] = true
	}
	for _, n := range Settable {
		for _, bad := range []string{"_SECRET", "_TOKEN", "_DSN", "PASSWORD", "CREDENTIAL", "API_KEY"} {
			if strings.HasSuffix(n, bad) {
				t.Errorf("%s looks like a secret (%s): list it in Secrets", n, bad)
			}
		}
	}
	// Test-only endpoints and pbh's own settings stay out.
	for _, refused := range []string{"PAPERBOAT_SELFHOST_ALLOW_PRIVATE_INGRESS", "PAPERBOAT_TYPO", "PAPERBOAT_CERTIFICATES_CLOUDFLARE_API_URL",
		"PAPERBOAT_CERTIFICATES_DNS_WRITE_BASE", "PAPERBOAT_RECEIPT_EMAIL_ENDPOINT", "PAPERBOAT_SENTRY_ISSUE_URL",
		"PAPERBOAT_REGIONAL_DOMAIN", "PAPERBOAT_REGIONAL_HTTPS_ADDRESS", "PAPERBOAT_HTTP_ADDRESS", "PAPERBOAT_TRUSTED_PROXY_CIDRS"} {
		if Allowed(refused) || Secret(refused) {
			t.Errorf("%s is accepted", refused)
		}
	}
}
