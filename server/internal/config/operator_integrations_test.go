package config

import (
	"strings"
	"testing"
)

func TestOperatorIntegrationSecretsAndValidation(t *testing.T) {
	c := Default()
	c.Secrets.SentryAPIToken = "sentry-private"
	c.Secrets.StatusNodesToken = strings.Repeat("status-private", 3)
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
	if strings.Contains(raw, "sentry-private") || strings.Contains(raw, "status-private") {
		t.Fatal("integration credential leaked")
	}
	for _, bad := range []string{"short", strings.Repeat("status-private", 3) + "\n"} { // a trailing newline: every request would be refused
		c.Secrets.StatusNodesToken = bad
		if c.validateOperatorIntegrations() == nil {
			t.Fatalf("status inventory token %q allowed", bad)
		}
	}
	c.Secrets.StatusNodesToken = strings.Repeat("status-private", 3)
	c.Reporting.APIBaseURL = "https://user:secret@tracker.example.test"
	if c.validateOperatorIntegrations() == nil {
		t.Fatal("credential-bearing API URL allowed")
	}
	c.Reporting.APIBaseURL = "https://tracker.example.test"
	c.Reporting.Projects = []string{"server", "server"}
	if c.validateOperatorIntegrations() == nil {
		t.Fatal("duplicate tracker project allowed")
	}
	c = Default()
	if err := c.validateOperatorIntegrations(); err != nil {
		t.Fatal("disabled config", err)
	}
}
