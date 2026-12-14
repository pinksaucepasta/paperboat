package serverenv

import (
	"regexp"
	"strings"
	"testing"
)

var name = regexp.MustCompile(`^PAPERBOAT_[A-Z0-9_]+$`)

func TestListedNamesAreWellFormedAndNeverSecretsOrFilePaths(t *testing.T) {
	seen := map[string]bool{}
	for _, n := range append(append([]string{}, Settable...), FlagOwned...) {
		if !name.MatchString(n) || seen[n] {
			t.Errorf("%q is malformed or listed twice", n)
		}
		seen[n] = true
		for _, bad := range []string{"_FILE", "_KEY", "_SECRET", "_TOKEN", "_DSN", "PASSWORD", "CREDENTIAL", "STRIPE", "BILLING", "WORKOS", "DATABASE_DSN"} {
			if strings.Contains(n, bad) {
				t.Errorf("%s looks like a secret or file path (%s)", n, bad)
			}
		}
	}
	for _, refused := range []string{"PAPERBOAT_ENV", "PAPERBOAT_STATE_DIRECTORY", "PAPERBOAT_HTTP_ADDRESS", "PAPERBOAT_CERTIFICATES_ENABLED", "PAPERBOAT_SELFHOST_ALLOW_PRIVATE_INGRESS", "PAPERBOAT_STRIPE_API_KEY", "PAPERBOAT_TYPO",
		// endpoints the server sends its tokens and events to
		"PAPERBOAT_CERTIFICATES_CLOUDFLARE_API_URL", "PAPERBOAT_CERTIFICATES_DIRECTORY_URL", "PAPERBOAT_CERTIFICATES_DNS_WRITE_BASE",
		"PAPERBOAT_CERTIFICATES_CAA_RESOLVER", "PAPERBOAT_RECEIPT_EMAIL_ENDPOINT", "PAPERBOAT_SENTRY_API_BASE_URL", "PAPERBOAT_SENTRY_ISSUE_URL",
		"PAPERBOAT_POSTHOG_HOST", "PAPERBOAT_POSTHOG_CAPTURE_HOST", "PAPERBOAT_REGIONAL_DOMAIN", "PAPERBOAT_REGIONAL_HTTPS_ADDRESS"} {
		if Allowed(refused) {
			t.Errorf("%s is allowed", refused)
		}
	}
	if !Allowed("PAPERBOAT_RUNTIME_BASE_DOMAIN") || !Allowed("PAPERBOAT_DOMAIN") {
		t.Error("a documented setting is refused")
	}
}
