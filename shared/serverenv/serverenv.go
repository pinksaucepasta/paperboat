// Package serverenv names the server environment settings an operator may pass through pbh's --env-file. The server
// reads many more names (secrets and file paths, pbh-owned settings): only the ones listed here, plus what pbh itself
// derives from its flags, are accepted, so a typo or a secret never reaches the container by accident. The server's
// config tests assert that every name here is a name the server really reads.
package serverenv

// Settable are plain settings with no secret in them that no pbh flag owns.
var Settable = []string{
	"PAPERBOAT_ALLOWED_ORIGINS", "PAPERBOAT_BROWSER_LOGIN_ORIGIN", "PAPERBOAT_PUBLIC_BASE_URL",
	"PAPERBOAT_PREVIEW_BASE_DOMAIN", "PAPERBOAT_TUNNEL_BASE_DOMAIN", "PAPERBOAT_RUNTIME_BASE_DOMAIN",
	"PAPERBOAT_LOCAL_ACCESS_BASE_DOMAIN", "PAPERBOAT_TRUSTED_PROXY_CIDRS",
	"PAPERBOAT_MAIL_ABUSE_MAILBOX", "PAPERBOAT_MAIL_RECORD_ONLY", "PAPERBOAT_MAIL_SITE_URL",
	"PAPERBOAT_RECEIPT_EMAIL_ENDPOINT", "PAPERBOAT_RECEIPT_EMAIL_FROM",
	"PAPERBOAT_CERTIFICATES_ACCOUNT_KID", "PAPERBOAT_CERTIFICATES_CAA_RESOLVER", "PAPERBOAT_CERTIFICATES_CLOUDFLARE_API_URL",
	"PAPERBOAT_CERTIFICATES_DIRECTORY_URL", "PAPERBOAT_CERTIFICATES_DNS_WRITE_BASE", "PAPERBOAT_CERTIFICATES_ISSUER",
	"PAPERBOAT_CERTIFICATES_MANAGE_EDGE_WILDCARDS", "PAPERBOAT_CERTIFICATES_OWNER_ID",
	"PAPERBOAT_DATABASE_STARTUP_PARAMS", "PAPERBOAT_CONFIG_SYNC_MODE", "PAPERBOAT_GITHUB_APP_ID", "PAPERBOAT_GITHUB_APP_SLUG",
	"PAPERBOAT_POSTHOG_CAPTURE_HOST", "PAPERBOAT_POSTHOG_HOST", "PAPERBOAT_POSTHOG_PROJECT_ID",
	"PAPERBOAT_REGIONAL_DNS_ZONE_ID", "PAPERBOAT_REGIONAL_DOMAIN", "PAPERBOAT_REGIONAL_HTTPS_ADDRESS",
	"PAPERBOAT_RELEASE_AUTHORITY_THRESHOLD",
	"PAPERBOAT_SENTRY_API_BASE_URL", "PAPERBOAT_SENTRY_HEALTH_MONITOR", "PAPERBOAT_SENTRY_INSTANCE", "PAPERBOAT_SENTRY_ISSUE_URL",
	"PAPERBOAT_SENTRY_ORGANIZATION", "PAPERBOAT_SENTRY_PROJECTS", "PAPERBOAT_SENTRY_REGION",
}

// FlagOwned are settings a pbh flag also sets. They may appear in the file; the flag (pbh's own value) wins.
var FlagOwned = []string{
	"PAPERBOAT_DOMAIN", "PAPERBOAT_MAIL_FROM", "PAPERBOAT_OPERATOR_EMAIL", "PAPERBOAT_CERTIFICATES_ACCOUNT_EMAIL",
	"PAPERBOAT_CERTIFICATES_DNS_ZONE_ID", "PAPERBOAT_CERTIFICATES_PUBLIC_DNS_ZONE_ID",
	"PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT", "PAPERBOAT_DIAGNOSTICS_OBJECT_REGION", "PAPERBOAT_DIAGNOSTICS_OBJECT_BUCKET",
}

var allowed = func() map[string]bool {
	m := map[string]bool{}
	for _, list := range [][]string{Settable, FlagOwned} {
		for _, n := range list {
			m[n] = true
		}
	}
	return m
}()

// Allowed reports whether name may be set through --env-file.
func Allowed(name string) bool { return allowed[name] }
