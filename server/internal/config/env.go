package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
)

func overlayEnv(c *Config, lookup func(string) (string, bool), readFile func(string) ([]byte, error)) error {
	setString := func(name string, target *string) {
		if v, ok := lookup(name); ok {
			*target = v
		}
	}
	// A derived or defaulted name: an empty value (Compose passes unset optional variables that way) means "not set",
	// never "erase the default".
	setDerived := func(name string, target *string) {
		if v, ok := lookup(name); ok && strings.TrimSpace(v) != "" {
			*target = v
		}
	}
	setSecret := func(name string, target *string) error {
		if v, ok := lookup(name); ok {
			*target = v
		}
		if path, ok := lookup(name + "_FILE"); ok {
			b, err := readFile(path)
			if err != nil {
				return fmt.Errorf("read %s: %w", name+"_FILE", err)
			}
			*target = strings.TrimSpace(string(b))
		}
		return nil
	}

	setString("PAPERBOAT_SMTP_HOST", &c.Mail.SMTPHost)
	if v, ok := lookup("PAPERBOAT_SMTP_PORT"); ok && strings.TrimSpace(v) != "" {
		parsed, err := strconv.Atoi(v)
		if err != nil {
			return errors.New("PAPERBOAT_SMTP_PORT must be a number")
		}
		c.Mail.SMTPPort = parsed
	}
	setString("PAPERBOAT_SMTP_USERNAME", &c.Mail.SMTPUsername)
	setString("PAPERBOAT_SMTP_IDEMPOTENCY_HEADER", &c.Mail.SMTPIdempotencyHeader)
	if err := setSecret("PAPERBOAT_SMTP_PASSWORD", &c.Secrets.SMTPPassword); err != nil {
		return err
	}
	setDerived("PAPERBOAT_MAIL_FROM", &c.Mail.From)
	setDerived("PAPERBOAT_MAIL_SITE_URL", &c.Mail.SiteURL)
	setString("PAPERBOAT_MAIL_ABUSE_MAILBOX", &c.Mail.AbuseMailbox)
	if v, ok := lookup("PAPERBOAT_MAIL_RECORD_ONLY"); ok && strings.TrimSpace(v) != "" {
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			return errors.New("PAPERBOAT_MAIL_RECORD_ONLY must be boolean")
		}
		c.Mail.RecordOnly = parsed
	}

	if v, ok := lookup("PAPERBOAT_LOG_LEVEL"); ok && strings.TrimSpace(v) != "" {
		if err := c.LogLevel.UnmarshalText([]byte(v)); err != nil {
			return errors.New("PAPERBOAT_LOG_LEVEL must be debug, info, warn or error")
		}
	}
	if v, ok := lookup("PAPERBOAT_SELFHOST_ALLOW_PRIVATE_INGRESS"); ok && strings.TrimSpace(v) != "" {
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			return errors.New("PAPERBOAT_SELFHOST_ALLOW_PRIVATE_INGRESS must be boolean")
		}
		c.SelfhostAllowPrivateIngress = parsed
	}
	if v, ok := lookup("PAPERBOAT_SENTRY_ENABLED"); ok && strings.TrimSpace(v) != "" {
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("PAPERBOAT_SENTRY_ENABLED must be boolean")
		}
		c.Reporting.Enabled = parsed
	}
	setString("PAPERBOAT_SENTRY_API_BASE_URL", &c.Reporting.APIBaseURL)
	setString("PAPERBOAT_SENTRY_ORGANIZATION", &c.Reporting.Organization)
	if v, ok := lookup("PAPERBOAT_SENTRY_PROJECTS"); ok {
		c.Reporting.Projects = nil
		if strings.TrimSpace(v) != "" {
			for _, project := range strings.Split(v, ",") {
				c.Reporting.Projects = append(c.Reporting.Projects, strings.TrimSpace(project))
			}
		}
	}
	if err := setSecret("PAPERBOAT_SENTRY_API_TOKEN", &c.Secrets.SentryAPIToken); err != nil {
		return err
	}
	setString("PAPERBOAT_POSTHOG_HOST", &c.Analytics.PostHogHost)
	setString("PAPERBOAT_POSTHOG_PROJECT_ID", &c.Analytics.PostHogProjectID)
	setString("PAPERBOAT_POSTHOG_CAPTURE_HOST", &c.Analytics.PostHogCaptureHost)
	setString("PAPERBOAT_POSTHOG_CAPTURE_KEY", &c.Analytics.PostHogCaptureKey)
	if err := setSecret("PAPERBOAT_POSTHOG_PERSONAL_API_KEY", &c.Secrets.PostHogPersonalKey); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_TEST_FIXTURES_TOKEN", &c.Secrets.TestFixturesToken); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_STATUS_NODES_TOKEN", &c.Secrets.StatusNodesToken); err != nil {
		return err
	}
	setString("PAPERBOAT_SENTRY_HEALTH_MONITOR", &c.Reporting.HealthMonitor)
	setString("PAPERBOAT_SENTRY_REGION", &c.Reporting.Region)
	setString("PAPERBOAT_SENTRY_INSTANCE", &c.Reporting.Instance)
	setString("PAPERBOAT_SENTRY_ISSUE_URL", &c.Reporting.IssueURL)
	// Compose commonly passes an optional variable as an empty string. An empty
	// direct value must not erase an official artifact's embedded destination;
	// a nonempty runtime value or a secret file is a deployment-owned override.
	if v, ok := lookup("PAPERBOAT_SENTRY_DSN"); ok && strings.TrimSpace(v) != "" {
		c.Secrets.SentryDSN = v
	}
	if path, ok := lookup("PAPERBOAT_SENTRY_DSN_FILE"); ok {
		b, err := readFile(path)
		if err != nil {
			return fmt.Errorf("read PAPERBOAT_SENTRY_DSN_FILE: %w", err)
		}
		c.Secrets.SentryDSN = strings.TrimSpace(string(b))
	}
	// The release names the running build, never a deployment setting that outlives it.
	if c.Secrets.SentryDSN != "" && c.Reporting.Release == "" {
		c.Reporting.Release = "paperboat-server:" + buildinfo.Version
	}
	setString("PAPERBOAT_ENV", (*string)(&c.Environment))
	setString("PAPERBOAT_HTTP_ADDRESS", &c.HTTP.Address)
	setString("PAPERBOAT_DOMAIN", &c.Domain)
	setDerived("PAPERBOAT_PUBLIC_BASE_URL", &c.HTTP.PublicBaseURL)
	setString("PAPERBOAT_MCP_AUTHORIZATION_SERVER", &c.MCP.AuthorizationServer)
	setDerived("PAPERBOAT_RUNTIME_BASE_DOMAIN", &c.RuntimeBaseDomain)
	setDerived("PAPERBOAT_PREVIEW_BASE_DOMAIN", &c.Preview.BaseDomain) // production's existing names
	setDerived("PAPERBOAT_TUNNEL_BASE_DOMAIN", &c.Tunnel.BaseDomain)
	setDerived("PAPERBOAT_RELEASE_BASE_URL", &c.ReleaseBaseURL)
	setString("PAPERBOAT_STATE_DIRECTORY", &c.StateDirectory)
	if v, ok := lookup("PAPERBOAT_BROWSER_LOGIN_ORIGIN"); ok && strings.TrimSpace(v) != "" {
		origins := strings.Split(v, ",")
		c.HTTP.BrowserLoginOrigin, c.HTTP.BrowserLoginExtraOrigins = strings.TrimSpace(origins[0]), nil
		for _, o := range origins[1:] {
			if o = strings.TrimSpace(o); o != "" {
				c.HTTP.BrowserLoginExtraOrigins = append(c.HTTP.BrowserLoginExtraOrigins, o)
			}
		}
	}
	// The DSN carries the database password: pbh passes it by file, like every other secret.
	if err := setSecret("PAPERBOAT_DATABASE_DSN", &c.Database.DSN); err != nil {
		return err
	}
	setString("PAPERBOAT_DATABASE_DIRECT_DSN", &c.Database.DirectDSN)
	setString("PAPERBOAT_DATABASE_REPLICA_DSN", &c.Database.ReplicaDSN)
	if v, ok := lookup("PAPERBOAT_DATABASE_STARTUP_PARAMS"); ok && strings.TrimSpace(v) != "" {
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			return errors.New("PAPERBOAT_DATABASE_STARTUP_PARAMS must be true or false")
		}
		c.Database.StartupParams = &parsed
	}
	setString("PAPERBOAT_CONFIG_SYNC_MODE", &c.ConfigSync.Mode)
	setString("PAPERBOAT_MINT_ACTIVE_KEY_ID", &c.CLIAuth.MintActiveKeyID)
	setString("PAPERBOAT_GITHUB_APP_ID", &c.GitHub.AppID)
	setString("PAPERBOAT_GITHUB_APP_SLUG", &c.GitHub.AppSlug)
	setString("PAPERBOAT_REGIONAL_DOMAIN", &c.RegionalDomain)
	setString("PAPERBOAT_REGIONAL_DNS_ZONE_ID", &c.RegionalDNSZoneID)
	setString("PAPERBOAT_REGIONAL_HTTPS_ADDRESS", &c.RegionalHTTPSAddress)
	setDerived("PAPERBOAT_LOCAL_ACCESS_BASE_DOMAIN", &c.LocalAccessBaseDomain)
	if v, ok := lookup("PAPERBOAT_SSH_ENDINGS"); ok && strings.TrimSpace(v) != "" {
		c.SSHEndings = splitCSV(v)
	}
	setString("PAPERBOAT_OPERATOR_EMAIL", &c.OperatorBootstrapEmail)
	if value, ok := lookup("PAPERBOAT_BILLING_STRIPE_TAX"); ok {
		on, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("PAPERBOAT_BILLING_STRIPE_TAX must be true or false")
		}
		c.Business.StripeTax = on
	}
	setString("PAPERBOAT_STRIPE_PERSONAL_PORTAL_CONFIGURATION_ID", &c.Billing.PersonalPortalConfigurationID)
	setString("PAPERBOAT_STRIPE_TEAM_PORTAL_CONFIGURATION_ID", &c.Billing.TeamPortalConfigurationID)
	setString("PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT", &c.Diagnostics.ObjectEndpoint)
	setString("PAPERBOAT_DIAGNOSTICS_OBJECT_REGION", &c.Diagnostics.ObjectRegion)
	setString("PAPERBOAT_DIAGNOSTICS_OBJECT_BUCKET", &c.Diagnostics.ObjectBucket)
	setString("PAPERBOAT_RELEASE_DIRECTORY", &c.ReleaseDirectory)
	if v, ok := lookup("PAPERBOAT_RELEASE_AUTHORITY_PUBLIC_KEYS"); ok {
		c.ReleaseAuthority.PublicKeys = splitCSV(v)
	}
	if v, ok := lookup("PAPERBOAT_RELEASE_AUTHORITY_THRESHOLD"); ok {
		parsed, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("parse PAPERBOAT_RELEASE_AUTHORITY_THRESHOLD: %w", err)
		}
		c.ReleaseAuthority.Threshold = parsed
	}
	setString("PAPERBOAT_CERTIFICATES_DIRECTORY_URL", &c.Certificates.DirectoryURL)
	setString("PAPERBOAT_CERTIFICATES_ACCOUNT_KID", &c.Certificates.AccountKID)
	setString("PAPERBOAT_CERTIFICATES_ACCOUNT_EMAIL", &c.Certificates.AccountEmail)
	setString("PAPERBOAT_CERTIFICATES_ISSUER", &c.Certificates.Issuer)
	setString("PAPERBOAT_CERTIFICATES_CHALLENGE", &c.Certificates.Challenge)
	setString("PAPERBOAT_CERTIFICATES_ACCOUNT_KEY_REFERENCE", &c.Certificates.AccountKeyReference)
	setString("PAPERBOAT_CERTIFICATES_MASTER_KEY_REFERENCE", &c.Certificates.MasterKeyReference)
	setString("PAPERBOAT_CERTIFICATES_DNS_PROVIDER", &c.Certificates.DNSProvider)
	setString("PAPERBOAT_CERTIFICATES_CLOUDFLARE_API_URL", &c.Certificates.CloudflareAPIURL)
	setString("PAPERBOAT_CERTIFICATES_DNS_ZONE_ID", &c.Certificates.DNSZoneID)
	setString("PAPERBOAT_CERTIFICATES_PUBLIC_DNS_ZONE_ID", &c.Certificates.PublicDNSZoneID)
	setString("PAPERBOAT_CERTIFICATES_DNS_TOKEN_REFERENCE", &c.Certificates.DNSTokenReference)
	setString("PAPERBOAT_CERTIFICATES_DNS_WRITE_BASE", &c.Certificates.DNSWriteBase)
	setString("PAPERBOAT_CERTIFICATES_CAA_RESOLVER", &c.Certificates.CAAResolver)
	setString("PAPERBOAT_CERTIFICATES_DISTRIBUTION_CREDENTIAL_REFERENCE", &c.Certificates.DistributionCredentialReference)
	setString("PAPERBOAT_CERTIFICATES_OWNER_ID", &c.Certificates.OwnerID)
	if value, ok := lookup("PAPERBOAT_CERTIFICATES_ENABLED"); ok {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("PAPERBOAT_CERTIFICATES_ENABLED: %w", err)
		}
		c.Certificates.Enabled = parsed
	}
	if value, ok := lookup("PAPERBOAT_CERTIFICATES_MANAGE_EDGE_WILDCARDS"); ok {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("PAPERBOAT_CERTIFICATES_MANAGE_EDGE_WILDCARDS: %w", err)
		}
		c.Certificates.ManageEdgeWildcards = parsed
	}
	if v, ok := lookup("PAPERBOAT_ALLOWED_ORIGINS"); ok && strings.TrimSpace(v) != "" {
		c.HTTP.AllowedOrigins = splitCSV(v)
	}
	if v, ok := lookup("PAPERBOAT_TRUSTED_PROXY_CIDRS"); ok {
		c.HTTP.TrustedProxyCIDRs = splitCSV(v)
	}
	if err := setSecret("PAPERBOAT_ENCRYPTION_KEY", &c.Secrets.EncryptionKey); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_WORKOS_API_KEY", &c.Secrets.WorkOSAPIKey); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_CONSOLE_CLIENT_IP_KEY", &c.Secrets.ConsoleClientIPKey); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_WORKOS_CLIENT_ID", &c.Secrets.WorkOSClientID); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_WORKOS_ACTIONS_SECRET", &c.Secrets.WorkOSActionsSecret); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_STRIPE_API_KEY", &c.Secrets.StripeAPIKey); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_STRIPE_WEBHOOK_SECRET", &c.Secrets.StripeWebhookSecret); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_GITHUB_CLIENT_ID", &c.Secrets.GitHubClientID); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_GITHUB_CLIENT_SECRET", &c.Secrets.GitHubClientSecret); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_EDGE_CONTROL_CREDENTIAL", &c.Secrets.EdgeControlCredential); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_CERTIFICATES_DNS_TOKEN", &c.Secrets.CertificateDNSToken); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_DIAGNOSTICS_ACCESS_KEY", &c.Secrets.DiagnosticsAccessKey); err != nil {
		return err
	}
	if err := setSecret("PAPERBOAT_DIAGNOSTICS_SECRET_KEY", &c.Secrets.DiagnosticsSecretKey); err != nil {
		return err
	}
	if value, ok := lookup("PAPERBOAT_DIAGNOSTICS_FORCE_PATH_STYLE"); ok {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("PAPERBOAT_DIAGNOSTICS_FORCE_PATH_STYLE: %w", err)
		}
		c.Diagnostics.ForcePathStyle = parsed
	}
	if v, ok := lookup("PAPERBOAT_SESSION_KEYS"); ok {
		c.Secrets.SessionKeys = splitCSV(v)
	}
	if v, ok := lookup("PAPERBOAT_MINT_SIGNING_KEYS"); ok {
		c.Secrets.MintSigningKeys = splitCSV(v)
	}
	if v, ok := lookup("PAPERBOAT_MINT_WITHDRAWN_KEY_IDS"); ok {
		c.CLIAuth.MintWithdrawnKeyIDs = splitCSV(v)
	}
	if path, ok := lookup("PAPERBOAT_MINT_SIGNING_KEYS_FILE"); ok {
		b, err := readFile(path)
		if err != nil {
			return fmt.Errorf("read PAPERBOAT_MINT_SIGNING_KEYS_FILE: %w", err)
		}
		c.Secrets.MintSigningKeys = splitCSV(strings.ReplaceAll(string(b), "\n", ","))
	}
	if path, ok := lookup("PAPERBOAT_SESSION_KEYS_FILE"); ok {
		b, err := readFile(path)
		if err != nil {
			return fmt.Errorf("read PAPERBOAT_SESSION_KEYS_FILE: %w", err)
		}
		c.Secrets.SessionKeys = splitCSV(strings.ReplaceAll(string(b), "\n", ","))
	}
	return nil
}
