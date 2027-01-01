package config

import (
	"encoding/json"
	"strings"
)

func (c Config) RedactedJSON() string {
	redacted := c
	if len(c.Secrets.CertificateReferences) > 0 {
		redacted.Secrets.CertificateReferences = map[string]string{}
		for reference := range c.Secrets.CertificateReferences {
			redacted.Secrets.CertificateReferences[reference] = "[redacted]"
		}
	}
	if len(c.Secrets.SentryProjectDSNs) > 0 {
		redacted.Secrets.SentryProjectDSNs = map[string]string{}
		for project := range c.Secrets.SentryProjectDSNs {
			redacted.Secrets.SentryProjectDSNs[project] = "[redacted]"
		}
	}
	if redacted.Secrets.SentryAPIToken != "" {
		redacted.Secrets.SentryAPIToken = "[redacted]"
	}
	if redacted.Secrets.TestFixturesToken != "" {
		redacted.Secrets.TestFixturesToken = "[redacted]"
	}
	if redacted.Secrets.CertificateDNSSettings != "" {
		redacted.Secrets.CertificateDNSSettings = "[redacted]"
	}
	if redacted.Secrets.StatusNodesToken != "" {
		redacted.Secrets.StatusNodesToken = "[redacted]"
	}
	if redacted.Database.DSN != "" {
		redacted.Database.DSN = "[redacted]"
	}
	if redacted.Database.DirectDSN != "" {
		redacted.Database.DirectDSN = "[redacted]"
	}
	if redacted.Database.ReplicaDSN != "" {
		redacted.Database.ReplicaDSN = "[redacted]"
	}
	if redacted.Secrets.SentryDSN != "" {
		redacted.Secrets.SentryDSN = "[redacted]"
	}
	redacted.Secrets.SessionKeys = redactSlice(redacted.Secrets.SessionKeys)
	redacted.Secrets.MintSigningKeys = redactSlice(redacted.Secrets.MintSigningKeys)
	redacted.Secrets.EncryptionKey = Redact(redacted.Secrets.EncryptionKey)
	redacted.Secrets.ConsoleClientIPKey = Redact(redacted.Secrets.ConsoleClientIPKey)
	redacted.Secrets.GitHubClientID = Redact(redacted.Secrets.GitHubClientID)
	redacted.Secrets.GitHubClientSecret = Redact(redacted.Secrets.GitHubClientSecret)
	redacted.Secrets.GitHubAppPrivateKey = Redact(redacted.Secrets.GitHubAppPrivateKey)
	redacted.Secrets.EdgeControlCredential = Redact(redacted.Secrets.EdgeControlCredential)
	if redacted.Secrets.DiagnosticsAccessKey != "" {
		redacted.Secrets.DiagnosticsAccessKey = "[redacted]"
	}
	if redacted.Secrets.DiagnosticsSecretKey != "" {
		redacted.Secrets.DiagnosticsSecretKey = "[redacted]"
	}
	if c.Extension != nil {
		redacted.Extension = c.Extension.Redacted()
	}
	b, err := json.MarshalIndent(redacted, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(b)
}

func redactSlice(values []string) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = Redact(value)
	}
	return out
}

// Redact keeps the first and last four characters of a secret, enough to tell two apart.
func Redact(value string) string {
	if value == "" {
		return ""
	}
	if len(value) <= 8 {
		return "[redacted]"
	}
	return value[:4] + strings.Repeat("*", 8) + value[len(value)-4:]
}
