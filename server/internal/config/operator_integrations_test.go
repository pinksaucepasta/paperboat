package config

import (
	"strings"
	"testing"
)

func TestStatusInventoryTokenIsBoundedAndNeverPrinted(t *testing.T) {
	c := Default()
	if err := c.validateOperatorIntegrations(); err != nil {
		t.Fatal("disabled config", err)
	}
	c.Secrets.StatusNodesToken = strings.Repeat("status-private", 3)
	if err := c.validateOperatorIntegrations(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(c.RedactedJSON(), "status-private") {
		t.Fatal("integration credential leaked")
	}
	for _, bad := range []string{"short", strings.Repeat("status-private", 3) + "\n"} { // a trailing newline: every request would be refused
		c.Secrets.StatusNodesToken = bad
		if c.validateOperatorIntegrations() == nil {
			t.Fatalf("status inventory token %q allowed", bad)
		}
	}
}
