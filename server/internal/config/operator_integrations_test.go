package config

import (
	"strings"
	"testing"
)

func TestOperatorIntegrationSecretsAndValidation(t *testing.T) {
	c := Default()
	c.Secrets.BackupReportToken = strings.Repeat("backup-private", 4)
	c.Secrets.SentryAPIToken = "sentry-private"
	c.Secrets.StatusNodesToken = strings.Repeat("status-private", 3)
	c.Secrets.HealthReportToken = strings.Repeat("health-private", 3)
	c.Reporting.Organization = "paperboat"
	c.Reporting.Projects = []string{"server", "native"}
	if c.validateOperatorIntegrations() == nil {
		t.Fatal("tracker API without an address allowed: there is no default host")
	}
	c.Reporting.APIBaseURL = "https://tracker.example.test"
	if err := c.validateOperatorIntegrations(); err != nil {
		t.Fatal(err)
	}
	raw := c.RedactedJSON()
	if strings.Contains(raw, "backup-private") || strings.Contains(raw, "sentry-private") || strings.Contains(raw, "status-private") || strings.Contains(raw, "health-private") {
		t.Fatal("integration credential leaked")
	}
	c.Secrets.HealthReportToken = strings.Repeat("health-private", 3) + "\n"
	if c.validateOperatorIntegrations() == nil {
		t.Fatal("a health report token with a trailing newline allowed: every request would be refused")
	}
	c.Secrets.HealthReportToken = strings.Repeat("health-private", 3)
	c.Secrets.StatusNodesToken = "short"
	if c.validateOperatorIntegrations() == nil {
		t.Fatal("short status inventory token allowed")
	}
	c.Secrets.StatusNodesToken = strings.Repeat("status-private", 3)
	c.Secrets.HealthReportToken = c.Secrets.StatusNodesToken
	if c.validateOperatorIntegrations() == nil {
		t.Fatal("one token for two jobs allowed")
	}
	c.Secrets.HealthReportToken = strings.Repeat("health-private", 3)
	c.Reporting.APIBaseURL = "https://user:secret@tracker.example.test"
	if c.validateOperatorIntegrations() == nil {
		t.Fatal("credential-bearing API URL allowed")
	}
	c.Reporting.APIBaseURL = "https://tracker.example.test"
	c.Reporting.Projects = []string{"server", "server"}
	if c.validateOperatorIntegrations() == nil {
		t.Fatal("duplicate tracker project allowed")
	}
	c.Reporting.Projects = []string{"server"}
	c.Backups.MaxAgeSeconds = -1
	if c.validateOperatorIntegrations() == nil {
		t.Fatal("negative freshness allowed")
	}
	c = Default()
	if err := c.validateOperatorIntegrations(); err != nil {
		t.Fatal("disabled config", err)
	}
}
